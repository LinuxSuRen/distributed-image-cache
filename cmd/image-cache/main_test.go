package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/p2p"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func TestManagementAPIAndEmbeddedUI(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: "https://registry.example", StoragePath: t.TempDir(), MaxCacheBytes: 1024}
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
	if envelope.Data.NodeID != "node-a" || envelope.Data.Cache.BlobCount != 0 {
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
