package config

import (
	"os"
	"strings"
	"testing"
)

func TestContainerProfileUsesVolumeAndAllInterfaces(t *testing.T) {
	cfg, err := Load("../../configs/container.yaml")
	if err != nil {
		t.Fatalf("load container profile: %v", err)
	}
	if cfg.Listen != "0.0.0.0:5050" || cfg.PeerListen != "0.0.0.0:7947" {
		t.Fatalf("container listeners must be reachable through published ports: %#v", cfg)
	}
	if cfg.StoragePath != "/var/lib/image-cache" || cfg.RaftDataDir != "/var/lib/image-cache/raft" {
		t.Fatalf("container data must live on the declared volume: %#v", cfg)
	}
	if cfg.RaftBind != "127.0.0.1:7949" || cfg.RaftAdvertise != "127.0.0.1:7949" {
		t.Fatalf("single-node raft addresses changed: %#v", cfg)
	}
}

func TestDockerfileUsesContainerProfile(t *testing.T) {
	raw, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := string(raw)
	for _, line := range []string{
		"COPY configs/container.yaml /etc/image-cache/config.yaml",
		"RUN chmod 0644 /etc/image-cache/config.yaml && mkdir -p /var/lib/image-cache && chown -R imagecache:imagecache /var/lib/image-cache",
		"WORKDIR /var/lib/image-cache",
		"USER imagecache",
		"VOLUME [\"/var/lib/image-cache\"]",
		"EXPOSE 5050 7947 7948 7949",
	} {
		if !strings.Contains(dockerfile, line) {
			t.Fatalf("Dockerfile is missing %q", line)
		}
	}
	if strings.Contains(dockerfile, "configs/dev.yaml") {
		t.Fatal("Dockerfile still uses the development profile")
	}
}
