package config

import (
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed default.yaml
var embeddedDefault []byte

const DefaultPath = "configs/dev.yaml"

// DefaultPeerTimeout bounds peer health probes and the connection and response
// header phases of peer blob requests. The actual blob body can be streaming
// for much longer, so it is intentionally not limited by this value.
const DefaultPeerTimeout = 5 * time.Second

type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	parsed, err := time.ParseDuration(value.Value)
	if err != nil {
		return fmt.Errorf("parse duration %q: %w", value.Value, err)
	}
	*d = Duration(parsed)
	return nil
}
func (d Duration) Duration() time.Duration { return time.Duration(d) }

func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

type Config struct {
	Listen            string            `yaml:"listen"`
	PeerListen        string            `yaml:"peer_listen"`
	Upstream          string            `yaml:"upstream"`
	Upstreams         map[string]string `yaml:"upstreams"`
	StoragePath       string            `yaml:"storage_path"`
	CacheTTL          Duration          `yaml:"cache_ttl"`
	GCInterval        Duration          `yaml:"gc_interval"`
	MaxCacheBytes     int64             `yaml:"max_cache_bytes"`
	NodeID            string            `yaml:"node_id"`
	LogLevel          string            `yaml:"log_level,omitempty"`
	ClusterID         string            `yaml:"cluster_id"`
	RaftBind          string            `yaml:"raft_bind"`
	RaftAdvertise     string            `yaml:"raft_advertise"`
	ControlPeers      []string          `yaml:"control_peers"`
	RaftDataDir       string            `yaml:"raft_data_dir"`
	Bootstrap         bool              `yaml:"bootstrap"`
	BroadcastAddress  string            `yaml:"broadcast_address"`
	BroadcastInterval Duration          `yaml:"broadcast_interval"`
	Peers             []string          `yaml:"peers"`
	PeerTimeout       Duration          `yaml:"peer_timeout"`
	AdminToken        string            `yaml:"admin_token,omitempty"`
	EnableAdminOps    bool              `yaml:"enable_admin_operations"`
	ClusterToken      string            `yaml:"cluster_token,omitempty"`
	TLSCert           string            `yaml:"tls_cert"`
	TLSKey            string            `yaml:"tls_key"`
	RaftTLSCert       string            `yaml:"raft_tls_cert"`
	RaftTLSKey        string            `yaml:"raft_tls_key"`
	RaftTLSCA         string            `yaml:"raft_tls_ca"`
	ConfigPath        string            `yaml:"-"`

	// UpstreamCredentials maps the special key "default" or a configured
	// upstreams host alias to the credentials used for that upstream.
	UpstreamCredentials map[string]UpstreamCredential `yaml:"upstream_credentials,omitempty"`

	// The unexported fields record where the tokens came from. Runtime tokens
	// may be overridden by IMAGE_CACHE_ADMIN_TOKEN or
	// IMAGE_CACHE_CLUSTER_TOKEN, but Save must write back the values that were
	// in the file instead of persisting environment-only secrets. They are
	// unexported so neither YAML marshaling nor callers can leak them.
	adminTokenInFile    string
	adminTokenFromEnv   bool
	clusterTokenInFile  string
	clusterTokenFromEnv bool
}

func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	cfg, err := loadBytes(raw, path)
	if err != nil {
		return Config{}, err
	}
	cfg.ConfigPath = path
	return cfg, nil
}

// LoadWithDefault preserves the repository config when it is available and
// falls back to the embedded development profile when image-cache is started
// from another working directory. An explicit non-default path still fails
// loudly when it is missing.
func LoadWithDefault(path string) (Config, error) {
	if path == "" {
		cfg, err := LoadDefault()
		if err != nil {
			return Config{}, err
		}
		cfg.ConfigPath = DefaultPath
		return cfg, nil
	}
	cfg, err := Load(path)
	if err == nil {
		return cfg, nil
	}
	if !errors.Is(err, os.ErrNotExist) || (path != DefaultPath && path != "./"+DefaultPath) {
		return Config{}, err
	}
	cfg, err = LoadDefault()
	if err != nil {
		return Config{}, err
	}
	cfg.ConfigPath = path
	return cfg, nil
}

// LoadDefault loads the safe, single-node development profile embedded in the
// binary. It keeps the first run independent of the current working directory.
func LoadDefault() (Config, error) { return loadBytes(embeddedDefault, "embedded default config") }

// Save atomically persists the configuration used by the running process.
// ConfigPath is intentionally excluded from YAML so the file stays portable.
// Tokens injected only by environment variables are kept in memory and are
// never written to disk; tokens originally present in the file keep their
// file value. A persisted file that still contains tokens or an inline
// upstream password is restricted to mode 0600.
func Save(path string, cfg Config) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("config path is required")
	}
	persisted := cfg
	if persisted.adminTokenFromEnv {
		persisted.AdminToken = persisted.adminTokenInFile
	}
	if persisted.clusterTokenFromEnv {
		persisted.ClusterToken = persisted.clusterTokenInFile
	}
	raw, err := yaml.Marshal(persisted)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(path); statErr == nil {
		mode = info.Mode().Perm()
	}
	if persisted.AdminToken != "" || persisted.ClusterToken != "" || persisted.hasInlineUpstreamPassword() {
		mode = 0o600
	}
	temporary, err := os.CreateTemp(directory, ".image-cache-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set temporary config mode: %w", err)
	}
	if _, err := temporary.Write(raw); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write config: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary config: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

