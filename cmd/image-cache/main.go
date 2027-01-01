package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net/http"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/cluster"
	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/p2p"
	"github.com/linuxsuren/distributed-image-cache/internal/registry"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func main() {
	configPath := flag.String("config", "configs/dev.yaml", "path to configuration")
	flag.Parse()
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := run(cfg); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func run(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	blobs, err := store.NewFileStore(cfg.StoragePath)
	if err != nil {
		return err
	}
	upstream, err := registry.NewClient(cfg.Upstream)
	if err != nil {
		return err
	}
	peers := p2p.NewSource(cfg.Peers)
	source := registry.FallbackSource{First: peers, Second: registry.UpstreamSource{Client: upstream}}
	proxy, err := registry.NewProxy(blobs, upstream, source, cfg.StoragePath+"/manifests", cfg.CacheTTL.Duration())
	if err != nil {
		return err
	}

	clusterNode, err := newClusterNode(cfg)
	if err != nil {
		return err
	}
	if clusterNode != nil {
		go func() {
			if err := clusterNode.Start(ctx); err != nil && ctx.Err() == nil {
				log.Printf("cluster broadcaster: %v", err)
			}
		}()
		defer clusterNode.Close()
	}

	proxyServer := &http.Server{Addr: cfg.Listen, Handler: proxyHandler(proxy, clusterNode)}
	peerServer := &http.Server{Addr: cfg.PeerListen, Handler: p2p.NewServer(blobs)}
	errorsCh := make(chan error, 2)
	go func() {
		log.Printf("registry proxy listening on %s", cfg.Listen)
		errorsCh <- proxyServer.ListenAndServe()
	}()
	go func() {
		log.Printf("peer cache listening on %s", cfg.PeerListen)
		errorsCh <- peerServer.ListenAndServe()
	}()
	go garbageCollector(ctx, blobs, cfg.MaxCacheBytes, cfg.GCInterval.Duration())
	if clusterNode != nil {
		go clusterNode.AutoJoin(ctx, cfg.ControlPeers)
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = proxyServer.Shutdown(shutdownCtx)
		_ = peerServer.Shutdown(shutdownCtx)
		return nil
	case err := <-errorsCh:
		_ = proxyServer.Shutdown(context.Background())
		_ = peerServer.Shutdown(context.Background())
		return err
	}
}

func newClusterNode(cfg config.Config) (*cluster.Node, error) {
	if cfg.NodeID == "" || cfg.ClusterID == "" || cfg.RaftBind == "" {
		return nil, nil
	}
	dataDir := cfg.RaftDataDir
	if dataDir == "" {
		dataDir = cfg.StoragePath + "/raft"
	}
	return cluster.New(cluster.Config{NodeID: cfg.NodeID, ClusterID: cfg.ClusterID, RaftBind: cfg.RaftBind, RaftAdvertise: cfg.RaftAdvertise, RaftDataDir: dataDir, BroadcastAddress: cfg.BroadcastAddress, BroadcastInterval: cfg.BroadcastInterval.Duration(), Bootstrap: cfg.Bootstrap})
}

func proxyHandler(proxy http.Handler, clusterNode *cluster.Node) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v2/", proxy)
	mux.Handle("/v2", proxy)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte("image_cache_up 1\n"))
	})
	if clusterNode != nil {
		mux.HandleFunc("/cluster/v1/join", clusterNode.JoinHandler)
		mux.HandleFunc("/cluster/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, clusterNode.Status()) })
	}
	return mux
}

func garbageCollector(ctx context.Context, blobs *store.FileStore, maxBytes int64, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := collect(ctx, blobs, maxBytes); err != nil {
				log.Printf("cache garbage collection: %v", err)
			}
		}
	}
}

func collect(ctx context.Context, blobs *store.FileStore, maxBytes int64) error {
	entries, err := blobs.List(ctx)
	if err != nil {
		return err
	}
	var total int64
	for _, entry := range entries {
		total += entry.Size
	}
	if total <= maxBytes {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Accessed < entries[j].Accessed })
	for _, entry := range entries {
		if total <= maxBytes {
			break
		}
		if err := blobs.Remove(ctx, entry.Digest); err != nil {
			return err
		}
		total -= entry.Size
	}
	return nil
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
