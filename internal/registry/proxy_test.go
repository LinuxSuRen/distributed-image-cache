package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
