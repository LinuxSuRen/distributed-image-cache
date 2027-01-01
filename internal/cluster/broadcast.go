package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"
)

type Broadcaster struct {
	address        string
	clusterID      string
	nodeID         string
	raftAddress    string
	onAnnouncement func(LeaderAnnouncement)
	interval       time.Duration
	conn           *net.UDPConn
}

func NewBroadcaster(address, clusterID, nodeID, raftAddress string, interval time.Duration) (*Broadcaster, error) {
	target, err := net.ResolveUDPAddr("udp4", address)
	if err != nil {
		return nil, fmt.Errorf("resolve leader broadcast address: %w", err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: target.Port})
	if err != nil {
		return nil, fmt.Errorf("listen leader broadcast: %w", err)
	}
	return &Broadcaster{address: address, clusterID: clusterID, nodeID: nodeID, raftAddress: raftAddress, interval: interval, conn: conn}, nil
}

func (b *Broadcaster) Run(ctx context.Context, isLeader func() bool) error {
	target, err := net.ResolveUDPAddr("udp4", b.address)
	if err != nil {
		return err
	}
	_ = b.conn.SetWriteBuffer(64 * 1024)
	go b.receive(ctx)
	ticker := time.NewTicker(b.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			if !isLeader() {
				continue
			}
			payload, _ := json.Marshal(LeaderAnnouncement{ClusterID: b.clusterID, NodeID: b.nodeID, Address: b.raftAddress, At: now.UTC()})
			_, _ = b.conn.WriteToUDP(payload, target)
		}
	}
}

func (b *Broadcaster) receive(ctx context.Context) {
	buffer := make([]byte, 16*1024)
	for {
		_ = b.conn.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := b.conn.ReadFromUDP(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		var announcement LeaderAnnouncement
		if json.Unmarshal(buffer[:n], &announcement) != nil || announcement.ClusterID != b.clusterID || announcement.NodeID == b.nodeID {
			continue
		}
		if b.onAnnouncement != nil {
			b.onAnnouncement(announcement)
		}
		_ = strings.TrimSpace(announcement.Address)
	}
}

func (b *Broadcaster) SetObserver(observer func(LeaderAnnouncement)) { b.onAnnouncement = observer }

func (b *Broadcaster) Close() error {
	if b.conn == nil {
		return nil
	}
	return b.conn.Close()
}
