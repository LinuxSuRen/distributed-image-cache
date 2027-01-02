package cluster

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/raft"
)

type Config struct {
	NodeID            string
	ClusterID         string
	RaftBind          string
	RaftAdvertise     string
	RaftDataDir       string
	BroadcastAddress  string
	BroadcastInterval time.Duration
	Bootstrap         bool
	ClusterToken      string
	RaftTLSCert       string
	RaftTLSKey        string
	RaftTLSCA         string
}

type Node struct {
	cfg         Config
	raft        *raft.Raft
	transport   *raft.NetworkTransport
	broadcaster *Broadcaster
	mu          sync.RWMutex
	observed    LeaderAnnouncement
}

type fsm struct{}

func (fsm) Apply(*raft.Log) interface{}         { return nil }
func (fsm) Snapshot() (raft.FSMSnapshot, error) { return snapshot{}, nil }
func (fsm) Restore(io.ReadCloser) error         { return nil }

type snapshot struct{}

func (snapshot) Persist(sink raft.SnapshotSink) error { return sink.Cancel() }
func (snapshot) Release()                             {}

type LeaderAnnouncement struct {
	ClusterID string    `json:"cluster_id"`
	NodeID    string    `json:"node_id"`
	Address   string    `json:"address"`
	At        time.Time `json:"at"`
}

func New(cfg Config) (*Node, error) {
	if cfg.NodeID == "" || cfg.ClusterID == "" || cfg.RaftBind == "" || cfg.RaftDataDir == "" {
		return nil, errors.New("node id, cluster id, raft bind, and raft data dir are required")
	}
	if cfg.BroadcastInterval <= 0 {
		cfg.BroadcastInterval = 3 * time.Second
	}
	var transport *raft.NetworkTransport
	var err error
	if cfg.RaftTLSCert != "" {
		transport, err = newTLSTransport(cfg.RaftBind, cfg.RaftAdvertise, cfg.RaftTLSCert, cfg.RaftTLSKey, cfg.RaftTLSCA)
	} else {
		// HashiCorp raft advertises the bind address when no advertise address
		// is supplied and rejects wildcard addresses such as 0.0.0.0. Pass the
		// configured advertise address instead; when it is empty parseAdvertise
		// returns nil so raft keeps falling back to the bind address.
		transport, err = raft.NewTCPTransport(cfg.RaftBind, parseAdvertise(cfg.RaftAdvertise, nil), 3, 10*time.Second, io.Discard)
	}
	if err != nil {
		return nil, fmt.Errorf("create raft transport: %w", err)
	}
	advertise := cfg.RaftAdvertise
	if advertise == "" || strings.HasSuffix(advertise, ":0") {
		advertise = string(transport.LocalAddr())
	}
	cfg.RaftAdvertise = advertise
	durableStore, err := newFileRaftStore(cfg.RaftDataDir + "/raft-state.json")
	if err != nil {
		_ = transport.Close()
		return nil, fmt.Errorf("create raft state store: %w", err)
	}
	logStore := raft.LogStore(durableStore)
	stableStore := raft.StableStore(durableStore)
	snapshots, err := raft.NewFileSnapshotStore(cfg.RaftDataDir, 2, io.Discard)
	if err != nil {
		_ = transport.Close()
		return nil, fmt.Errorf("create raft snapshot store: %w", err)
	}
	// BootstrapCluster is only valid for an empty Raft data directory. The
	// configuration commonly keeps bootstrap=true so a node can initialize a
	// fresh directory, therefore detect persisted state before calling it. On a
	// restart, NewRaft restores the existing configuration and starts normally.
	hasExistingState, err := raft.HasExistingState(logStore, stableStore, snapshots)
	if err != nil {
		_ = transport.Close()
		return nil, fmt.Errorf("inspect raft state: %w", err)
	}
	raftCfg := raft.DefaultConfig()
	raftCfg.LocalID = raft.ServerID(cfg.NodeID)
	raftCfg.LogOutput = io.Discard
	r, err := raft.NewRaft(raftCfg, fsm{}, logStore, stableStore, snapshots, transport)
	if err != nil {
		_ = transport.Close()
		return nil, fmt.Errorf("create raft: %w", err)
	}
	node := &Node{cfg: cfg, raft: r, transport: transport}
	if cfg.Bootstrap && !hasExistingState {
		future := r.BootstrapCluster(raft.Configuration{Servers: []raft.Server{{ID: raft.ServerID(cfg.NodeID), Address: raft.ServerAddress(advertise)}}})
		if err := future.Error(); err != nil && !errors.Is(err, raft.ErrCantBootstrap) {
			return nil, fmt.Errorf("bootstrap raft: %w", err)
		}
	}
	if cfg.BroadcastAddress != "" {
		b, err := NewBroadcaster(cfg.BroadcastAddress, cfg.ClusterID, cfg.NodeID, advertise, cfg.BroadcastInterval)
		if err != nil {
			return nil, err
		}
		node.broadcaster = b
		b.SetObserver(node.SetObservedLeader)
	}
	return node, nil
}

