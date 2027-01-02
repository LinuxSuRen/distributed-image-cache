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

func TestResolverUsesRegistryHeaderAndHostAlias(t *testing.T) {
	defaultClient, err := NewClient("https://default.example")
	if err != nil {
		t.Fatal(err)
	}
	routeClient, err := NewClient("https://route.example")
	if err != nil {
		t.Fatal(err)
	}
	defaultSource := &testSource{}
	routeSource := &testSource{}
	resolver, err := NewResolver(Route{Name: "default", Client: defaultClient, Source: defaultSource}, map[string]Route{
		"GHCR-CACHE.EXAMPLE": {Client: routeClient, Source: routeSource},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil)
	request.Host = "ghcr-cache.example"
	if got := resolver.Resolve(request).Client.baseURL; got != "https://route.example" {
		t.Fatalf("host alias selected %q", got)
	}
	request = httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil)
	request.Host = "cache.example"
	request.Header.Set("X-Registry-Host", "ghcr-cache.example")
	if got := resolver.Resolve(request).Client.baseURL; got != "https://route.example" {
		t.Fatalf("registry header selected %q", got)
	}
	request.Header.Set("X-Registry-Host", "unknown.example")
	if got := resolver.Resolve(request).Client.baseURL; got != "https://default.example" {
		t.Fatalf("unknown route selected %q", got)
	}
}

func TestProxySeparatesManifestCacheByUpstreamRoute(t *testing.T) {
	makeUpstream := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/manifests/") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
			_, _ = io.WriteString(w, body)
		}))
	}
	defaultServer := makeUpstream(`{"source":"default"}`)
	defer defaultServer.Close()
	routeServer := makeUpstream(`{"source":"route"}`)
	defer routeServer.Close()
	otherServer := makeUpstream(`{"source":"other"}`)
	defer otherServer.Close()
	defaultClient, _ := NewClient(defaultServer.URL)
	routeClient, _ := NewClient(routeServer.URL)
	otherClient, _ := NewClient(otherServer.URL)
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewResolver(
		Route{Name: "default", Client: defaultClient, Source: &testSource{}},
		map[string]Route{
			"ghcr-cache.example": {Client: routeClient, Source: &testSource{}},
			"quay-cache.example": {Client: otherClient, Source: &testSource{}},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewProxyWithResolver(fs, resolver, t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	request := func(host string) string {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/v2/library/test/manifests/latest", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		response, err := server.Client().Do(req)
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
	if got := request("cache.example"); got != `{"source":"default"}` {
		t.Fatalf("default body %q", got)
	}
	if got := request("ghcr-cache.example"); got != `{"source":"route"}` {
		t.Fatalf("route body %q", got)
	}
	if got := request("quay-cache.example"); got != `{"source":"other"}` {
		t.Fatalf("other route body %q", got)
	}
}

func TestProxyUsesRouteSpecificBlobSource(t *testing.T) {
	defaultClient, err := NewClient("https://default.example")
	if err != nil {
		t.Fatal(err)
	}
	routeClient, err := NewClient("https://route.example")
	if err != nil {
		t.Fatal(err)
	}
	const routeDigest = "sha256:8a84e406c08ac9594f47222406598f7598e15c55f8044b04813e28c9dee70976"
	const defaultDigest = "sha256:37a8eec1ce19687d132fe29051dca629d164e2c4958ba141d5f4133a33f0688f"
	defaultSource := &testSource{body: "default"}
	routeSource := &testSource{body: "route"}
	resolver, err := NewResolver(
		Route{Client: defaultClient, Source: defaultSource},
		map[string]Route{"ghcr-cache.example": {Client: routeClient, Source: routeSource}},
	)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewProxyWithResolver(fs, resolver, t.TempDir(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	request := func(host, digest string) string {
		req, err := http.NewRequest(http.MethodGet, server.URL+"/v2/library/test/blobs/"+digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("blob status %s", response.Status)
		}
		return string(body)
	}
	if got := request("ghcr-cache.example", routeDigest); got != "route" {
		t.Fatalf("route blob body %q", got)
	}
	if got := request("cache.example", defaultDigest); got != "default" {
		t.Fatalf("default blob body %q", got)
	}
}

func TestNewResolverRejectsMalformedRouteDomain(t *testing.T) {
	client, err := NewClient("https://default.example")
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewResolver(Route{Client: client, Source: &testSource{}}, map[string]Route{"https://ghcr.example": {Client: client, Source: &testSource{}}})
	if err == nil || !strings.Contains(err.Error(), "must be a host name") {
		t.Fatalf("unexpected error %v", err)
	}
}
