package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/dockerdaemon"
	"github.com/linuxsuren/distributed-image-cache/internal/p2p"
	"github.com/linuxsuren/distributed-image-cache/internal/registry"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func TestDockerCommandsUsePlatformDefaultConfigPath(t *testing.T) {
	defaultPath, err := dockerdaemon.DefaultConfigPath(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"image-cache docker configure", "image-cache docker probe"} {
		flags, path, err := newDockerDaemonFlagSet(name)
		if err != nil {
			t.Fatal(err)
		}
		if *path != defaultPath {
			t.Fatalf("%s default path=%q, want %q", name, *path, defaultPath)
		}
		for _, flagName := range []string{"daemon-config", "config"} {
			flag := flags.Lookup(flagName)
			if flag == nil || flag.DefValue != defaultPath {
				t.Fatalf("%s -%s default=%v, want %q", name, flagName, flag, defaultPath)
			}
		}
		var output strings.Builder
		flags.SetOutput(&output)
		flags.PrintDefaults()
		if !strings.Contains(output.String(), defaultPath) {
			t.Fatalf("%s help should show default %q: %s", name, defaultPath, output.String())
		}
	}
}

func TestManagementAPIAndEmbeddedUI(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: "https://registry.example", Upstreams: map[string]string{"ghcr-cache.example": "https://ghcr.io"}, StoragePath: t.TempDir(), MaxCacheBytes: 1024}
	handler := proxyHandler(http.NotFoundHandler(), nil, blobs, cfg, nil, p2p.NewSource(nil))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/overview", nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("overview status=%d", response.Code)
	}
	var envelope struct {
		Data overviewResponse `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.NodeID != "node-a" || envelope.Data.Cache.BlobCount != 0 || envelope.Data.Upstreams["ghcr-cache.example"] != "https://ghcr.io" {
		t.Fatalf("unexpected overview %#v", envelope.Data)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("ui status=%d", response.Code)
	}
	if !contains(response.Body.String(), "Image Cache 控制台") {
		t.Fatal("embedded UI title missing")
	}
}

func contains(value, needle string) bool { return strings.Contains(value, needle) }

func TestCacheManagementAPIRequiresAdminTokenForDelete(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if err := blobs.Put(context.Background(), digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: "https://registry.example", StoragePath: t.TempDir(), MaxCacheBytes: 1024, AdminToken: "secret", EnableAdminOps: true}
	handler := proxyHandler(http.NotFoundHandler(), nil, blobs, cfg, nil, p2p.NewSource(nil))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/cache/blobs", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), digest) {
		t.Fatalf("unexpected list response %d %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/api/cache/blobs/"+digest, nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("unauthorized delete status=%d", response.Code)
	}
	request := httptest.NewRequest(http.MethodDelete, "/api/cache/blobs/"+digest, nil)
	request.Header.Set("Authorization", "Bearer secret")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("authorized delete status=%d", response.Code)
	}
}

func TestNodesAPIWorksInStandaloneMode(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: "https://registry.example", StoragePath: t.TempDir(), MaxCacheBytes: 1024}
	handler := proxyHandler(http.NotFoundHandler(), nil, blobs, cfg, nil, p2p.NewSource(nil))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/nodes", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "node-a") {
		t.Fatalf("unexpected nodes response %d %s", response.Code, response.Body.String())
	}
}

func TestRoutingConfigAPIUpdatesRoutesWithAdminToken(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Listen: "127.0.0.1:5000", PeerListen: "127.0.0.1:7947", Upstream: "https://registry.example", Upstreams: map[string]string{}, StoragePath: t.TempDir(), CacheTTL: config.Duration(time.Minute), GCInterval: config.Duration(time.Minute), MaxCacheBytes: 1024, AdminToken: "secret", EnableAdminOps: true, ConfigPath: t.TempDir() + "/config.yaml"}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(http.NotFoundHandler(), nil, blobs, runtime, nil, runtime)
	request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"https://new.example","upstreams":{"ghcr-cache.example":"https://ghcr.io"}}`))
	request.Header.Set("Authorization", "Bearer secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || runtime.Current().Upstream != "https://new.example" {
		t.Fatalf("unexpected config update %d %s %#v", response.Code, response.Body.String(), runtime.Current())
	}
	request = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"http://plain.example","upstreams":{"ghcr-cache.example":"http://ghcr.io"}}`))
	request.Header.Set("Authorization", "Bearer secret")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || runtime.Current().Upstream != "http://plain.example" {
		t.Fatalf("http upstream should be accepted: status=%d response=%s", response.Code, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"https://blocked.example"}`))
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unauthorized config update status=%d", response.Code)
	}
}

