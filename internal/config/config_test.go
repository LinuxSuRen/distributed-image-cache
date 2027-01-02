package config

import (
	"net"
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
	if cfg.Listen != "127.0.0.1:5050" || cfg.Upstream != "https://registry-1.docker.io" || !cfg.Bootstrap {
		t.Fatalf("unexpected embedded default: %#v", cfg)
	}
	if cfg.StoragePath != "./data" || cfg.RaftDataDir != "./data/raft" {
		t.Fatalf("embedded default data paths changed: %#v", cfg)
	}
	if cfg.PeerTimeout.Duration() != DefaultPeerTimeout {
		t.Fatalf("peer timeout=%s, want %s", cfg.PeerTimeout.Duration(), DefaultPeerTimeout)
	}
}

func TestRaspberryPiProfileUsesWildcardBindWithAdvertisedAddress(t *testing.T) {
	cfg, err := Load("../../configs/raspberry-pi-2b.yaml")
	if err != nil {
		t.Fatalf("load raspberry pi profile: %v", err)
	}
	bindHost, _, err := net.SplitHostPort(cfg.RaftBind)
	bindIP := net.ParseIP(bindHost)
	if err != nil || bindIP == nil || !bindIP.IsUnspecified() {
		t.Fatalf("raspberry pi raft_bind = %q, want a wildcard bind address", cfg.RaftBind)
	}
	advertiseHost, advertisePort, err := net.SplitHostPort(cfg.RaftAdvertise)
	advertiseIP := net.ParseIP(advertiseHost)
	if err != nil || advertiseHost == "" || advertisePort == "0" || advertiseIP == nil || advertiseIP.IsUnspecified() {
		t.Fatalf("raspberry pi raft_advertise = %q, want an advertised address", cfg.RaftAdvertise)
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
	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected unsupported upstream scheme to fail")
	}
	if !strings.Contains(err.Error(), `upstreams["bad.example"] must be an http or https URL`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateDefaultUpstreamURL(t *testing.T) {
	tests := []struct {
		name     string
		upstream string
		wantErr  bool
	}{
		{name: "http", upstream: "http://registry.example"},
		{name: "https", upstream: "https://registry.example"},
		{name: "surrounding spaces", upstream: "  https://registry.example  "},
		{name: "ftp scheme", upstream: "ftp://127.0.0.1:1", wantErr: true},
		{name: "missing scheme", upstream: "registry.example", wantErr: true},
		{name: "missing host", upstream: "https://", wantErr: true},
		{name: "blank", upstream: "   ", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Upstream = test.upstream
			err := cfg.Validate()
			if test.wantErr && err == nil {
				t.Fatalf("expected upstream %q to be rejected", test.upstream)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("expected upstream %q to be accepted: %v", test.upstream, err)
			}
		})
	}
}

func TestLoadValidatesDefaultUpstreamURL(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		want    string
		wantErr bool
	}{
		{name: "http", yaml: "upstream: http://registry.example\n", want: "http://registry.example"},
		{name: "https", yaml: "upstream: https://registry.example\n", want: "https://registry.example"},
		{name: "quoted surrounding spaces", yaml: "upstream: \"  https://registry.example  \"\n", want: "https://registry.example"},
		{name: "ftp scheme", yaml: "upstream: ftp://127.0.0.1:1\n", wantErr: true},
		{name: "missing host", yaml: "upstream: https://\n", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := "listen: 127.0.0.1:5000\npeer_listen: 0.0.0.0:7947\n" + test.yaml +
				"storage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 100\n"
			path := writeConfigFile(t, content, 0o600)
			cfg, err := Load(path)
			if test.wantErr {
				if err == nil {
					t.Fatal("expected unsupported upstream to fail to load")
				}
				if !strings.Contains(err.Error(), "must be an http or https URL") {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Upstream != test.want {
				t.Fatalf("upstream=%q, want %q", cfg.Upstream, test.want)
			}
		})
	}
}

func TestSaveDropsEnvOnlyTokensAndKeepsRuntimeTokens(t *testing.T) {
	t.Setenv("IMAGE_CACHE_ADMIN_TOKEN", "env-secret-admin")
	t.Setenv("IMAGE_CACHE_CLUSTER_TOKEN", "env-secret-cluster")
	path := writeConfigFile(t, baseConfigYAML(), 0o644)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminToken != "env-secret-admin" || cfg.ClusterToken != "env-secret-cluster" {
		t.Fatalf("environment tokens were not applied: %#v", cfg)
	}

	manager := NewManager(cfg)
	next := manager.Current()
	next.Upstream = "https://updated.example"
	if err := Save(path, next); err != nil {
		t.Fatal(err)
	}
	manager.Replace(next)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"env-secret-admin", "env-secret-cluster", "admin_token", "cluster_token"} {
		if strings.Contains(string(raw), marker) {
			t.Fatalf("environment token %q leaked into config:\n%s", marker, raw)
		}
	}
	if !strings.Contains(string(raw), "upstream: https://updated.example") {
		t.Fatalf("updated upstream was not persisted:\n%s", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("config mode=%#o without persisted tokens, want 0644", info.Mode().Perm())
	}
	runtime := manager.Current()
	if runtime.AdminToken != "env-secret-admin" || runtime.ClusterToken != "env-secret-cluster" {
		t.Fatalf("runtime lost environment tokens: %#v", runtime)
	}
}

func TestSavePreservesFileTokensWhenEnvironmentOverrides(t *testing.T) {
	t.Setenv("IMAGE_CACHE_ADMIN_TOKEN", "env-secret-admin")
	t.Setenv("IMAGE_CACHE_CLUSTER_TOKEN", "env-secret-cluster")
	path := writeConfigFile(t, baseConfigYAML()+"admin_token: file-admin\ncluster_token: file-cluster\n", 0o644)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminToken != "env-secret-admin" || cfg.ClusterToken != "env-secret-cluster" {
		t.Fatalf("environment tokens were not applied: %#v", cfg)
	}

	manager := NewManager(cfg)
	next := manager.Current()
	next.Upstream = "https://updated.example"
	if err := Save(path, next); err != nil {
		t.Fatal(err)
	}
	manager.Replace(next)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "admin_token: file-admin") || !strings.Contains(string(raw), "cluster_token: file-cluster") {
		t.Fatalf("file tokens were not preserved:\n%s", raw)
	}
	if strings.Contains(string(raw), "env-secret") {
		t.Fatalf("environment tokens leaked into config:\n%s", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode=%#o with persisted tokens, want 0600", info.Mode().Perm())
	}
	runtime := manager.Current()
	if runtime.AdminToken != "env-secret-admin" || runtime.ClusterToken != "env-secret-cluster" {
		t.Fatalf("runtime lost environment tokens: %#v", runtime)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.AdminToken != "env-secret-admin" || reloaded.ClusterToken != "env-secret-cluster" {
		t.Fatalf("reloaded config did not reapply environment tokens: %#v", reloaded)
	}
}

func TestSaveRestrictsModeWhenTokensArePersisted(t *testing.T) {
	for name, configure := range map[string]func(*Config){
		"admin token":   func(cfg *Config) { cfg.AdminToken = "secret-admin" },
		"cluster token": func(cfg *Config) { cfg.ClusterToken = "secret-cluster" },
	} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := testConfig()
			configure(&cfg)
			if err := Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("config mode=%#o with persisted token, want 0600", info.Mode().Perm())
			}
		})
	}
}

