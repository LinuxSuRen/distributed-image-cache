package p2p

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func TestSourceChunkedFetchRemovesTemporaryBlobAfterClose(t *testing.T) {
	storeDir := t.TempDir()
	tempDir := isolateTempDir(t)

	size := chunkThreshold + (1 << 20)
	data := bytes.Repeat([]byte("0123456789abcdef"), int(size/16))
	digest := testBlobDigest(data)
	blobs, err := store.NewFileStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Put(context.Background(), digest, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}

	peerService := NewServer(blobs)
	var rangeRequests int64
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
			atomic.AddInt64(&rangeRequests, 1)
		}
		peerService.ServeHTTP(w, r)
	}))
	defer peer.Close()

	source := NewSourceWithTimeout([]string{peer.URL}, time.Minute)
	reader, err := source.FetchBlob(context.Background(), "library/test", digest)
	if err != nil {
		t.Fatal(err)
	}
	result, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr != nil {
		t.Fatalf("close chunked blob reader: %v", closeErr)
	}
	if !bytes.Equal(result, data) {
		t.Fatalf("chunked blob payload differs, got %d bytes want %d", len(result), len(data))
	}
	if atomic.LoadInt64(&rangeRequests) == 0 {
		t.Fatal("chunked peer fetch did not issue range requests")
	}
	assertNoTemporaryBlobs(t, tempDir)
}

func TestSourceChunkedFetchFailureRemovesTemporaryBlob(t *testing.T) {
	tempDir := isolateTempDir(t)
	size := chunkThreshold + (1 << 20)
	var rangeRequests int64
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Range") != "" {
			atomic.AddInt64(&rangeRequests, 1)
		}
		http.Error(w, "range unavailable", http.StatusServiceUnavailable)
	}))
	defer peer.Close()

	source := NewSourceWithTimeout([]string{peer.URL}, time.Minute)
	digest := "sha256:" + strings.Repeat("a", 64)
	reader, err := source.FetchBlob(context.Background(), "library/test", digest)
	if err == nil {
		_ = reader.Close()
		t.Fatal("chunked peer fetch unexpectedly succeeded")
	}
	if atomic.LoadInt64(&rangeRequests) == 0 {
		t.Fatal("failure test did not issue a range request")
	}
	assertNoTemporaryBlobs(t, tempDir)
}

func isolateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	return dir
}

func assertNoTemporaryBlobs(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".image-cache-blob-") {
			t.Fatalf("temporary blob was left behind: %s", entry.Name())
		}
	}
}

func TestPeerBlobSourceLabelRedactsCredentials(t *testing.T) {
	source := peerBlobSource{peer: "http://user:password@peer.example:7947"}
	if got := source.SourceLabel(); got != "peer:http://peer.example:7947" {
		t.Fatalf("source label=%q", got)
	}
	if got := (peerBlobSource{}).SourceLabel(); got != "peer" {
		t.Fatalf("empty source label=%q", got)
	}
}
