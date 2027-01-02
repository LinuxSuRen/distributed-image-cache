package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func credentialTestConfig() Config {
	return Config{
		Listen: "127.0.0.1:5000", PeerListen: "0.0.0.0:7947", Upstream: "https://registry.example",
		Upstreams:   map[string]string{"ghcr-cache.example": "https://ghcr.io", "quay-cache.example": "https://quay.io"},
		StoragePath: "./data", CacheTTL: Duration(time.Minute), GCInterval: Duration(time.Minute), MaxCacheBytes: 100,
	}
}

func TestLoadUpstreamCredentials(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	content := `listen: 127.0.0.1:5000
peer_listen: 0.0.0.0:7947
upstream: https://registry.example
upstreams:
  ghcr-cache.example: https://ghcr.io
upstream_credentials:
  default:
    username: docker-user
    password_env: IMAGE_CACHE_TEST_DOCKER_PASSWORD
  GHCR-Cache.Example:
    username: ghcr-user
    password: inline-secret
storage_path: ./data
cache_ttl: 5m
gc_interval: 1h
max_cache_bytes: 100
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.UpstreamCredentials) != 2 {
		t.Fatalf("credentials=%#v", cfg.UpstreamCredentials)
	}
	docker := cfg.UpstreamCredentials["default"]
	if docker.Username != "docker-user" || docker.PasswordEnv != "IMAGE_CACHE_TEST_DOCKER_PASSWORD" || docker.Password != "" {
		t.Fatalf("unexpected default credential: %#v", docker)
	}
	ghcr := cfg.UpstreamCredentials["GHCR-Cache.Example"]
	if ghcr.Username != "ghcr-user" || ghcr.Password != "inline-secret" {
		t.Fatalf("unexpected ghcr credential: %#v", ghcr)
	}
}

func TestValidateRejectsInvalidUpstreamCredentials(t *testing.T) {
	tests := []struct {
		name        string
		credentials map[string]UpstreamCredential
		want        string
	}{
		{
			name:        "unknown key",
			credentials: map[string]UpstreamCredential{"missing.example": {Username: "user", Password: "secret"}},
			want:        `must be "default" or an upstreams host alias`,
		},
		{
			name:        "missing username",
			credentials: map[string]UpstreamCredential{"default": {Password: "secret"}},
			want:        "username is required",
		},
		{
			name:        "missing password source",
			credentials: map[string]UpstreamCredential{"default": {Username: "user"}},
			want:        "one of password, password_env, or password_file is required",
		},
		{
			name: "multiple password sources",
			credentials: map[string]UpstreamCredential{"default": {
				Username: "user", Password: "secret", PasswordEnv: "IMAGE_CACHE_TEST_PASSWORD",
			}},
			want: "only one of password, password_env, or password_file may be set",
		},
		{
			name: "duplicate normalized keys",
			credentials: map[string]UpstreamCredential{
				"default": {Username: "user", Password: "secret"},
				"DEFAULT": {Username: "user", Password: "secret"},
			},
			want: "duplicates upstream_credentials",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := credentialTestConfig()
			cfg.UpstreamCredentials = test.credentials
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error=%v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsInvalidUpstreamCredentialSource(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	content := `listen: 127.0.0.1:5000
peer_listen: 0.0.0.0:7947
upstream: https://registry.example
upstream_credentials:
  default:
    username: user
storage_path: ./data
cache_ttl: 5m
gc_interval: 1h
max_cache_bytes: 100
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("expected a password source error, got %v", err)
	}
}

func TestResolveUpstreamCredentials(t *testing.T) {
	t.Setenv("IMAGE_CACHE_TEST_RESOLVE_PASSWORD", "env-secret")
	filePath := t.TempDir() + "/password"
	if err := os.WriteFile(filePath, []byte("file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := credentialTestConfig()
	cfg.UpstreamCredentials = map[string]UpstreamCredential{
		"default":            {Username: " inline-user ", Password: "inline-secret"},
		"GHCR-Cache.Example": {Username: "env-user", PasswordEnv: " IMAGE_CACHE_TEST_RESOLVE_PASSWORD "},
		"quay-cache.example": {Username: "file-user", PasswordFile: filePath},
	}
	resolved, err := cfg.ResolveUpstreamCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved["default"]; got.Username != "inline-user" || got.Password != "inline-secret" {
		t.Fatalf("inline credential=%#v", got)
	}
	if got := resolved["ghcr-cache.example"]; got.Username != "env-user" || got.Password != "env-secret" {
		t.Fatalf("env credential=%#v", got)
	}
	if got := resolved["quay-cache.example"]; got.Username != "file-user" || got.Password != "file-secret" {
		t.Fatalf("file credential=%#v", got)
	}
	// Resolution must not mutate the configuration value, otherwise a later
	// Save could persist the resolved secret.
	if cfg.UpstreamCredentials["ghcr-cache.example"].Password != "" {
		t.Fatal("resolved env password was written back into the configuration")
	}
	if cfg.UpstreamCredentials["quay-cache.example"].Password != "" {
		t.Fatal("resolved file password was written back into the configuration")
	}
}

func TestResolveUpstreamCredentialsMissingSecret(t *testing.T) {
	t.Run("missing environment variable", func(t *testing.T) {
		const name = "IMAGE_CACHE_TEST_MISSING_PASSWORD"
		t.Setenv(name, "")
		cfg := credentialTestConfig()
		cfg.UpstreamCredentials = map[string]UpstreamCredential{"default": {Username: "user", PasswordEnv: name}}
		_, err := cfg.ResolveUpstreamCredentials()
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("error=%v, want the environment variable name", err)
		}
	})
	t.Run("missing password file", func(t *testing.T) {
		missing := t.TempDir() + "/missing-password"
		cfg := credentialTestConfig()
		cfg.UpstreamCredentials = map[string]UpstreamCredential{"default": {Username: "user", PasswordFile: missing}}
		_, err := cfg.ResolveUpstreamCredentials()
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("error=%v, want the password file path", err)
		}
	})
	t.Run("empty password file", func(t *testing.T) {
		path := t.TempDir() + "/empty-password"
		if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := credentialTestConfig()
		cfg.UpstreamCredentials = map[string]UpstreamCredential{"default": {Username: "user", PasswordFile: path}}
		_, err := cfg.ResolveUpstreamCredentials()
		if err == nil || !strings.Contains(err.Error(), "is empty") {
			t.Fatalf("error=%v, want an empty password file error", err)
		}
	})
}

