package config

import (
	"os"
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
