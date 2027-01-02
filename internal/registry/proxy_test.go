package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

type testSource struct {
	body  string
	calls int
}

func (s *testSource) FetchBlob(context.Context, string, string) (io.ReadCloser, error) {
	s.calls++
	return io.NopCloser(strings.NewReader(s.body)), nil
}

func TestProxyCachesManifestAndBlob(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/manifests/"):
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			w.Header().Set("Docker-Content-Digest", "sha256:"+strings.Repeat("a", 64))
			_, _ = w.Write([]byte(`{"schemaVersion":2}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client, err := NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := &testSource{body: "hello"}
	proxy, err := NewProxy(fs, client, source, t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	response, err := http.Get(server.URL + "/v2/library/test/manifests/latest")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("manifest status %s", response.Status)
	}
	_ = response.Body.Close()
	response, err = http.Get(server.URL + "/v2/library/test/manifests/latest")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cached manifest status %s", response.Status)
	}
	_ = response.Body.Close()
	digest := "sha256:" + "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	response, err = http.Get(server.URL + "/v2/library/test/blobs/" + digest)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("blob status %s", response.Status)
	}
	_ = response.Body.Close()
	response, err = http.Get(server.URL + "/v2/library/test/blobs/" + digest)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cached blob status %s", response.Status)
	}
	_ = response.Body.Close()
	if source.calls != 1 {
		t.Fatalf("source calls=%d", source.calls)
	}
	stats := proxy.Stats()
	if stats.Hits != 1 || stats.Misses != 1 || stats.HitRate != 0.5 {
		t.Fatalf("unexpected blob stats %#v", stats)
	}
}

func TestProxyRefreshesManifestAfterResolverReplacement(t *testing.T) {
	var callsA, callsB atomic.Int32
	makeUpstream := func(calls *atomic.Int32, body string) *httptest.Server {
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
	upstreamA := makeUpstream(&callsA, `{"source":"A"}`)
	defer upstreamA.Close()
	upstreamB := makeUpstream(&callsB, `{"source":"B"}`)
	defer upstreamB.Close()
	clientA, err := NewClient(upstreamA.URL)
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := NewClient(upstreamB.URL)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver(Route{Name: "default", Client: clientA, Source: &testSource{}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewProxyWithResolver(fs, resolver, t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	fetch := func() string {
		response, err := http.Get(server.URL + "/v2/library/test/manifests/latest")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("manifest status %s", response.Status)
		}
		return string(body)
	}
	if got := fetch(); got != `{"source":"A"}` {
		t.Fatalf("initial manifest %q", got)
	}
	if err := resolver.Replace(Route{Name: "default", Client: clientB, Source: &testSource{}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := fetch(); got != `{"source":"B"}` {
		t.Fatalf("manifest after route replacement %q", got)
	}
	if got := callsA.Load(); got != 1 {
		t.Fatalf("old upstream manifest calls=%d", got)
	}
	if got := callsB.Load(); got != 1 {
		t.Fatalf("new upstream manifest calls=%d", got)
	}
}

func TestManifestCacheDoesNotServeExpiredEntries(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = io.WriteString(w, `{"schemaVersion":2}`)
	}))
	defer upstream.Close()
	client, err := NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifestDir := t.TempDir()
	proxy, err := NewProxy(fs, client, &testSource{}, manifestDir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	fetch := func() {
		response, err := http.Get(server.URL + "/v2/library/test/manifests/latest")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("manifest status %s", response.Status)
		}
	}
	fetch()
	if got := calls.Load(); got != 1 {
		t.Fatalf("initial manifest calls=%d", got)
	}
	entries, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("manifest entries=%d", len(entries))
	}
	expiredAt := time.Now().Add(-2 * time.Hour)
	for _, suffix := range []string{".body", ".meta"} {
		if err := os.Chtimes(filepath.Join(manifestDir, entries[0].Key+suffix), expiredAt, expiredAt); err != nil {
			t.Fatal(err)
		}
	}
	fetch()
	if got := calls.Load(); got != 2 {
		t.Fatalf("expired manifest should be refetched, calls=%d", got)
	}
	entries, err = proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].UpdatedAt.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("manifest was not refreshed: %#v", entries)
	}
}

func TestManifestCleanupRemovesExpiredEntriesAndTemporaryFiles(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = io.WriteString(w, `{"schemaVersion":2}`)
	}))
	defer upstream.Close()
	client, err := NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifestDir := t.TempDir()
	proxy, err := NewProxy(fs, client, &testSource{}, manifestDir, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	for _, reference := range []string{"first", "second"} {
		response, err := http.Get(server.URL + "/v2/library/test/manifests/" + reference)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("manifest status %s", response.Status)
		}
	}
	entries, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("manifest entries=%d", len(entries))
	}
	stats, err := proxy.ManifestStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Count != 2 || stats.Bytes != entries[0].Size+entries[1].Size {
		t.Fatalf("unexpected manifest stats %#v", stats)
	}
	expiredKey := entries[0].Key
	freshKey := entries[1].Key
	expiredAt := time.Now().Add(-2 * time.Hour)
	for _, suffix := range []string{".body", ".meta"} {
		if err := os.Chtimes(filepath.Join(manifestDir, expiredKey+suffix), expiredAt, expiredAt); err != nil {
			t.Fatal(err)
		}
	}
	leftovers := map[string][]byte{
		expiredKey + ".body.tmp":          []byte("partial body"),
		freshKey + ".meta.tmp":            []byte("pending meta"),
		strings.Repeat("f", 64) + ".meta": []byte("orphan meta"),
	}
	for name, content := range leftovers {
		if err := os.WriteFile(filepath.Join(manifestDir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := proxy.CleanupExpiredManifests(time.Now()); err != nil {
		t.Fatal(err)
	}
	stats, err = proxy.ManifestStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Count != 1 || stats.Bytes != entries[1].Size {
		t.Fatalf("unexpected manifest stats after cleanup %#v", stats)
	}
	remaining, err := proxy.ManifestEntries()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].Key != freshKey {
		t.Fatalf("unexpected manifest entries after cleanup %#v", remaining)
	}
	dirEntries, err := os.ReadDir(manifestDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirEntries) != 2 {
		t.Fatalf("manifest directory still has leftovers: %v", dirEntries)
	}
	for _, entry := range dirEntries {
		if entry.Name() != freshKey+".body" && entry.Name() != freshKey+".meta" {
			t.Fatalf("unexpected manifest file %q", entry.Name())
		}
	}
}

func TestProxyRejectsUnsafeRepositoryAndDigest(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	defer upstream.Close()
	client, err := NewClient(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewProxy(fs, client, &testSource{}, t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	response, err := http.Get(server.URL + "/v2/../manifests/latest")
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode == http.StatusOK {
		t.Fatal("unsafe repository was accepted")
	}
	_ = response.Body.Close()
	response, err = http.Get(server.URL + "/v2/library/test/blobs/sha256:" + strings.Repeat("z", 64))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected status %s", response.Status)
	}
	_ = response.Body.Close()
}
