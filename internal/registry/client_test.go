package registry

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const testManifestAccept = "application/vnd.oci.image.manifest.v1+json"

func expectedBasicAuth(username, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
}

func TestFetchUsesBasicAuthForBearerTokenEndpoint(t *testing.T) {
	const (
		username = "docker-user"
		password = "docker-password"
		token    = "issued-token"
	)
	expectedAuth := expectedBasicAuth(username, password)
	var tokenCalls atomic.Int32
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		if r.URL.Path != "/token" {
			t.Errorf("token path=%q, want /token", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != expectedAuth {
			t.Errorf("token endpoint Authorization=%q, want %q", got, expectedAuth)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := r.URL.Query().Get("service"); got != "registry.example" {
			t.Errorf("token service=%q", got)
		}
		if got := r.URL.Query().Get("scope"); got != "repository:library/test:pull" {
			t.Errorf("token scope=%q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"`+token+`"}`)
	}))
	defer tokenServer.Close()

	var registryCalls atomic.Int32
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryCalls.Add(1)
		if r.URL.Path != "/v2/library/test/manifests/latest" {
			t.Errorf("registry path=%q", r.URL.Path)
		}
		if got := r.Header.Get("Accept"); got != testManifestAccept {
			t.Errorf("registry Accept=%q, want %q", got, testManifestAccept)
		}
		switch got := r.Header.Get("Authorization"); got {
		case "":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="registry.example",scope="repository:library/test:pull"`, tokenServer.URL))
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer " + token:
			w.Header().Set("Content-Type", testManifestAccept)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"schemaVersion":2}`)
		default:
			t.Errorf("unexpected registry Authorization=%q", got)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer registryServer.Close()

	client, err := NewClient(registryServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCredentials(username, password)
	response, err := client.FetchManifest(context.Background(), "library/test", "latest", testManifestAccept)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != `{"schemaVersion":2}` {
		t.Fatalf("status=%d body=%q", response.StatusCode, body)
	}
	if got := response.Header.Get("Content-Type"); got != testManifestAccept {
		t.Fatalf("response Content-Type=%q", got)
	}
	if registryCalls.Load() != 2 {
		t.Fatalf("registry calls=%d, want 2 (challenge + authenticated retry)", registryCalls.Load())
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token calls=%d, want 1", tokenCalls.Load())
	}
}

func TestFetchRetriesWithBasicAuthOnBasicChallenge(t *testing.T) {
	expectedAuth := expectedBasicAuth("basic-user", "basic-password")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("initial request sent Authorization=%q", got)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
		case 2:
			if got := r.Header.Get("Authorization"); got != expectedAuth {
				t.Errorf("retry Authorization=%q, want %q", got, expectedAuth)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected extra request")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	client, err := NewClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCredentials("basic-user", "basic-password")
	response, err := client.Fetch(context.Background(), "/v2/library/test/manifests/latest", testManifestAccept)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", response.StatusCode)
	}
	if calls.Load() != 2 {
		t.Fatalf("requests=%d, want 2", calls.Load())
	}
}

func TestFetchBasicChallengeWithoutCredentialsFails(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("anonymous request sent Authorization=%q", got)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	client, err := NewClient(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Fetch(context.Background(), "/v2/library/test/manifests/latest", "")
	if err == nil || !strings.Contains(err.Error(), "no credentials are configured") {
		t.Fatalf("error=%v, want a missing credentials error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests=%d, want 1 without a retry loop", calls.Load())
	}
}

func TestFetchBearerTokenEndpointWithoutCredentialsFails(t *testing.T) {
	var tokenCalls atomic.Int32
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("anonymous token request sent Authorization=%q", got)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer tokenServer.Close()

	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token"`, tokenServer.URL))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer registryServer.Close()

	client, err := NewClient(registryServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Fetch(context.Background(), "/v2/library/test/manifests/latest", "")
	if err == nil || !strings.Contains(err.Error(), "requires authentication but no credentials are configured") {
		t.Fatalf("error=%v, want a missing credentials error", err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("token requests=%d, want 1", tokenCalls.Load())
	}
}

func TestFetchAnonymousBearerFlowSendsNoBasicAuth(t *testing.T) {
	const token = "anonymous-token"
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("anonymous token request sent Authorization=%q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"`+token+`"}`)
	}))
	defer tokenServer.Close()

	var registryCalls atomic.Int32
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registryCalls.Add(1)
		if got := r.Header.Get("Authorization"); got == "Bearer "+token {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("anonymous registry request sent Authorization=%q", got)
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token"`, tokenServer.URL))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer registryServer.Close()

	client, err := NewClient(registryServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Fetch(context.Background(), "/v2/library/test/manifests/latest", testManifestAccept)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", response.StatusCode)
	}
	if registryCalls.Load() != 2 {
		t.Fatalf("registry requests=%d, want 2", registryCalls.Load())
	}
}

func TestFetchTokenEndpointRejectionDoesNotLeakPassword(t *testing.T) {
	const (
		username = "rejected-user"
		password = "super-secret-password"
	)
	expectedAuth := expectedBasicAuth(username, password)
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != expectedAuth {
			t.Errorf("token endpoint Authorization=%q, want %q", got, expectedAuth)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer tokenServer.Close()

	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token"`, tokenServer.URL))
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer registryServer.Close()

	client, err := NewClient(registryServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.SetCredentials(username, password)
	_, err = client.Fetch(context.Background(), "/v2/library/test/manifests/latest", "")
	if err == nil || !strings.Contains(err.Error(), "401 Unauthorized") {
		t.Fatalf("error=%v, want a token endpoint rejection", err)
	}
	for _, secret := range []string{password, expectedAuth, strings.TrimPrefix(expectedAuth, "Basic ")} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q leaked credentials", err)
		}
	}
}

func TestFetchRetriesOnlyOnceAfterAuthentication(t *testing.T) {
	t.Run("basic", func(t *testing.T) {
		expectedAuth := expectedBasicAuth("basic-user", "basic-password")
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			call := calls.Add(1)
			if call == 1 {
				if got := r.Header.Get("Authorization"); got != "" {
					t.Errorf("initial request sent Authorization=%q", got)
				}
			} else if got := r.Header.Get("Authorization"); got != expectedAuth {
				t.Errorf("retry Authorization=%q, want %q", got, expectedAuth)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer server.Close()

		client, err := NewClient(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		client.SetCredentials("basic-user", "basic-password")
		response, err := client.Fetch(context.Background(), "/v2/library/test/manifests/latest", "")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", response.StatusCode)
		}
		if calls.Load() != 2 {
			t.Fatalf("requests=%d, want 2", calls.Load())
		}
	})

	t.Run("bearer", func(t *testing.T) {
		var tokenCalls, registryCalls atomic.Int32
		tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"token":"issued-token"}`)
		}))
		defer tokenServer.Close()
		registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			registryCalls.Add(1)
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token"`, tokenServer.URL))
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer registryServer.Close()

		client, err := NewClient(registryServer.URL)
		if err != nil {
			t.Fatal(err)
		}
		client.SetCredentials("user", "password")
		response, err := client.Fetch(context.Background(), "/v2/library/test/manifests/latest", "")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status=%d, want 401", response.StatusCode)
		}
		if registryCalls.Load() != 2 {
			t.Fatalf("registry requests=%d, want 2", registryCalls.Load())
		}
		if tokenCalls.Load() != 1 {
			t.Fatalf("token requests=%d, want 1", tokenCalls.Load())
		}
	})
}

func TestNewClientValidatesHTTPUpstreams(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		want    string
		wantErr bool
	}{
		{name: "http", baseURL: "http://registry.example", want: "http://registry.example"},
		{name: "https trailing slash", baseURL: "https://registry.example/", want: "https://registry.example"},
		{name: "surrounding spaces", baseURL: "  https://registry.example  ", want: "https://registry.example"},
		{name: "ftp scheme", baseURL: "ftp://registry.example", wantErr: true},
		{name: "missing scheme", baseURL: "registry.example", wantErr: true},
		{name: "missing host", baseURL: "https://", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewClient(test.baseURL)
			if test.wantErr {
				if err == nil {
					t.Fatalf("expected upstream %q to be rejected", test.baseURL)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := client.BaseURL(); got != test.want {
				t.Fatalf("baseURL=%q, want %q", got, test.want)
			}
		})
	}
}
