package dockerdaemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigureMirrorPreservesSettingsAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.json")
	original := []byte(`{"debug":true,"registry-mirrors":["https://existing.example"],"features":{"containerd-snapshotter":true}}
`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := ConfigureMirror(path, "http://127.0.0.1:5000")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Path != path {
		t.Fatalf("unexpected result %#v", result)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if value["debug"] != true {
		t.Fatalf("debug setting was not preserved: %#v", value)
	}
	mirrors := value["registry-mirrors"].([]any)
	if mirrors[0] != "http://127.0.0.1:5000" || mirrors[1] != "https://existing.example" {
		t.Fatalf("unexpected mirrors %#v", mirrors)
	}
	if mode := mustMode(t, path); mode != 0o600 {
		t.Fatalf("mode=%o, want 600", mode)
	}
	second, err := ConfigureMirror(path, "http://127.0.0.1:5000")
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Fatal("second configure should be idempotent")
	}
}

func TestProbeReadsMirrorAndChecksHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Fatalf("unexpected probe path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"registry-mirrors":["`+server.URL+`"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Probe(path, "linux", server.Client())
	if err != nil || !result.Reachable || result.Warning != "" || result.Error != "" {
		t.Fatalf("unexpected probe %#v err=%v", result, err)
	}
}

func TestProbeWarnsForDesktopLoopbackMirror(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"registry-mirrors":["http://127.0.0.1:5000"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Probe(path, "darwin", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
	})})
	if err != nil || result.Warning == "" || result.Reachable != true {
		t.Fatalf("expected desktop warning %#v err=%v", result, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestConfigureMirrorCreatesMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "daemon.json")
	result, err := ConfigureMirror(path, "http://cache.local:5000")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed {
		t.Fatal("expected missing config to be created")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if value["registry-mirrors"].([]any)[0] != "http://cache.local:5000" {
		t.Fatalf("unexpected config %#v", value)
	}
}

func TestConfigureMirrorRejectsMalformedMirrorList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"registry-mirrors":"wrong"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfigureMirror(path, "http://127.0.0.1:5000"); err == nil {
		t.Fatal("expected malformed registry-mirrors to fail")
	}
}

func mustMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestRestartPlanUsesPlatformNativeManager(t *testing.T) {
	lookPath := func(name string) (string, error) {
		return "/usr/bin/" + name, nil
	}
	linux, err := restartPlan("linux", lookPath)
	if err != nil || linux.binary != "/usr/bin/systemctl" || len(linux.args) != 2 || linux.args[0] != "try-restart" {
		t.Fatalf("unexpected Linux restart plan %#v, err=%v", linux, err)
	}
	for _, goos := range []string{"darwin", "windows", "freebsd"} {
		plan, err := restartPlan(goos, lookPath)
		if err != nil || plan.binary != "/usr/bin/docker" || len(plan.args) != 2 || plan.args[0] != "desktop" || plan.args[1] != "restart" {
			t.Fatalf("unexpected %s restart plan %#v, err=%v", goos, plan, err)
		}
	}
}

func TestRestartPlanFallsBackToDockerDesktopOnLinux(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "systemctl" {
			return "", os.ErrNotExist
		}
		return "/usr/local/bin/docker", nil
	}
	plan, err := restartPlan("linux", lookPath)
	if err != nil || plan.binary != "/usr/local/bin/docker" || plan.args[0] != "desktop" {
		t.Fatalf("unexpected fallback plan %#v, err=%v", plan, err)
	}
}

func TestRestartPlanReportsUnsupportedEnvironmentWithoutDockerCLI(t *testing.T) {
	plan, err := restartPlan("freebsd", func(string) (string, error) { return "", os.ErrNotExist })
	if err == nil || plan.binary != "" {
		t.Fatalf("expected unsupported environment error, plan=%#v err=%v", plan, err)
	}
}
