package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/registry"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

const testManifestContentType = "application/vnd.oci.image.manifest.v1+json"

func credentialRuntimeTestConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		Listen: "127.0.0.1:5000", PeerListen: "127.0.0.1:7947", Upstream: "https://registry.example",
		Upstreams: map[string]string{}, StoragePath: t.TempDir(), CacheTTL: config.Duration(time.Hour),
		GCInterval: config.Duration(time.Hour), MaxCacheBytes: 1 << 20,
	}
}

func basicAuthorization(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

// newBasicProtectedServer returns a Registry-like test server that requires
// the given Basic credentials. The first anonymous request receives a Basic
// challenge, so callers also exercise the client retry path.
func newBasicProtectedServer(t *testing.T, username, password, contentType, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	expected := basicAuthorization(username, password)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("Authorization"); got != expected {
			w.Header().Set("WWW-Authenticate", `Basic realm="test-registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

// newBearerProtectedServer returns a test Registry that requires a Bearer
// token and a token endpoint that requires Basic credentials.
func newBearerProtectedServer(t *testing.T, tokenURL, token, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token"`, tokenURL))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", testManifestContentType)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func fetchManifestThroughProxy(t *testing.T, proxy *registry.Proxy, host string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil)
	request.Host = host
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, request)
	return response
}

func TestRuntimeAppliesDefaultAndAliasUpstreamCredentials(t *testing.T) {
	const aliasPasswordEnv = "IMAGE_CACHE_TEST_ALIAS_PASSWORD"
	t.Setenv(aliasPasswordEnv, "alias-password")

	defaultServer, defaultCalls := newBasicProtectedServer(t, "default-user", "default-password", testManifestContentType, `{"source":"default"}`)
	tokenServer, tokenCalls := newBasicProtectedServer(t, "alias-user", "alias-password", "application/json", `{"token":"alias-token"}`)
	aliasServer, aliasCalls := newBearerProtectedServer(t, tokenServer.URL, "alias-token", `{"source":"alias"}`)

	cfg := credentialRuntimeTestConfig(t)
	cfg.Upstream = defaultServer.URL
	cfg.Upstreams = map[string]string{"private-cache.example": aliasServer.URL}
	cfg.UpstreamCredentials = map[string]config.UpstreamCredential{
		"default":               {Username: "default-user", Password: "default-password"},
		"private-cache.example": {Username: "alias-user", PasswordEnv: aliasPasswordEnv},
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxyWithResolver(blobs, runtime.resolver, filepath.Join(cfg.StoragePath, "manifests"), cfg.CacheTTL.Duration())
	if err != nil {
		t.Fatal(err)
	}
	handler := proxyHandlerWithRuntime(proxy, nil, blobs, runtime, proxy, runtime)

	for _, test := range []struct {
		host string
		want string
	}{
		{host: "cache.example", want: `{"source":"default"}`},
		{host: "private-cache.example", want: `{"source":"alias"}`},
	} {
		request := httptest.NewRequest(http.MethodGet, "/v2/library/test/manifests/latest", nil)
		request.Host = test.host
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Body.String() != test.want {
			t.Fatalf("host %s: status=%d body=%q", test.host, response.Code, response.Body.String())
		}
	}
	if defaultCalls.Load() != 2 {
		t.Fatalf("default registry calls=%d, want 2", defaultCalls.Load())
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token calls=%d, want 1", tokenCalls.Load())
	}
	if aliasCalls.Load() != 2 {
		t.Fatalf("alias registry calls=%d, want 2", aliasCalls.Load())
	}

	// Resolving credentials must not copy secrets into the persisted config.
	if got := runtime.Current().UpstreamCredentials["private-cache.example"]; got.Password != "" || got.PasswordEnv != aliasPasswordEnv {
		t.Fatalf("runtime env credential was resolved into config: %#v", got)
	}

	// The configuration API must not expose credentials.
	request := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/config status=%d body=%s", response.Code, response.Body.String())
	}
	for _, leaked := range []string{
		"upstream_credentials", "default-password", "alias-password", "default-user", "alias-user", aliasPasswordEnv,
	} {
		if strings.Contains(response.Body.String(), leaked) {
			t.Fatalf("GET /api/config leaked %q: %s", leaked, response.Body.String())
		}
	}
}