func TestRoutingConfigAPISaveKeepsEnvironmentTokensOutOfFile(t *testing.T) {
	t.Setenv("IMAGE_CACHE_ADMIN_TOKEN", "env-secret-admin")
	t.Setenv("IMAGE_CACHE_CLUSTER_TOKEN", "env-secret-cluster")
	path := t.TempDir() + "/config.yaml"
	content := "listen: 127.0.0.1:5000\npeer_listen: 127.0.0.1:7947\nupstream: https://registry.example\nstorage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 1024\nenable_admin_operations: true\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(http.NotFoundHandler(), nil, blobs, runtime, nil, runtime)
	request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"https://new.example","upstreams":{"ghcr-cache.example":"https://ghcr.io"}}`))
	request.Header.Set("Authorization", "Bearer env-secret-admin")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("config update status=%d %s", response.Code, response.Body.String())
	}
	current := runtime.Current()
	if current.AdminToken != "env-secret-admin" || current.ClusterToken != "env-secret-cluster" {
		t.Fatalf("runtime lost environment tokens after save: %#v", current)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "env-secret-admin") || strings.Contains(string(raw), "env-secret-cluster") {
		t.Fatalf("environment tokens leaked into config:\n%s", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("config mode=%#o without persisted tokens, want 0644", info.Mode().Perm())
	}

	request = httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"https://second.example"}`))
	request.Header.Set("Authorization", "Bearer env-secret-admin")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("environment admin token stopped working after save: status=%d %s", response.Code, response.Body.String())
	}
}

