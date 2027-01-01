package dockerdaemon

import (
	"encoding/json"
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
