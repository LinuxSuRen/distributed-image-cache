package p2p

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

func TestPeerHealthProbesAreConcurrentAndBounded(t *testing.T) {
	timeout := 250 * time.Millisecond
	peers := []string{
		startBlackholePeer(t),
		startBlackholePeer(t),
		startBlackholePeer(t),
		startBlackholePeer(t),
	}
	source := NewSourceWithTimeout(peers, timeout)
	started := time.Now()
	statuses := source.Health(context.Background())
	elapsed := time.Since(started)
	// Four sequential probes would take at least 1s. Concurrent probes should
	// finish close to one timeout even when the scheduler is busy.
	if elapsed >= 4*timeout {
		t.Fatalf("health probes took %s for %d timed out peers, want concurrent completion near %s", elapsed, len(peers), timeout)
	}
	if len(statuses) != len(peers) {
		t.Fatalf("peer statuses=%d, want %d", len(statuses), len(peers))
	}
	for _, status := range statuses {
		if status.Healthy {
			t.Fatalf("timed out peer reported healthy: %#v", status)
		}
		if status.Error == "" {
			t.Fatalf("timed out peer has no error: %#v", status)
		}
		if status.FailureCount == 0 {
			t.Fatalf("timed out peer failure was not recorded: %#v", status)
		}
	}
}

func TestSourceRecordsSuccessOnlyAfterDigestVerification(t *testing.T) {
	data := []byte("verified blob")
	digest := testBlobDigest(data)
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := blobs.Put(context.Background(), digest, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(NewServer(blobs))
	defer server.Close()
	source := NewSourceWithTimeout([]string{server.URL}, time.Second)
	reader, err := source.FetchBlob(context.Background(), "library/test", digest)
	if err != nil {
		t.Fatal(err)
	}
	status := PeerStatus{URL: server.URL}
	source.addHealthSnapshot(&status, server.URL)
	if status.SuccessCount != 0 {
		t.Fatalf("peer success was counted before the payload was verified: %#v", status)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	status = PeerStatus{URL: server.URL}
	source.addHealthSnapshot(&status, server.URL)
	if status.SuccessCount != 1 || status.FailureCount != 0 {
		t.Fatalf("verified fetch stats=%#v, want one success and no failures", status)
	}
}

func TestSourceRejectsCorruptPeerBlobAndRecordsFailure(t *testing.T) {
	data := []byte("hello")
	digest := testBlobDigest(data)
	corrupt := bytes.Repeat([]byte("x"), len(data))
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/cache/v1/health":
			_, _ = w.Write([]byte(`{"data":{"healthy":true}}`))
		case strings.Contains(r.URL.Path, "/cache/v1/blobs/"):
			w.Header().Set("Content-Length", strconv.Itoa(len(corrupt)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(corrupt)
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	source := NewSourceWithTimeout([]string{peer.URL}, time.Second)
	reader, err := source.FetchBlob(context.Background(), "library/test", digest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, reader); err == nil {
		t.Fatal("corrupt peer payload was accepted")
	} else if !strings.Contains(err.Error(), "digest") {
		t.Fatalf("unexpected corrupt payload error: %v", err)
	}
	_ = reader.Close()
	status := PeerStatus{URL: peer.URL}
	source.addHealthSnapshot(&status, peer.URL)
	if status.SuccessCount != 0 || status.FailureCount == 0 {
		t.Fatalf("corrupt peer fetch stats=%#v, want a recorded failure and no success", status)
	}
	if status.LastFetchError == "" {
		t.Fatalf("corrupt peer fetch error is missing: %#v", status)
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

// startBlackholePeer accepts TCP connections but never writes an HTTP
// response, matching a frozen peer process or a network black hole.
func startBlackholePeer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu       sync.Mutex
		accepted []net.Conn
	)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-acceptDone
		mu.Lock()
		for _, conn := range accepted {
			_ = conn.Close()
		}
		mu.Unlock()
	})
	return "http://" + listener.Addr().String()
}

func testBlobDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