func TestRoutingUpdateUsesNewManifestUpstreamImmediately(t *testing.T) {
	newUpstream := func(calls *atomic.Int32, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/manifests/") {
				http.NotFound(w, r)
				return
			}
			calls.Add(1)
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = io.WriteString(w, body)
		}))
	}
	var oldDefaultCalls, oldRouteCalls, newDefaultCalls, newRouteCalls atomic.Int32
	oldDefault := newUpstream(&oldDefaultCalls, `{"source":"old-default"}`)
	defer oldDefault.Close()
	oldRoute := newUpstream(&oldRouteCalls, `{"source":"old-route"}`)
	defer oldRoute.Close()
	newDefault := newUpstream(&newDefaultCalls, `{"source":"new-default"}`)
	defer newDefault.Close()
	newRoute := newUpstream(&newRouteCalls, `{"source":"new-route"}`)
	defer newRoute.Close()

	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen:         "127.0.0.1:5000",
		PeerListen:     "127.0.0.1:7947",
		Upstream:       oldDefault.URL,
		Upstreams:      map[string]string{"route.example": oldRoute.URL},
		StoragePath:    t.TempDir(),
		CacheTTL:       config.Duration(time.Hour),
		GCInterval:     config.Duration(time.Hour),
		MaxCacheBytes:  1 << 20,
		AdminToken:     "secret",
		EnableAdminOps: true,
		ConfigPath:     filepath.Join(t.TempDir(), "config.yaml"),
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxyWithResolver(blobs, runtime.resolver, filepath.Join(cfg.StoragePath, "manifests"), cfg.CacheTTL.Duration())
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(proxy, nil, blobs, runtime, proxy, runtime)
	fetch := func(host string) string {
		request := httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil)
		request.Host = host
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("manifest request for %s status=%d body=%s", host, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	if got := fetch("cache.example"); got != `{"source":"old-default"}` {
		t.Fatalf("old default manifest %q", got)
	}
	if got := fetch("route.example"); got != `{"source":"old-route"}` {
		t.Fatalf("old route manifest %q", got)
	}

	payload, err := json.Marshal(map[string]any{"upstream": newDefault.URL, "upstreams": map[string]string{"route.example": newRoute.URL}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(string(payload)))
	request.Header.Set("Authorization", "Bearer secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("config update status=%d body=%s", response.Code, response.Body.String())
	}

	if got := fetch("cache.example"); got != `{"source":"new-default"}` {
		t.Fatalf("new default manifest %q", got)
	}
	if got := fetch("route.example"); got != `{"source":"new-route"}` {
		t.Fatalf("new route manifest %q", got)
	}
	if got := oldDefaultCalls.Load(); got != 1 {
		t.Fatalf("old default upstream calls=%d", got)
	}
	if got := oldRouteCalls.Load(); got != 1 {
		t.Fatalf("old route upstream calls=%d", got)
	}
	if got := newDefaultCalls.Load(); got != 1 {
		t.Fatalf("new default upstream calls=%d", got)
	}
	if got := newRouteCalls.Load(); got != 1 {
		t.Fatalf("new route upstream calls=%d", got)
	}
}

func TestCollectEvictsOldestBlobAndManifestUnderMaxCacheBytes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/manifests/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
		_, _ = fmt.Fprintf(w, `{"tag":%q}`, filepath.Base(r.URL.Path))
	}))
	defer upstream.Close()
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifestDir := t.TempDir()
	client, err := registry.NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxy(blobs, client, registry.UpstreamSource{Client: client}, manifestDir, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	blobA := strings.Repeat("a", 300)
	blobB := strings.Repeat("b", 400)
	digestA := putTestBlob(t, blobs, blobA)
	digestB := putTestBlob(t, blobs, blobB)
	for _, tag := range []string{"first", "second"} {
		response := httptest.NewRecorder()
		proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/"+tag, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("manifest %s status=%d body=%s", tag, response.Code, response.Body.String())
		}
	}
	manifestEntries, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(manifestEntries) != 2 {
		t.Fatalf("manifest entries=%d", len(manifestEntries))
	}
	now := time.Now()
	setBlobTime := func(digest string, at time.Time) {
		path := filepath.Join(blobs.Root(), "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	setManifestTime := func(key string, at time.Time) {
		for _, suffix := range []string{".body", ".meta"} {
			if err := os.Chtimes(filepath.Join(manifestDir, key+suffix), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	setBlobTime(digestA, now.Add(-4*time.Minute))
	setManifestTime(manifestEntries[0].Key, now.Add(-3*time.Minute))
	setBlobTime(digestB, now.Add(-2*time.Minute))
	setManifestTime(manifestEntries[1].Key, now.Add(-1*time.Minute))

	total := int64(len(blobA)+len(blobB)) + manifestEntries[0].Size + manifestEntries[1].Size
	maxBytes := total - int64(len(blobA)) - manifestEntries[0].Size
	if err := collect(context.Background(), blobs, proxy, maxBytes, now); err != nil {
		t.Fatal(err)
	}
	remainingBlobs, err := blobs.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(remainingBlobs) != 1 || remainingBlobs[0].Digest != digestB {
		t.Fatalf("unexpected remaining blobs %#v", remainingBlobs)
	}
	remainingManifests, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(remainingManifests) != 1 || remainingManifests[0].Key != manifestEntries[1].Key {
		t.Fatalf("unexpected remaining manifests %#v", remainingManifests)
	}
	stats, err := proxy.ManifestStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Count != 1 || stats.Bytes != manifestEntries[1].Size {
		t.Fatalf("unexpected manifest stats after eviction %#v", stats)
	}
	totalAfter := remainingBlobs[0].Size + stats.Bytes
	if totalAfter != maxBytes {
		t.Fatalf("remaining cache bytes=%d, want %d", totalAfter, maxBytes)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: upstream.URL, StoragePath: blobs.Root(), MaxCacheBytes: maxBytes}
	handler := proxyHandler(proxy, nil, blobs, cfg, proxy, p2p.NewSource(nil))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", response.Code, response.Body.String())
	}
	var envelope struct {
		Data overviewResponse `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Cache.Bytes != totalAfter || envelope.Data.Cache.ManifestCount != 1 || envelope.Data.Cache.MaxBytes != maxBytes {
		t.Fatalf("unexpected overview after collection %#v", envelope.Data.Cache)
	}
	diskBytes := diskUsageBytes(t, filepath.Join(blobs.Root(), "blobs", "sha256")) + diskUsageBytes(t, manifestDir)
	if diskBytes != envelope.Data.Cache.Bytes {
		t.Fatalf("disk usage=%d, overview bytes=%d", diskBytes, envelope.Data.Cache.Bytes)
	}
	for _, suffix := range []string{".body", ".meta"} {
		if _, err := os.Stat(filepath.Join(manifestDir, manifestEntries[0].Key+suffix)); !os.IsNotExist(err) {
			t.Fatalf("evicted manifest file %s still exists", suffix)
		}
	}
	files, err := os.ReadDir(manifestDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("unexpected manifest directory contents: %v", files)
	}
	assertNoTempFiles(t, manifestDir)
}

func TestCollectRemovesExpiredManifests(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/manifests/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = io.WriteString(w, `{"schemaVersion":2}`)
	}))
	defer upstream.Close()
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifestDir := t.TempDir()
	client, err := registry.NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxy(blobs, client, registry.UpstreamSource{Client: client}, manifestDir, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"expired", "kept"} {
		response := httptest.NewRecorder()
		proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/"+tag, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("manifest %s status=%d body=%s", tag, response.Code, response.Body.String())
		}
	}
	entries, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("manifest entries=%d", len(entries))
	}
	expiredAt := time.Now().Add(-2 * time.Minute)
	for _, suffix := range []string{".body", ".meta"} {
		if err := os.Chtimes(filepath.Join(manifestDir, entries[0].Key+suffix), expiredAt, expiredAt); err != nil {
			t.Fatal(err)
		}
	}
	if err := collect(context.Background(), blobs, proxy, 1<<20, time.Now()); err != nil {
		t.Fatal(err)
	}
	remaining, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].Key != entries[1].Key {
		t.Fatalf("unexpected remaining manifests %#v", remaining)
	}
	stats, err := proxy.ManifestStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Count != 1 || stats.Bytes != entries[1].Size {
		t.Fatalf("unexpected manifest stats after expiry cleanup %#v", stats)
	}
	assertNoTempFiles(t, manifestDir)
}

func TestOverviewAndMetricsIncludeManifestCache(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/manifests/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("b", 64))
		_, _ = io.WriteString(w, `{"schemaVersion":2}`)
	}))
	defer upstream.Close()
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blobBody := "hello"
	putTestBlob(t, blobs, blobBody)
	manifestDir := t.TempDir()
	client, err := registry.NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxy(blobs, client, registry.UpstreamSource{Client: client}, manifestDir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: upstream.URL, StoragePath: blobs.Root(), MaxCacheBytes: 1 << 20}
	handler := proxyHandler(proxy, nil, blobs, cfg, proxy, p2p.NewSource(nil))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("manifest status=%d body=%s", response.Code, response.Body.String())
	}
	manifestStats, err := proxy.ManifestStats()
	if err != nil {
		t.Fatal(err)
	}
	if manifestStats.Count != 1 || manifestStats.Bytes == 0 {
		t.Fatalf("unexpected manifest stats %#v", manifestStats)
	}
	totalBytes := int64(len(blobBody)) + manifestStats.Bytes

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", response.Code, response.Body.String())
	}
	var envelope struct {
		Data overviewResponse `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data.Cache.Bytes != totalBytes {
		t.Fatalf("overview cache bytes=%d, want %d", envelope.Data.Cache.Bytes, totalBytes)
	}
	if envelope.Data.Cache.BlobCount != 1 || envelope.Data.Cache.ManifestCount != 1 || envelope.Data.Cache.ManifestBytes != manifestStats.Bytes {
		t.Fatalf("unexpected overview cache stats %#v", envelope.Data.Cache)
	}
	if !strings.Contains(response.Body.String(), `"manifest_count":1`) || !strings.Contains(response.Body.String(), `"manifest_bytes":`) {
		t.Fatalf("overview JSON missing manifest fields: %s", response.Body.String())
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("metrics status=%d body=%s", response.Code, response.Body.String())
	}
	metrics := response.Body.String()
	for _, line := range []string{
		fmt.Sprintf("image_cache_manifest_count %d", manifestStats.Count),
		fmt.Sprintf("image_cache_manifest_bytes %d", manifestStats.Bytes),
		fmt.Sprintf("image_cache_blob_bytes %d", len(blobBody)),
		fmt.Sprintf("image_cache_bytes %d", totalBytes),
	} {
		if !strings.Contains(metrics, line) {
			t.Fatalf("metrics missing %q:\n%s", line, metrics)
		}
	}
}

func TestRoutingConfigSaveFailureReturnsStableErrorAndLogsDetail(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blocker := t.TempDir() + "/blocker"
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen: "127.0.0.1:5000", PeerListen: "127.0.0.1:7947", Upstream: "https://registry.example", Upstreams: map[string]string{},
		StoragePath: t.TempDir(), CacheTTL: config.Duration(time.Minute), GCInterval: config.Duration(time.Minute), MaxCacheBytes: 1024,
		AdminToken: "secret", EnableAdminOps: true, ConfigPath: blocker + "/config.yaml",
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(http.NotFoundHandler(), nil, blobs, runtime, nil, runtime)

	var logs strings.Builder
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"https://new.example","upstreams":{}}`))
	request.Header.Set("Authorization", "Bearer secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("unexpected save failure status %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Error.Code != "config_save_failed" {
		t.Fatalf("error code=%q, response=%s", payload.Error.Code, response.Body.String())
	}
	if payload.Error.Message == "" {
		t.Fatal("save failure must include a user-facing message")
	}
	for _, leaked := range []string{blocker, "blocker", "config.yaml", "mkdir", "not a directory", "create config directory"} {
		if strings.Contains(response.Body.String(), leaked) {
			t.Fatalf("response leaked %q: %s", leaked, response.Body.String())
		}
	}
	if !strings.Contains(logs.String(), blocker) {
		t.Fatalf("log should retain the internal path for operators: %q", logs.String())
	}
	if runtime.Current().Upstream != "https://registry.example" {
		t.Fatalf("failed save must not update runtime config: %#v", runtime.Current())
	}
}

func TestRoutingConfigValidationErrorsAreUserFacing(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configPath := t.TempDir() + "/config.yaml"
	cfg := config.Config{
		Listen: "127.0.0.1:5000", PeerListen: "127.0.0.1:7947", Upstream: "https://registry.example", Upstreams: map[string]string{},
		StoragePath: t.TempDir(), CacheTTL: config.Duration(time.Minute), GCInterval: config.Duration(time.Minute), MaxCacheBytes: 1024,
		AdminToken: "secret", EnableAdminOps: true, ConfigPath: configPath,
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(http.NotFoundHandler(), nil, blobs, runtime, nil, runtime)

	tests := []struct {
		name string
		body string
	}{
		{name: "invalid default upstream", body: `{"upstream":"registry.example","upstreams":{}}`},
		{name: "unsupported default upstream scheme", body: `{"upstream":"ftp://127.0.0.1:1","upstreams":{}}`},
		{name: "invalid alias host", body: `{"upstream":"https://new.example","upstreams":{"bad/path":"https://ghcr.io"}}`},
		{name: "invalid alias upstream", body: `{"upstream":"https://new.example","upstreams":{"ghcr-cache.example":"ftp://ghcr.io"}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer secret")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("unexpected validation status %d: %s", response.Code, response.Body.String())
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Error.Code != "invalid_config" {
				t.Fatalf("error code=%q, response=%s", payload.Error.Code, response.Body.String())
			}
			if payload.Error.Message != "配置内容无效，请检查后重试" {
				t.Fatalf("unexpected user-facing message %q", payload.Error.Message)
			}
			if strings.Contains(response.Body.String(), "must be") || strings.Contains(response.Body.String(), "upstreams[") {
				t.Fatalf("response leaked developer detail: %s", response.Body.String())
			}
			if _, err := os.Stat(configPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid update must not persist config, stat error=%v", err)
			}
			if runtime.Current().Upstream != "https://registry.example" {
				t.Fatalf("invalid update changed runtime config: %#v", runtime.Current())
			}
		})
	}
}

