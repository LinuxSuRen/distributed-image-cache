package p2p

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

func TestServerSupportsHTTPRangeRequests(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if err := blobs.Put(context.Background(), digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(blobs))
	defer server.Close()
	request, err := http.NewRequest(http.MethodGet, server.URL+"/cache/v1/blobs/"+digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Range", "bytes=1-3")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusPartialContent || string(body) != "ell" {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
}

func TestServerCanRequireClusterToken(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if err := blobs.Put(context.Background(), digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(blobs, "secret"))
	defer server.Close()
	response, err := http.Get(server.URL + "/cache/v1/blobs/" + digest)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", response.StatusCode)
	}
	request, err := http.NewRequest(http.MethodGet, server.URL+"/cache/v1/blobs/"+digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer secret")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("authorized status=%d", response.StatusCode)
	}
}

func TestPeerHealthProbe(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(blobs, "secret"))
	defer server.Close()
	source := NewSource([]string{server.URL}, "secret")
	status := source.Health(context.Background())
	if len(status) != 1 || !status[0].Healthy || status[0].StatusCode != http.StatusOK {
		t.Fatalf("unexpected peer status %#v", status)
	}
}

func TestSourceDownloadsLargeBlobInRanges(t *testing.T) {
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("range-data-"), 2<<20)
	hash := sha256.Sum256(data)
	digest := "sha256:" + hex.EncodeToString(hash[:])
	if err := blobs.Put(context.Background(), digest, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(blobs))
	defer server.Close()
	source := NewSource([]string{server.URL})
	reader, err := source.FetchBlob(context.Background(), "library/test", digest)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	result, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result, data) {
		t.Fatalf("downloaded blob differs, got=%d want=%d", len(result), len(data))
	}
}

func TestSourcePrefersPeerWithSuccessfulHistory(t *testing.T) {
	digest := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	badCalls := 0
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		badCalls++
		http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
	}))
	defer bad.Close()

	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Put(context.Background(), digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	good := httptest.NewServer(NewServer(blobs))
	defer good.Close()

	source := NewSourceForRegistry([]string{bad.URL, good.URL}, "https://registry-1.docker.io")
	for i := 0; i < 2; i++ {
		reader, fetchErr := source.FetchBlob(context.Background(), "library/test", digest)
		if fetchErr != nil {
			t.Fatal(fetchErr)
		}
		_, _ = io.Copy(io.Discard, reader)
		_ = reader.Close()
	}
	if badCalls != 1 {
		t.Fatalf("bad peer calls=%d, want one initial failure before it is deprioritized", badCalls)
	}
}

func TestSourceCircuitBreakerSkipsOpenPeer(t *testing.T) {
	source := NewSourceForRegistry([]string{"http://bad", "http://good"}, "https://registry-1.docker.io")
	for i := 0; i < peerCircuitFailureThreshold; i++ {
		source.recordResult("library/test", "http://bad", time.Second, errors.New("request timeout"))
	}
	source.recordResult("library/test", "http://good", 10*time.Millisecond, nil)

	peers := source.orderedPeers("library/test")
	if len(peers) != 1 || peers[0] != "http://good" {
		t.Fatalf("ordered peers=%v, want only the healthy peer", peers)
	}
	otherRepositoryPeers := source.orderedPeers("library/other")
	if len(otherRepositoryPeers) != 2 || otherRepositoryPeers[0] != "http://bad" {
		t.Fatalf("other repository peers=%v, want independent initial ordering", otherRepositoryPeers)
	}
}

func TestSourceDoesNotCircuitOnExpectedBlobMiss(t *testing.T) {
	source := NewSourceForRegistry([]string{"http://missing", "http://other"}, "https://registry-1.docker.io")
	for i := 0; i < peerCircuitFailureThreshold; i++ {
		source.recordResult("library/test", "http://missing", time.Second, peerHTTPError{status: http.StatusNotFound, text: "blob not found"})
	}

	peers := source.orderedPeers("library/test")
	if len(peers) != 2 || peers[0] != "http://missing" {
		t.Fatalf("ordered peers=%v, want a missing blob to leave the peer eligible", peers)
	}
}
