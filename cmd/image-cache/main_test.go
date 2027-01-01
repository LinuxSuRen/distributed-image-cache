package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func TestManagementAPIAndEmbeddedUI(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NodeID: "node-a", ClusterID: "cluster-a", Upstream: "https://registry.example", StoragePath: t.TempDir(), MaxCacheBytes: 1024}
	handler := proxyHandler(http.NotFoundHandler(), nil, blobs, cfg)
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