func (n *Node) Start(ctx context.Context) error {
	if n.broadcaster == nil {
		<-ctx.Done()
		return nil
	}
	return n.broadcaster.Run(ctx, func() bool { return n.IsLeader() })
}

func (n *Node) Close() error {
	if n.broadcaster != nil {
		_ = n.broadcaster.Close()
	}
	if n.raft != nil {
		if err := n.raft.Shutdown().Error(); err != nil {
			return err
		}
	}
	return nil
}

func (n *Node) IsLeader() bool { return n.raft.State() == raft.Leader }
func (n *Node) Leader() string { return string(n.raft.Leader()) }
func (n *Node) State() string  { return n.raft.State().String() }
func (n *Node) ObservedLeader() LeaderAnnouncement {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.observed
}
func (n *Node) SetObservedLeader(announcement LeaderAnnouncement) {
	n.mu.Lock()
	n.observed = announcement
	n.mu.Unlock()
}

func (n *Node) Join(_ context.Context, id, address string) error {
	if !n.IsLeader() {
		return errors.New("only leader can accept a join")
	}
	if id == "" || address == "" {
		return errors.New("node id and address are required")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "0" {
		return fmt.Errorf("invalid raft address %q", address)
	}
	future := n.raft.AddVoter(raft.ServerID(id), raft.ServerAddress(address), 0, 10*time.Second)
	if err := future.Error(); err != nil {
		return err
	}
	return nil
}

func (n *Node) JoinHandler(w http.ResponseWriter, r *http.Request) {
	if n.cfg.ClusterToken != "" && !authorizedRequest(r, n.cfg.ClusterToken) {
		http.Error(w, "cluster authorization required", http.StatusUnauthorized)
		return
	}
	if !n.IsLeader() {
		http.Error(w, "not leader", http.StatusConflict)
		return
	}
	var request struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.ID == "" || request.Address == "" {
		http.Error(w, "id and address are required", http.StatusBadRequest)
		return
	}
	if err := n.Join(r.Context(), request.ID, request.Address); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (n *Node) AutoJoin(ctx context.Context, endpoints []string) {
	if len(endpoints) == 0 || n.cfg.Bootstrap {
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		if n.Leader() != "" {
			return
		}
		for _, endpoint := range endpoints {
			endpoint = strings.TrimRight(endpoint, "/") + "/cluster/v1/join"
			payload, _ := json.Marshal(map[string]string{"id": n.cfg.NodeID, "address": n.cfg.RaftAdvertise})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
			if err != nil {
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			if n.cfg.ClusterToken != "" {
				req.Header.Set("Authorization", "Bearer "+n.cfg.ClusterToken)
			}
			response, err := client.Do(req)
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode/100 == 2 {
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type Member struct {
	ID      string `json:"id"`
	Address string `json:"address"`
	Voter   bool   `json:"voter"`
}

func (n *Node) Members() ([]Member, error) {
	future := n.raft.GetConfiguration()
	if err := future.Error(); err != nil {
		return nil, err
	}
	servers := future.Configuration().Servers
	result := make([]Member, 0, len(servers))
	for _, server := range servers {
		result = append(result, Member{ID: string(server.ID), Address: string(server.Address), Voter: server.Suffrage == raft.Voter})
	}
	return result, nil
}

func (n *Node) Status() map[string]any {
	return map[string]any{"node_id": n.cfg.NodeID, "cluster_id": n.cfg.ClusterID, "state": n.State(), "leader": n.Leader(), "observed_leader": n.ObservedLeader()}
}

func authorizedRequest(r *http.Request, expected string) bool {
	provided := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(provided, "Bearer ") {
		provided = strings.TrimSpace(strings.TrimPrefix(provided, "Bearer "))
	}
	if provided == "" {
		provided = strings.TrimSpace(r.Header.Get("X-Cluster-Token"))
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}
