package deployments_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func shell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell deployment tests require a POSIX sh")
	}
	path, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh is not available")
	}
	return path
}

func TestDeploymentScriptsAreValidShell(t *testing.T) {
	sh := shell(t)
	for _, name := range []string{"install.sh", "systemd-paths.sh", "upgrade.sh", "build.sh", "build-pi2.sh"} {
		output, err := exec.Command(sh, "-n", name).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", name, err, output)
		}
	}
}

func TestConfigPathParsing(t *testing.T) {
	sh := shell(t)
	tests := []struct {
		name        string
		config      string
		storage     string
		raft        string
		wantFailure bool
	}{
		{
			name:    "quoted paths and comment",
			config:  "listen: 127.0.0.1:5000\nstorage_path: '/mnt/cache#1/data' # custom disk\nraft_data_dir: \"/mnt/cache drive/raft\"\n",
			storage: "/mnt/cache#1/data",
			raft:    "/mnt/cache drive/raft",
		},
		{
			name:    "unquoted path with trailing comment",
			config:  "storage_path: /srv/cache # keep\n",
			storage: "/srv/cache",
			raft:    "/srv/cache/raft",
		},
		{
			name:    "relative path resolves against systemd root",
			config:  "storage_path: \"./data\"\nraft_data_dir: \"./data/raft\"\n",
			storage: "/data",
			raft:    "/data/raft",
		},
		{
			name:        "missing storage path fails",
			config:      "listen: 127.0.0.1:5000\n",
			wantFailure: true,
		},
	}
	library, err := filepath.Abs("systemd-paths.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(config, []byte(test.config), 0o600); err != nil {
				t.Fatal(err)
			}
			script := `. "$1"
storage=$(config_storage_path "$2") || exit 1
raft=$(config_raft_path "$2" "$storage") || exit 1
printf '%s\n%s\n' "$storage" "$raft"`
			command := exec.Command(sh, "-c", script, "sh", library, config)
			output, err := command.CombinedOutput()
			if test.wantFailure {
				if err == nil {
					t.Fatalf("expected failure, output: %s", output)
				}
				if !strings.Contains(string(output), "storage_path is required") {
					t.Fatalf("unexpected failure output: %s", output)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			parts := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
			if len(parts) != 2 || parts[0] != test.storage || parts[1] != test.raft {
				t.Fatalf("storage/raft=%q, want %q and %q", parts, test.storage, test.raft)
			}
		})
	}
}

func TestRenderSystemdDropinIncludesEscapedRuntimePaths(t *testing.T) {
	sh := shell(t)
	script := `. "$1"
render_systemd_dropin "/mnt/cache drive/data%1" "/mnt/cache drive/raft" "/etc/image-cache" "/var/lib/image-cache"
`
	library, err := filepath.Abs("systemd-paths.sh")
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(sh, "-c", script, "sh", library).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	for _, expected := range []string{
		"[Service]",
		`ReadWritePaths="/mnt/cache drive/data%%1"`,
		`ReadWritePaths="/mnt/cache drive/raft"`,
		`ReadWritePaths="/etc/image-cache"`,
		`ReadWritePaths="/var/lib/image-cache"`,
	} {
		if !strings.Contains(string(output), expected) {
			t.Fatalf("drop-in missing %q:\n%s", expected, output)
		}
	}
}

func TestRenderSystemdDropinRejectsUnsafePaths(t *testing.T) {
	sh := shell(t)
	script := `. "$1"
render_systemd_dropin "/var/lib/image-cache" "/var/lib/image-cache/raft" "/etc/image-cache:bad" "/var/lib/image-cache"
`
	library, err := filepath.Abs("systemd-paths.sh")
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(sh, "-c", script, "sh", library).CombinedOutput()
	if err == nil {
		t.Fatalf("expected colon path to be rejected: %s", output)
	}
	if !strings.Contains(string(output), "must not contain ':'") {
		t.Fatalf("unexpected failure output: %s", output)
	}
}