func TestCloneDeepCopiesUpstreamCredentials(t *testing.T) {
	cfg := credentialTestConfig()
	cfg.UpstreamCredentials = map[string]UpstreamCredential{
		"default": {Username: "user", Password: "inline-secret"},
	}
	manager := NewManager(cfg)
	current := manager.Current()
	current.UpstreamCredentials["default"] = UpstreamCredential{Username: "changed", Password: "changed-secret"}
	current.UpstreamCredentials["ghcr-cache.example"] = UpstreamCredential{Username: "added", PasswordEnv: "ADDED"}
	if got := cfg.UpstreamCredentials["default"]; got.Username != "user" || got.Password != "inline-secret" {
		t.Fatalf("source config was mutated: %#v", got)
	}
	if got := manager.Current(); len(got.UpstreamCredentials) != 1 || got.UpstreamCredentials["default"].Password != "inline-secret" {
		t.Fatalf("manager config was mutated: %#v", got.UpstreamCredentials)
	}

	replacement := credentialTestConfig()
	replacement.UpstreamCredentials = map[string]UpstreamCredential{"default": {Username: "new", Password: "new-secret"}}
	manager.Replace(replacement)
	replacement.UpstreamCredentials["default"] = UpstreamCredential{Username: "mutated"}
	if got := manager.Current().UpstreamCredentials["default"]; got.Username != "new" || got.Password != "new-secret" {
		t.Fatalf("Replace did not clone credentials: %#v", got)
	}
}

func TestSaveInlineUpstreamPasswordRestrictsMode(t *testing.T) {
	for name, key := range map[string]string{"default": "default", "alias": "ghcr-cache.example"} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir() + "/config.yaml"
			if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := credentialTestConfig()
			cfg.UpstreamCredentials = map[string]UpstreamCredential{
				key: {Username: "user", Password: "inline-secret"},
			}
			if err := Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("config mode=%#o with an inline password, want 0600", info.Mode().Perm())
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), "password: inline-secret") {
				t.Fatalf("inline password was not preserved:\n%s", raw)
			}
			loaded, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := loaded.UpstreamCredentials[key]; got.Username != "user" || got.Password != "inline-secret" {
				t.Fatalf("reloaded credential=%#v", got)
			}
			if strings.Contains(string(raw), "ConfigPath") {
				t.Fatal("internal ConfigPath leaked into YAML")
			}
		})
	}
}

func TestSaveDoesNotPersistResolvedUpstreamPasswords(t *testing.T) {
	t.Setenv("IMAGE_CACHE_TEST_SAVE_ENV_PASSWORD", "resolved-env-secret")
	passwordFile := t.TempDir() + "/password"
	if err := os.WriteFile(passwordFile, []byte("resolved-file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := credentialTestConfig()
	cfg.UpstreamCredentials = map[string]UpstreamCredential{
		"default":            {Username: "env-user", PasswordEnv: "IMAGE_CACHE_TEST_SAVE_ENV_PASSWORD"},
		"ghcr-cache.example": {Username: "file-user", PasswordFile: passwordFile},
	}
	if _, err := cfg.ResolveUpstreamCredentials(); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/config.yaml"
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"resolved-env-secret", "resolved-file-secret"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("resolved secret %q was persisted:\n%s", secret, raw)
		}
	}
	for _, marker := range []string{"password_env: IMAGE_CACHE_TEST_SAVE_ENV_PASSWORD", "password_file: " + passwordFile} {
		if !strings.Contains(string(raw), marker) {
			t.Fatalf("password source %q was not preserved:\n%s", marker, raw)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("config mode=%#o without inline secrets, want 0644", info.Mode().Perm())
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.UpstreamCredentials["default"]; got.Password != "" || got.PasswordEnv != "IMAGE_CACHE_TEST_SAVE_ENV_PASSWORD" {
		t.Fatalf("reloaded env credential=%#v", got)
	}
	if got := loaded.UpstreamCredentials["ghcr-cache.example"]; got.Password != "" || got.PasswordFile != passwordFile {
		t.Fatalf("reloaded file credential=%#v", got)
	}
}