// Manager provides a small concurrency-safe holder for configuration that is
// updated by the management API while requests continue to use the old value.
type Manager struct {
	mu  sync.RWMutex
	cfg Config
}

func NewManager(cfg Config) *Manager { return &Manager{cfg: cfg} }

func (m *Manager) Current() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneConfig(m.cfg)
}

func (m *Manager) Replace(cfg Config) {
	m.mu.Lock()
	m.cfg = cloneConfig(cfg)
	m.mu.Unlock()
}

func cloneConfig(cfg Config) Config {
	// The token provenance fields are plain values, so the value receiver copy
	// keeps them together with the runtime configuration returned by Current.
	cfg.Upstreams = cloneStringMap(cfg.Upstreams)
	cfg.UpstreamCredentials = cloneUpstreamCredentials(cfg.UpstreamCredentials)
	cfg.ControlPeers = append([]string(nil), cfg.ControlPeers...)
	cfg.Peers = append([]string(nil), cfg.Peers...)
	return cfg
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

// CloneStringMap returns an independent copy suitable for a configuration
// update request.
func CloneStringMap(values map[string]string) map[string]string { return cloneStringMap(values) }

func loadBytes(raw []byte, source string) (Config, error) {
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode config %s: %w", source, err)
	}
	if token := os.Getenv("IMAGE_CACHE_ADMIN_TOKEN"); token != "" {
		cfg.adminTokenInFile = cfg.AdminToken
		cfg.AdminToken = token
		cfg.adminTokenFromEnv = true
	}
	if token := os.Getenv("IMAGE_CACHE_CLUSTER_TOKEN"); token != "" {
		cfg.clusterTokenInFile = cfg.ClusterToken
		cfg.ClusterToken = token
		cfg.clusterTokenFromEnv = true
	}
	if cfg.PeerTimeout.Duration() == 0 {
		cfg.PeerTimeout = Duration(DefaultPeerTimeout)
	}
	cfg.Upstream = strings.TrimSpace(cfg.Upstream)
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// EffectiveLogLevel returns the log level for runtime logging. The
// IMAGE_CACHE_LOG_LEVEL environment variable takes precedence over the
// configuration file. The file value is not overwritten, so saving routing
// configuration cannot persist an environment-only override.
func (c Config) EffectiveLogLevel() string {
	if level := strings.TrimSpace(os.Getenv("IMAGE_CACHE_LOG_LEVEL")); level != "" {
		return level
	}
	if level := strings.TrimSpace(c.LogLevel); level != "" {
		return level
	}
	return "info"
}

func validLogLevel(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}

// PeerTimeoutDuration returns the configured peer timeout. Configurations and
// tests that construct Config directly without peer_timeout keep the same
// default as configurations loaded from disk.
func (c Config) PeerTimeoutDuration() time.Duration {
	if c.PeerTimeout <= 0 {
		return DefaultPeerTimeout
	}
	return c.PeerTimeout.Duration()
}

func (c Config) Validate() error {
	upstream := strings.TrimSpace(c.Upstream)
	switch {
	case c.Listen == "":
		return errors.New("listen is required")
	case c.PeerListen == "":
		return errors.New("peer_listen is required")
	case upstream == "":
		return errors.New("upstream is required")
	case !validUpstreamURL(upstream):
		return fmt.Errorf("upstream %q must be an http or https URL", upstream)
	case c.StoragePath == "":
		return errors.New("storage_path is required")
	case c.CacheTTL.Duration() <= 0:
		return errors.New("cache_ttl must be positive")
	case c.GCInterval.Duration() <= 0:
		return errors.New("gc_interval must be positive")
	case c.MaxCacheBytes <= 0:
		return errors.New("max_cache_bytes must be positive")
	case c.PeerTimeout.Duration() < 0:
		return errors.New("peer_timeout must not be negative")
	case c.EnableAdminOps && c.AdminToken == "":
		return errors.New("admin_token is required when enable_admin_operations is true")
	case (c.TLSCert == "") != (c.TLSKey == ""):
		return errors.New("tls_cert and tls_key must be configured together")
	case (c.RaftTLSCert == "") != (c.RaftTLSKey == ""):
		return errors.New("raft_tls_cert and raft_tls_key must be configured together")
	case c.RaftTLSCert != "" && c.RaftTLSCA == "":
		return errors.New("raft_tls_ca is required when raft tls is enabled")
	}
	if c.LogLevel != "" && !validLogLevel(c.LogLevel) {
		return fmt.Errorf("log_level %q must be one of debug, info, warn, error", strings.TrimSpace(c.LogLevel))
	}
	for domain, endpoint := range c.Upstreams {
		domain = strings.TrimSpace(domain)
		if domain == "" || strings.Contains(domain, "/") || strings.ContainsAny(domain, "?#") || strings.Contains(domain, "://") {
			return fmt.Errorf("upstreams domain %q must be a host name", domain)
		}
		if !validUpstreamURL(endpoint) {
			return fmt.Errorf("upstreams[%q] must be an http or https URL", domain)
		}
	}
	if err := c.validateUpstreamCredentials(); err != nil {
		return err
	}
	return nil
}

// validUpstreamURL reports whether raw, ignoring surrounding whitespace, is an
// absolute http or https URL with a host. The default upstream and the domain
// upstreams share this check so both reject schemes that http.Client cannot use.
func validUpstreamURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}
