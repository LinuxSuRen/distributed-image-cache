package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadDurationAndClusterFields(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "config-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("listen: 127.0.0.1:5000\npeer_listen: 0.0.0.0:7947\nupstream: https://registry.example\nstorage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 100\nnode_id: node-a\ncluster_id: edge-a\nraft_bind: 0.0.0.0:7949\nraft_advertise: 10.0.0.2:7949\nbootstrap: true\ncontrol_peers:\n  - http://10.0.0.2:5000\n")
	_ = file.Close()
	cfg, err := Load(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CacheTTL.Duration() != 5*time.Minute || !cfg.Bootstrap || len(cfg.ControlPeers) != 1 {
		t.Fatalf("unexpected config: %#v", cfg)
	}
}

func TestLoadDefaultUsesEmbeddedProfile(t *testing.T) {
	cfg, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:5000" || cfg.Upstream != "https://registry-1.docker.io" || !cfg.Bootstrap {
		t.Fatalf("unexpected embedded default: %#v", cfg)
	}
	if cfg.PeerTimeout.Duration() != DefaultPeerTimeout {
		t.Fatalf("peer timeout=%s, want %s", cfg.PeerTimeout.Duration(), DefaultPeerTimeout)
	}
}

func TestLoadAppliesPeerTimeoutDefaultAndOverride(t *testing.T) {
	base := "listen: 127.0.0.1:5000\npeer_listen: 0.0.0.0:7947\nupstream: https://registry.example\nstorage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 100\n"
	for _, testCase := range []struct {
		name string
		yaml string
		want time.Duration
	}{
		{name: "omitted uses default", yaml: base, want: DefaultPeerTimeout},
		{name: "configured value is kept", yaml: base + "peer_timeout: 750ms\n", want: 750 * time.Millisecond},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte(testCase.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.PeerTimeout.Duration() != testCase.want {
				t.Fatalf("peer timeout=%s, want %s", cfg.PeerTimeout.Duration(), testCase.want)
			}
		})
	}
}

func TestValidateRejectsNegativePeerTimeout(t *testing.T) {
	cfg := Config{Listen: "127.0.0.1:5000", PeerListen: "0.0.0.0:7947", Upstream: "https://registry.example", StoragePath: "./data", CacheTTL: Duration(time.Minute), GCInterval: Duration(time.Minute), MaxCacheBytes: 100}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("omitted peer_timeout should use the default: %v", err)
	}
	cfg.PeerTimeout = Duration(-time.Second)
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected a negative peer_timeout to be rejected")
	}
}

func TestLoadWithDefaultFallsBackWhenStartedOutsideRepository(t *testing.T) {
	workingDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(workingDir)
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadWithDefault(DefaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StoragePath != "./data" || cfg.RaftDataDir != "./data/raft" {
		t.Fatalf("unexpected fallback config: %#v", cfg)
	}
}

func TestLoadWithDefaultKeepsExplicitMissingPathAnError(t *testing.T) {
	if _, err := LoadWithDefault("missing-config.yaml"); err == nil {
		t.Fatal("expected an explicit missing configuration path to fail")
	}
}

func TestValidateUpstreamDomainMap(t *testing.T) {
	cfg := Config{Listen: "127.0.0.1:5000", PeerListen: "0.0.0.0:7947", Upstream: "https://registry.example", Upstreams: map[string]string{"ghcr-cache.example": "https://ghcr.io"}, StoragePath: "./data", CacheTTL: Duration(time.Minute), GCInterval: Duration(time.Minute), MaxCacheBytes: 100}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Upstreams["bad.example"] = "ftp://ghcr.io"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected unsupported upstream scheme to fail")
	}
}

func TestSavePreservesModeAndOmitsConfigPath(t *testing.T) {
	path := t.TempDir() + "/nested/config.yaml"
	cfg := Config{Listen: "127.0.0.1:5000", PeerListen: "0.0.0.0:7947", Upstream: "https://registry.example", StoragePath: "./data", CacheTTL: Duration(time.Minute), GCInterval: Duration(time.Minute), MaxCacheBytes: 100, ConfigPath: "/private/original.yaml"}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Upstream = "https://updated.example"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode=%#o, want 0600", info.Mode().Perm())
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Upstream != "https://updated.example" || loaded.ConfigPath != path {
		t.Fatalf("unexpected loaded config %#v", loaded)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ConfigPath") {
		t.Fatal("internal ConfigPath leaked into YAML")
	}
}