func TestSaveWithoutTokensKeepsDefaultMode(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	if err := Save(path, testConfig()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("new config mode=%#o without tokens, want 0644", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "admin_token") || strings.Contains(string(raw), "cluster_token") {
		t.Fatalf("empty token fields should be omitted:\n%s", raw)
	}
}

func TestValidateLogLevel(t *testing.T) {
	for _, level := range []string{"", "debug", "info", "warn", "error", " INFO "} {
		cfg := testConfig()
		cfg.LogLevel = level
		if err := cfg.Validate(); err != nil {
			t.Fatalf("log_level %q should be accepted: %v", level, err)
		}
	}
	cfg := testConfig()
	cfg.LogLevel = "verbose"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "log_level") {
		t.Fatalf("expected invalid log_level error, got %v", err)
	}
}

func TestEffectiveLogLevelUsesEnvironmentOverride(t *testing.T) {
	t.Setenv("IMAGE_CACHE_LOG_LEVEL", "")
	cfg := testConfig()
	if got := cfg.EffectiveLogLevel(); got != "info" {
		t.Fatalf("default effective level=%q, want info", got)
	}
	cfg.LogLevel = "warn"
	if got := cfg.EffectiveLogLevel(); got != "warn" {
		t.Fatalf("file effective level=%q, want warn", got)
	}
	t.Setenv("IMAGE_CACHE_LOG_LEVEL", " debug ")
	if got := cfg.EffectiveLogLevel(); got != "debug" {
		t.Fatalf("env effective level=%q, want debug", got)
	}
}

func TestSaveDoesNotPersistEnvironmentLogLevel(t *testing.T) {
	t.Setenv("IMAGE_CACHE_LOG_LEVEL", "debug")
	cfg := testConfig()
	cfg.LogLevel = "warn"
	path := t.TempDir() + "/config.yaml"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.LogLevel != "warn" {
		t.Fatalf("persisted log_level=%q, want file value warn", loaded.LogLevel)
	}
}

func testConfig() Config {
	return Config{Listen: "127.0.0.1:5000", PeerListen: "0.0.0.0:7947", Upstream: "https://registry.example", StoragePath: "./data", CacheTTL: Duration(time.Minute), GCInterval: Duration(time.Minute), MaxCacheBytes: 100}
}

func baseConfigYAML() string {
	return "listen: 127.0.0.1:5000\npeer_listen: 0.0.0.0:7947\nupstream: https://registry.example\nstorage_path: ./data\ncache_ttl: 5m\ngc_interval: 1h\nmax_cache_bytes: 100\nenable_admin_operations: true\n"
}

func writeConfigFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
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

func TestRepositoryProfilesUsePort5050(t *testing.T) {
	for _, path := range []string{"../../configs/dev.yaml", "../../configs/container.yaml", "../../configs/raspberry-pi-2b.yaml"} {
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("load %s: %v", path, err)
		}
		if !strings.HasSuffix(cfg.Listen, ":5050") {
			t.Fatalf("%s listen=%q, want port 5050 to avoid macOS AirPlay", path, cfg.Listen)
		}
	}
}