func TestNewRegistryRuntimeFailsWhenCredentialSecretMissing(t *testing.T) {
	t.Run("environment", func(t *testing.T) {
		const name = "IMAGE_CACHE_TEST_MISSING_PASSWORD"
		t.Setenv(name, "")
		cfg := credentialRuntimeTestConfig(t)
		cfg.UpstreamCredentials = map[string]config.UpstreamCredential{
			"default": {Username: "user", PasswordEnv: name},
		}
		if _, err := newRegistryRuntime(cfg); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("error=%v, want a missing environment variable error", err)
		}
	})
	t.Run("file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-password")
		cfg := credentialRuntimeTestConfig(t)
		cfg.UpstreamCredentials = map[string]config.UpstreamCredential{
			"default": {Username: "user", PasswordFile: missing},
		}
		if _, err := newRegistryRuntime(cfg); err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("error=%v, want a missing password file error", err)
		}
	})
}

func TestUpdateRoutingFailsBeforeSavingWhenCredentialSecretMissing(t *testing.T) {
	const name = "IMAGE_CACHE_TEST_UPDATE_PASSWORD"
	t.Setenv(name, "initial-password")
	cfg := credentialRuntimeTestConfig(t)
	cfg.Upstreams = map[string]string{"ghcr-cache.example": "https://ghcr.io"}
	cfg.ConfigPath = filepath.Join(t.TempDir(), "config.yaml")
	cfg.UpstreamCredentials = map[string]config.UpstreamCredential{
		"ghcr-cache.example": {Username: "user", PasswordEnv: name},
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(name, "")
	_, err = runtime.UpdateRouting("https://new.example", map[string]string{"ghcr-cache.example": "https://ghcr.io"})
	if err == nil {
		t.Fatal("expected the routing update to fail when the credential secret is missing")
	}
	var updateErr *routingConfigError
	if !errors.As(err, &updateErr) || updateErr.status != http.StatusBadRequest || updateErr.code != "invalid_config" {
		t.Fatalf("error=%v, want an invalid_config routing error", err)
	}
	if !strings.Contains(err.Error(), name) {
		t.Fatalf("error=%v, want the missing environment variable name", err)
	}
	if _, statErr := os.Stat(cfg.ConfigPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("failed credential resolution must not persist config, stat error=%v", statErr)
	}
	if runtime.Current().Upstream != "https://registry.example" {
		t.Fatalf("failed update changed runtime config: %#v", runtime.Current())
	}
}

func TestUpdateRoutingAppliesCredentialsToNewUpstreams(t *testing.T) {
	const aliasPasswordEnv = "IMAGE_CACHE_TEST_UPDATE_ALIAS_PASSWORD"
	t.Setenv(aliasPasswordEnv, "alias-password")

	newDefaultServer, _ := newBasicProtectedServer(t, "default-user", "default-password", testManifestContentType, `{"source":"new-default"}`)
	tokenServer, _ := newBasicProtectedServer(t, "alias-user", "alias-password", "application/json", `{"token":"alias-token"}`)
	newAliasServer, _ := newBearerProtectedServer(t, tokenServer.URL, "alias-token", `{"source":"new-alias"}`)

	cfg := credentialRuntimeTestConfig(t)
	cfg.Upstreams = map[string]string{"private-cache.example": "https://ghcr.io"}
	cfg.ConfigPath = filepath.Join(t.TempDir(), "config.yaml")
	cfg.UpstreamCredentials = map[string]config.UpstreamCredential{
		"default":               {Username: "default-user", Password: "default-password"},
		"private-cache.example": {Username: "alias-user", PasswordEnv: aliasPasswordEnv},
	}
	runtime, err := newRegistryRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := runtime.UpdateRouting(newDefaultServer.URL, map[string]string{"private-cache.example": newAliasServer.URL})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Upstream != newDefaultServer.URL {
		t.Fatalf("updated upstream=%q", updated.Upstream)
	}

	info, err := os.Stat(cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("saved config mode=%#o with an inline upstream password, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "password: default-password") {
		t.Fatalf("inline password was not preserved:\n%s", raw)
	}
	if strings.Contains(string(raw), "alias-password") {
		t.Fatalf("resolved env password leaked into config:\n%s", raw)
	}

	blobs, err := store.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := registry.NewProxyWithResolver(blobs, runtime.resolver, filepath.Join(cfg.StoragePath, "manifests"), cfg.CacheTTL.Duration())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		host string
		want string
	}{
		{host: "cache.example", want: `{"source":"new-default"}`},
		{host: "private-cache.example", want: `{"source":"new-alias"}`},
	} {
		response := fetchManifestThroughProxy(t, proxy, test.host)
		if response.Code != http.StatusOK || response.Body.String() != test.want {
			t.Fatalf("host %s: status=%d body=%q", test.host, response.Code, response.Body.String())
		}
	}
}