func TestRoutingConfigRejectsUnsupportedDefaultUpstreamWithoutPersisting(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configPath := t.TempDir() + "/config.yaml"
	content := "listen: 127.0.0.1:5000\npeer_listen: 127.0.0.1:7947\nupstream: https://registry.example\nupstreams:\n  ghcr-cache.example: https://ghcr.io\nstorage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 1024\nenable_admin_operations: true\nadmin_token: secret\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(http.NotFoundHandler(), nil, blobs, runtime, nil, runtime)

	request := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"upstream":"ftp://127.0.0.1:1","upstreams":{}}`))
	request.Header.Set("Authorization", "Bearer secret")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unexpected status %d: %s", response.Code, response.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != content {
		t.Fatalf("rejected update changed the config file:\n%s", raw)
	}
	current := runtime.Current()
	if current.Upstream != "https://registry.example" || current.Upstreams["ghcr-cache.example"] != "https://ghcr.io" {
		t.Fatalf("rejected update changed runtime config: %#v", current)
	}
}

func TestPeersAPIReportsHealthPerRoute(t *testing.T) {
	const token = "peer-secret"
	good := []byte("hello")
	bad := []byte("world")
	corrupt := bytes.Repeat([]byte("x"), len(bad))
	digestOf := func(data []byte) string {
		sum := sha256.Sum256(data)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	goodDigest, badDigest := digestOf(good), digestOf(bad)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/cache/v1/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"healthy":true}}`)
		case strings.HasPrefix(r.URL.Path, "/cache/v1/blobs/"):
			var data []byte
			switch {
			case strings.HasSuffix(r.URL.Path, goodDigest):
				data = good
			case strings.HasSuffix(r.URL.Path, badDigest):
				data = corrupt
			default:
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	defaultUpstream := httptest.NewServer(http.NotFoundHandler())
	defer defaultUpstream.Close()
	aliasUpstream := httptest.NewServer(http.NotFoundHandler())
	defer aliasUpstream.Close()

	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen:        "127.0.0.1:5000",
		PeerListen:    "127.0.0.1:7947",
		Upstream:      defaultUpstream.URL,
		Upstreams:     map[string]string{"alias.test": aliasUpstream.URL},
		Peers:         []string{peer.URL},
		PeerTimeout:   config.Duration(time.Second),
		ClusterToken:  token,
		StoragePath:   t.TempDir(),
		CacheTTL:      config.Duration(time.Hour),
		GCInterval:    config.Duration(time.Hour),
		MaxCacheBytes: 1 << 20,
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxyWithResolver(blobs, runtime.resolver, filepath.Join(cfg.StoragePath, "manifests"), cfg.CacheTTL.Duration())
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(proxy, nil, blobs, runtime, proxy, runtime)
	fetchBlob := func(host, digest string) int {
		request := httptest.NewRequest(http.MethodGet, "/v2/library/test/blobs/"+digest, nil)
		request.Host = host
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	if got := fetchBlob("alias.test", goodDigest); got != http.StatusOK {
		t.Fatalf("alias route good blob status=%d", got)
	}
	// The corrupted payload records a peer failure on the alias route before
	// the proxy falls back to that route's upstream.
	if got := fetchBlob("alias.test", badDigest); got == http.StatusOK {
		t.Fatal("alias route corrupt blob unexpectedly succeeded")
	}

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/peers", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("peers status=%d body=%s", response.Code, response.Body.String())
	}
	var payload struct {
		Data struct {
			Items []p2p.PeerStatus `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data.Items) != 2 {
		t.Fatalf("peer items=%#v, want one item per route", payload.Data.Items)
	}
	byRoute := make(map[string]p2p.PeerStatus, len(payload.Data.Items))
	for _, item := range payload.Data.Items {
		if _, exists := byRoute[item.Route]; exists {
			t.Fatalf("duplicate route in peer response: %#v", payload.Data.Items)
		}
		byRoute[item.Route] = item
	}
	defaultStatus, ok := byRoute["default"]
	if !ok {
		t.Fatalf("default route missing from peer response: %#v", payload.Data.Items)
	}
	aliasStatus, ok := byRoute["alias.test"]
	if !ok {
		t.Fatalf("alias route missing from peer response: %#v", payload.Data.Items)
	}
	if aliasStatus.URL != peer.URL || defaultStatus.URL != peer.URL {
		t.Fatalf("peer URLs=%q/%q, want both %q", defaultStatus.URL, aliasStatus.URL, peer.URL)
	}
	if defaultStatus.Upstream != defaultUpstream.URL || aliasStatus.Upstream != aliasUpstream.URL {
		t.Fatalf("route upstreams=%q/%q, want %q/%q", defaultStatus.Upstream, aliasStatus.Upstream, defaultUpstream.URL, aliasUpstream.URL)
	}
	if !defaultStatus.Healthy || !aliasStatus.Healthy {
		t.Fatalf("healthy peer reported unhealthy: %#v", payload.Data.Items)
	}
	if aliasStatus.SuccessCount != 1 || aliasStatus.FailureCount != 1 || aliasStatus.LastFetchError == "" {
		t.Fatalf("alias route stats=%#v, want one success and one failure with the last error", aliasStatus)
	}
	if defaultStatus.SuccessCount != 0 || defaultStatus.FailureCount != 0 {
		t.Fatalf("default route stats=%#v, want no alias route traffic", defaultStatus)
	}
	for _, expected := range []string{`"route":"default"`, `"route":"alias.test"`, `"success_count":1`, `"failure_count":1`} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Fatalf("peer response missing %s: %s", expected, response.Body.String())
		}
	}
}

func TestRoutingUpdateRefreshesPeerHealthRoutes(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cache/v1/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer peer.Close()

	cfg := config.Config{
		Listen:         "127.0.0.1:5000",
		PeerListen:     "127.0.0.1:7947",
		Upstream:       "https://old-default.example",
		Upstreams:      map[string]string{"old-route.example": "https://old-upstream.example"},
		Peers:          []string{peer.URL},
		PeerTimeout:    config.Duration(time.Second),
		StoragePath:    t.TempDir(),
		CacheTTL:       config.Duration(time.Hour),
		GCInterval:     config.Duration(time.Hour),
		MaxCacheBytes:  1 << 20,
		AdminToken:     "secret",
		EnableAdminOps: true,
		ConfigPath:     filepath.Join(t.TempDir(), "config.yaml"),
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	byRoute := func(statuses []p2p.PeerStatus) map[string]p2p.PeerStatus {
		routes := make(map[string]p2p.PeerStatus, len(statuses))
		for _, status := range statuses {
			routes[status.Route] = status
		}
		return routes
	}
	before := byRoute(runtime.Health(context.Background()))
	if len(before) != 2 || before["default"].Upstream != cfg.Upstream || before["old-route.example"].Upstream != cfg.Upstreams["old-route.example"] {
		t.Fatalf("initial peer routes=%#v", before)
	}
	if _, err := runtime.UpdateRouting("https://new-default.example", map[string]string{"new-route.example": "https://new-upstream.example"}); err != nil {
		t.Fatal(err)
	}
	after := byRoute(runtime.Health(context.Background()))
	if len(after) != 2 {
		t.Fatalf("updated peer routes=%#v, want default and new-route.example", after)
	}
	if _, exists := after["old-route.example"]; exists {
		t.Fatalf("removed route still reports peer health: %#v", after)
	}
	if after["default"].Upstream != "https://new-default.example" || after["new-route.example"].Upstream != "https://new-upstream.example" {
		t.Fatalf("updated peer routes=%#v", after)
	}
}

func TestRegistryRuntimeHealthReturnsEmptySliceWithoutSources(t *testing.T) {
	for _, runtime := range []*registryRuntime{
		{},
		{peerRoutes: []peerHealthRoute{{route: "default"}}},
	} {
		statuses := runtime.Health(context.Background())
		if statuses == nil || len(statuses) != 0 {
			t.Fatalf("health=%#v, want a non-nil empty slice", statuses)
		}
	}
}

func TestCacheCLIListsBlobs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/cache/blobs" || r.URL.Query().Get("limit") != "5" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"items":[{"digest":"sha256:abc","size":12,"accessed":1704067200000000000}],"count":1}}`)
	}))
	defer server.Close()

	var output strings.Builder
	err := runCacheCommand([]string{"list", "--endpoint", server.URL, "--limit", "5"}, &output, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "sha256:abc\t12\t2024-01-01T00:00:00Z") {
		t.Fatalf("unexpected list output %q", output.String())
	}
}

