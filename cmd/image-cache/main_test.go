package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/dockerdaemon"
	"github.com/linuxsuren/distributed-image-cache/internal/p2p"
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
	originalOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(originalOutput) })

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
