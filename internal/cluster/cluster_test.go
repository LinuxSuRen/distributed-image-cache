package cluster

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestSingleNodeElectsLeaderAndPersistsState(t *testing.T) {
	root := t.TempDir()
	node, err := New(Config{NodeID: "node-a", ClusterID: "cluster-a", RaftBind: "127.0.0.1:0", RaftDataDir: root, BroadcastAddress: "127.0.0.1:39998", BroadcastInterval: 20 * time.Millisecond, Bootstrap: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = node.Start(ctx) }()
	defer node.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if node.IsLeader() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("node did not become leader, state=%s", node.State())
}

func TestWildcardRaftBindUsesAdvertiseAddress(t *testing.T) {
	port := freeTCPPort(t)
	bind := net.JoinHostPort("0.0.0.0", strconv.Itoa(port))
	advertise := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	node, err := New(Config{
		NodeID:        "node-wildcard",
		ClusterID:     "cluster-a",
		RaftBind:      bind,
		RaftAdvertise: advertise,
		RaftDataDir:   t.TempDir(),
		Bootstrap:     true,
	})
	if err != nil {
		t.Fatalf("create node with raft_bind=%s and raft_advertise=%s: %v", bind, advertise, err)
	}
	defer node.Close()
	if got := string(node.transport.LocalAddr()); got != advertise {
		t.Fatalf("raft transport advertises %q, want %q", got, advertise)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !node.IsLeader() {
		time.Sleep(20 * time.Millisecond)
	}
	if !node.IsLeader() {
		t.Fatalf("node did not become leader, state=%s", node.State())
	}
	members, err := node.Members()
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].Address != advertise {
		t.Fatalf("raft configuration = %#v, want one member advertising %s", members, advertise)
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestLeaderBroadcastIsObserved(t *testing.T) {
	broadcaster, err := NewBroadcaster("127.0.0.1:39997", "cluster-a", "node-a", "127.0.0.1:7949", 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer broadcaster.Close()
	observed := make(chan LeaderAnnouncement, 1)
	broadcaster.SetObserver(func(value LeaderAnnouncement) { observed <- value })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = broadcaster.Run(ctx, func() bool { return false }) }()
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 39997})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte(`{"cluster_id":"cluster-a","node_id":"node-b","address":"127.0.0.2:7949","at":"2027-01-01T00:00:00Z"}`))
	select {
	case value := <-observed:
		if value.NodeID != "node-b" {
			t.Fatalf("unexpected node %s", value.NodeID)
		}
	case <-time.After(time.Second):
		t.Fatal("leader broadcast was not observed")
	}
}

func TestSingleNodeRestartSkipsBootstrapOnExistingState(t *testing.T) {
	root := t.TempDir()
	cfg := Config{
		NodeID:      "node-a",
		ClusterID:   "cluster-a",
		RaftBind:    "127.0.0.1:0",
		RaftDataDir: root,
		Bootstrap:   true,
	}
	first, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !first.IsLeader() {
		time.Sleep(20 * time.Millisecond)
	}
	if !first.IsLeader() {
		t.Fatalf("first node did not become leader, state=%s", first.State())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := New(cfg)
	if err != nil {
		t.Fatalf("restart with bootstrap=true should reuse persisted state: %v", err)
	}
	defer second.Close()
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !second.IsLeader() {
		time.Sleep(20 * time.Millisecond)
	}
	if !second.IsLeader() {
		t.Fatalf("restarted node did not become leader, state=%s", second.State())
	}
}