func TestCacheCLIDeletesBlobWithToken(t *testing.T) {
	const digest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/cache/blobs/"+digest {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("missing administrator token")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	var output strings.Builder
	err := runCacheCommand([]string{"delete", "--endpoint", server.URL, "--admin-token", "secret", digest}, &output, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Deleted cached blob "+digest) {
		t.Fatalf("unexpected delete output %q", output.String())
	}
}

func TestCacheCLIRejectsDeleteWithoutToken(t *testing.T) {
	digest := "sha256:" + strings.Repeat("b", 64)
	err := runCacheCommand([]string{"delete", digest}, io.Discard, http.DefaultClient)
	if err == nil || !strings.Contains(err.Error(), "administrator token") {
		t.Fatalf("expected token error, got %v", err)
	}
}

func TestCacheCLIRejectsNonCanonicalDigest(t *testing.T) {
	digest := "sha256:" + strings.Repeat("A", 64)
	err := runCacheCommand([]string{"delete", "--admin-token", "secret", digest}, io.Discard, http.DefaultClient)
	if err == nil || !strings.Contains(err.Error(), "sha256 digest") {
		t.Fatalf("expected digest error, got %v", err)
	}
}

func TestCacheCLIHelpIsSuccessful(t *testing.T) {
	var output strings.Builder
	if err := runCacheCommand([]string{"list", "--help"}, &output, http.DefaultClient); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "-endpoint") {
		t.Fatalf("help output missing endpoint flag: %q", output.String())
	}
}

func TestCacheCLIConvertsServiceErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":"admin_required","message":"管理操作需要管理员令牌"}}`)
	}))
	defer server.Close()

	digest := "sha256:" + strings.Repeat("c", 64)
	err := runCacheCommand([]string{"delete", "--endpoint", server.URL, "--admin-token", "secret", digest}, io.Discard, server.Client())
	if err == nil || !strings.Contains(err.Error(), "管理操作需要管理员令牌") {
		t.Fatalf("unexpected service error: %v", err)
	}
	if strings.Contains(fmt.Sprint(err), "admin_required") || strings.Contains(fmt.Sprint(err), server.URL) || strings.Contains(fmt.Sprint(err), url.PathEscape(digest)) {
		t.Fatalf("service error leaked implementation details: %v", err)
	}
}

func putTestBlob(t *testing.T, blobs *store.FileStore, body string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(body))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if err := blobs.Put(context.Background(), digest, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	return digest
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temporary manifest file left behind: %s", entry.Name())
		}
	}
}

func diskUsageBytes(t *testing.T, dir string) int64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	return total
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestCacheCLIDefaultEndpointUsesPort5050(t *testing.T) {
	var requested string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requested = request.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":{"items":[],"count":0}}`)),
			Request:    request,
		}, nil
	})}
	if err := runCacheCommand([]string{"list"}, io.Discard, client); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(requested, "http://127.0.0.1:5050/api/cache/blobs?") {
		t.Fatalf("cache CLI default endpoint requested %q", requested)
	}
}
