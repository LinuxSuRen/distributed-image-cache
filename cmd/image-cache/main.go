package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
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

//go:embed web/*
var uiFiles embed.FS

var version = "dev"
var buildCommit = "unknown"
var buildDate = "unknown"

func printVersion() {
	fmt.Printf("%s (%s, %s)\n", version, buildCommit, buildDate)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		printVersion()
		return
	}
	versionFlag := flag.Bool("version", false, "print version")
	configPath := flag.String("config", "configs/dev.yaml", "path to configuration")
	flag.Parse()
	if *versionFlag {
		printVersion()
		return
	}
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

	proxyServer := &http.Server{Addr: cfg.Listen, Handler: proxyHandler(proxy, clusterNode, blobs, cfg)}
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

func proxyHandler(proxy http.Handler, clusterNode *cluster.Node, blobs *store.FileStore, cfg config.Config) http.Handler {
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
	mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) { overviewHandler(w, r, blobs, clusterNode, cfg) })
	ui, err := fs.Sub(uiFiles, "web")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(ui)))
	}
	if clusterNode != nil {
		mux.HandleFunc("/cluster/v1/join", clusterNode.JoinHandler)
		mux.HandleFunc("/cluster/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, clusterNode.Status()) })
	}
	return mux
}

type overviewResponse struct {
	NodeID      string        `json:"node_id"`
	ClusterID   string        `json:"cluster_id"`
	State       string        `json:"state"`
	Leader      string        `json:"leader"`
	Upstream    string        `json:"upstream"`
	StoragePath string        `json:"storage_path"`
	Cache       cacheOverview `json:"cache"`
}

type cacheOverview struct {
	Bytes     int64 `json:"bytes"`
	BlobCount int   `json:"blob_count"`
	MaxBytes  int64 `json:"max_bytes"`
}

func overviewHandler(w http.ResponseWriter, r *http.Request, blobs *store.FileStore, clusterNode *cluster.Node, cfg config.Config) {
	entries, err := blobs.List(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "cache_list_failed", "读取缓存状态失败")
		return
	}
	var used int64
	for _, entry := range entries {
		used += entry.Size
	}
	response := overviewResponse{NodeID: cfg.NodeID, ClusterID: cfg.ClusterID, State: "Standalone", Upstream: cfg.Upstream, StoragePath: cfg.StoragePath, Cache: cacheOverview{Bytes: used, BlobCount: len(entries), MaxBytes: cfg.MaxCacheBytes}}
	if clusterNode != nil {
		response.State = clusterNode.State()
		response.Leader = clusterNode.Leader()
	}
	writeAPIData(w, response)
}

func writeAPIData(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
}
func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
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
