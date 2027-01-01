package config

import (
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed default.yaml
var embeddedDefault []byte

const DefaultPath = "configs/dev.yaml"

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
	ClusterID         string            `yaml:"cluster_id"`
	RaftBind          string            `yaml:"raft_bind"`
	RaftAdvertise     string            `yaml:"raft_advertise"`
	ControlPeers      []string          `yaml:"control_peers"`
	RaftDataDir       string            `yaml:"raft_data_dir"`
	Bootstrap         bool              `yaml:"bootstrap"`
	BroadcastAddress  string            `yaml:"broadcast_address"`
	BroadcastInterval Duration          `yaml:"broadcast_interval"`
	Peers             []string          `yaml:"peers"`
	AdminToken        string            `yaml:"admin_token"`
	EnableAdminOps    bool              `yaml:"enable_admin_operations"`
	ClusterToken      string            `yaml:"cluster_token"`
	TLSCert           string            `yaml:"tls_cert"`
	TLSKey            string            `yaml:"tls_key"`
	RaftTLSCert       string            `yaml:"raft_tls_cert"`
	RaftTLSKey        string            `yaml:"raft_tls_key"`
	RaftTLSCA         string            `yaml:"raft_tls_ca"`
}

func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	return loadBytes(raw, path)
}

// LoadWithDefault preserves the repository config when it is available and
// falls back to the embedded development profile when image-cache is started
// from another working directory. An explicit non-default path still fails
// loudly when it is missing.
func LoadWithDefault(path string) (Config, error) {
	if path == "" {
		return LoadDefault()
	}
	cfg, err := Load(path)
	if err == nil {
		return cfg, nil
	}
	if !errors.Is(err, os.ErrNotExist) || (path != DefaultPath && path != "./"+DefaultPath) {
		return Config{}, err
	}
	return LoadDefault()
}

// LoadDefault loads the safe, single-node development profile embedded in the
// binary. It keeps the first run independent of the current working directory.
func LoadDefault() (Config, error) { return loadBytes(embeddedDefault, "embedded default config") }

func loadBytes(raw []byte, source string) (Config, error) {
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("decode config %s: %w", source, err)
	}
	if token := os.Getenv("IMAGE_CACHE_ADMIN_TOKEN"); token != "" {
		cfg.AdminToken = token
	}
	if token := os.Getenv("IMAGE_CACHE_CLUSTER_TOKEN"); token != "" {
		cfg.ClusterToken = token
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	switch {
	case c.Listen == "":
		return errors.New("listen is required")
	case c.PeerListen == "":
		return errors.New("peer_listen is required")
	case c.Upstream == "":
		return errors.New("upstream is required")
	case c.StoragePath == "":
		return errors.New("storage_path is required")
	case c.CacheTTL.Duration() <= 0:
		return errors.New("cache_ttl must be positive")
	case c.GCInterval.Duration() <= 0:
		return errors.New("gc_interval must be positive")
	case c.MaxCacheBytes <= 0:
		return errors.New("max_cache_bytes must be positive")
	case c.EnableAdminOps && c.AdminToken == "":
		return errors.New("admin_token is required when enable_admin_operations is true")
	case (c.TLSCert == "") != (c.TLSKey == ""):
		return errors.New("tls_cert and tls_key must be configured together")
	case (c.RaftTLSCert == "") != (c.RaftTLSKey == ""):
		return errors.New("raft_tls_cert and raft_tls_key must be configured together")
	case c.RaftTLSCert != "" && c.RaftTLSCA == "":
		return errors.New("raft_tls_ca is required when raft tls is enabled")
	}
	for domain, upstream := range c.Upstreams {
		domain = strings.TrimSpace(domain)
		if domain == "" || strings.Contains(domain, "/") || strings.ContainsAny(domain, "?#") || strings.Contains(domain, "://") {
			return fmt.Errorf("upstreams domain %q must be a host name", domain)
		}
		parsed, err := url.Parse(strings.TrimSpace(upstream))
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("upstreams[%q] must be an http or https URL", domain)
		}
	}
	return nil
}
