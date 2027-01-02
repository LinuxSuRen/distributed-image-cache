package dockerdaemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigPath(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	cases := []struct {
		goos string
		want string
	}{
		{goos: "linux", want: LinuxDefaultConfigPath},
		{goos: "darwin", want: filepath.Join(home, ".docker", "daemon.json")},
		{goos: "windows", want: filepath.Join(home, ".docker", "daemon.json")},
		{goos: "freebsd", want: LinuxDefaultConfigPath},
		{goos: "", want: LinuxDefaultConfigPath},
	}
	for _, item := range cases {
		t.Run(item.goos, func(t *testing.T) {
			got, err := defaultConfigPath(item.goos, func() (string, error) { return home, nil })
			if err != nil {
				t.Fatal(err)
			}
			if got != item.want {
				t.Fatalf("defaultConfigPath(%q)=%q, want %q", item.goos, got, item.want)
			}
		})
	}
}

func TestDefaultConfigPathResolvesUserHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, goos := range []string{"darwin", "windows"} {
		got, err := DefaultConfigPath(goos)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(home, ".docker", "daemon.json")
		if got != want {
			t.Fatalf("DefaultConfigPath(%q)=%q, want %q", goos, got, want)
		}
	}
}

func TestDefaultConfigPathHomeErrors(t *testing.T) {
	if got, err := defaultConfigPath("linux", func() (string, error) { return "", errors.New("home unavailable") }); err != nil || got != LinuxDefaultConfigPath {
		t.Fatalf("Linux should not require a home directory: path=%q err=%v", got, err)
	}
	for _, goos := range []string{"darwin", "windows"} {
		if _, err := defaultConfigPath(goos, func() (string, error) { return "", errors.New("home unavailable") }); err == nil {
			t.Fatalf("%s should report home directory errors", goos)
		}
		if _, err := defaultConfigPath(goos, func() (string, error) { return "", nil }); err == nil {
			t.Fatalf("%s should reject an empty home directory", goos)
		}
	}
}

func TestProbeUsesDockerDesktopDefaultConfigPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	directory := filepath.Join(home, ".docker")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	path := filepath.Join(directory, "daemon.json")
	if err := os.WriteFile(path, []byte(`{"registry-mirrors":["`+server.URL+`"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Probe("", "darwin", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != path || !result.Reachable || !strings.Contains(result.Warning, "Docker Desktop") {
		t.Fatalf("unexpected probe %#v", result)
	}
}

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

func TestProbeSkipsDockerDesktopHostAliases(t *testing.T) {
	cases := []struct {
		name   string
		goos   string
		mirror string
		host   string
	}{
		{name: "darwin host", goos: "darwin", mirror: "http://host.docker.internal:5000", host: "host.docker.internal"},
		{name: "windows host", goos: "windows", mirror: "http://host.docker.internal:5000", host: "host.docker.internal"},
		{name: "darwin gateway", goos: "darwin", mirror: "http://gateway.docker.internal:5000", host: "gateway.docker.internal"},
		{name: "windows gateway", goos: "windows", mirror: "http://gateway.docker.internal:5000", host: "gateway.docker.internal"},
		{name: "case and trailing dot", goos: "darwin", mirror: "http://HOST.Docker.Internal.:5000", host: "host.docker.internal"},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.json")
			config := fmt.Sprintf(`{"registry-mirrors":[%q]}`, item.mirror)
			if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
				t.Fatal(err)
			}
			requested := false
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				requested = true
				return nil, errors.New("health request must not be sent")
			})}
			result, err := Probe(path, item.goos, client)
			if err != nil {
				t.Fatal(err)
			}
			if requested {
				t.Fatal("probe must not request Docker Desktop host aliases from the host")
			}
			if !result.Skipped || result.Reachable || result.Error != "" {
				t.Fatalf("expected skipped probe %#v", result)
			}
			if !strings.Contains(result.Warning, "Docker Desktop") {
				t.Fatalf("warning should explain the Docker Desktop VM network: %#v", result)
			}
			expected := "--add-host=" + item.host + ":host-gateway"
			if !strings.Contains(result.Verification, expected) || !strings.Contains(result.Verification, result.HealthURL) {
				t.Fatalf("verification should contain %q and %q: %#v", expected, result.HealthURL, result)
			}
		})
	}
}

func TestProbeRequestsDockerDesktopHostAliasOnLinux(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(path, []byte(`{"registry-mirrors":["http://host.docker.internal:5000"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		response    *http.Response
		requestErr  error
		reachable   bool
		errorString bool
	}{
		{name: "reachable", response: &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, reachable: true},
		{name: "request failure", requestErr: errors.New("dial tcp: lookup host.docker.internal: no such host"), errorString: true},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			requestedURL := ""
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				requestedURL = request.URL.String()
				return item.response, item.requestErr
			})}
			result, err := Probe(path, "linux", client)
			if err != nil {
				t.Fatal(err)
			}
			if requestedURL != "http://host.docker.internal:5000/healthz" {
				t.Fatalf("Linux should still request the mirror health endpoint, got %q", requestedURL)
			}
			if result.Skipped || result.Reachable != item.reachable || (result.Error != "") != item.errorString {
				t.Fatalf("unexpected Linux probe %#v", result)
			}
			if result.Warning != "" || result.Verification != "" {
				t.Fatalf("Linux probe should not emit Docker Desktop alias guidance: %#v", result)
			}
		})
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

func TestDefaultMirrorUsesPort5050(t *testing.T) {
	if DefaultMirror != "http://127.0.0.1:5050" {
		t.Fatalf("DefaultMirror=%q, want http://127.0.0.1:5050", DefaultMirror)
	}
}
