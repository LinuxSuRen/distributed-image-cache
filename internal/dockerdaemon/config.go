package dockerdaemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const LinuxDefaultConfigPath = "/etc/docker/daemon.json"
const DefaultMirror = "http://127.0.0.1:5000"

// DefaultConfigPath returns Docker's daemon config path for goos. Linux uses
// the system-wide location, while Docker Desktop on macOS and Windows stores
// its configuration under the user's home directory.
func DefaultConfigPath(goos string) (string, error) {
	return defaultConfigPath(goos, os.UserHomeDir)
}

func defaultConfigPath(goos string, userHomeDir func() (string, error)) (string, error) {
	if goos != "darwin" && goos != "windows" {
		return LinuxDefaultConfigPath, nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory for Docker daemon config: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("resolve user home directory for Docker daemon config: empty home directory")
	}
	return filepath.Join(home, ".docker", "daemon.json"), nil
}

type ConfigureResult struct {
	Path    string
	Mirror  string
	Changed bool
}

type ProbeResult struct {
	Path         string
	Mirror       string
	HealthURL    string
	Reachable    bool
	Skipped      bool
	Verification string
	Error        string
	Warning      string
}

// Probe reads the configured Docker Hub mirror and performs a read-only
// health request. Docker Desktop runs its daemon in a VM, so loopback mirrors
// are called out on macOS and Windows. Docker Desktop host aliases such as
// host.docker.internal cannot be resolved from the host, so the health request
// is skipped and an in-container verification command is returned instead.
func Probe(path, goos string, client *http.Client) (ProbeResult, error) {
	if path == "" {
		defaultPath, err := defaultConfigPath(goos, os.UserHomeDir)
		if err != nil {
			return ProbeResult{}, err
		}
		path = defaultPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ProbeResult{Path: path}, fmt.Errorf("read Docker daemon config %s: %w", path, err)
	}
	value := map[string]any{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&value); err != nil {
		return ProbeResult{Path: path}, fmt.Errorf("decode Docker daemon config %s: %w", path, err)
	}
	mirrors, err := readMirrors(value)
	if err != nil {
		return ProbeResult{Path: path}, fmt.Errorf("read registry-mirrors from %s: %w", path, err)
	}
	result := ProbeResult{Path: path}
	if len(mirrors) == 0 {
		result.Warning = "no registry-mirrors entry is configured"
		return result, nil
	}
	result.Mirror = mirrors[0]
	parsed, err := url.Parse(strings.TrimRight(result.Mirror, "/") + "/healthz")
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		result.Error = "mirror URL is invalid"
		return result, nil
	}
	result.HealthURL = parsed.String()
	if goos == "darwin" || goos == "windows" {
		host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
		if isDesktopHostAlias(host) {
			result.Skipped = true
			result.Warning = fmt.Sprintf("%s is only resolvable inside the Docker Desktop VM or container network; skipped the health request from the host, so the mirror cannot be verified here", host)
			result.Verification = fmt.Sprintf("docker run --rm --add-host=%s:host-gateway curlimages/curl -fsS %s", host, result.HealthURL)
			return result, nil
		}
		if isLoopbackHost(host) {
			result.Warning = "Docker Desktop daemon runs in a VM; 127.0.0.1 or localhost points to the VM, not the host cache service"
		}
	}
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	response, err := client.Get(result.HealthURL)
	if err != nil {
		result.Error = "health request failed: " + err.Error()
		return result, nil
	}
	defer response.Body.Close()
	result.Reachable = response.StatusCode == http.StatusOK
	if !result.Reachable {
		result.Error = fmt.Sprintf("health request returned %s", response.Status)
	}
	return result, nil
}

func isLoopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func isDesktopHostAlias(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host == "host.docker.internal" || host == "gateway.docker.internal"
}

// ConfigureMirror adds mirror to Docker's registry-mirrors list while
// preserving all other daemon settings. The update is atomic and idempotent.
func ConfigureMirror(path, mirror string) (ConfigureResult, error) {
	if path == "" {
		defaultPath, err := DefaultConfigPath(runtime.GOOS)
		if err != nil {
			return ConfigureResult{}, err
		}
		path = defaultPath
	}
	if mirror == "" {
		mirror = DefaultMirror
	}
	value := map[string]any{}
	mode := os.FileMode(0o644)
	data, err := os.ReadFile(path)
	if err == nil {
		if info, statErr := os.Stat(path); statErr == nil {
			mode = info.Mode().Perm()
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return ConfigureResult{}, errors.New("docker daemon config is empty")
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return ConfigureResult{}, fmt.Errorf("decode Docker daemon config %s: %w", path, err)
		}
		if err := ensureEOF(decoder); err != nil {
			return ConfigureResult{}, fmt.Errorf("decode Docker daemon config %s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ConfigureResult{}, fmt.Errorf("read Docker daemon config %s: %w", path, err)
	}

	mirrors, err := readMirrors(value)
	if err != nil {
		return ConfigureResult{}, fmt.Errorf("read registry-mirrors from %s: %w", path, err)
	}
	for _, item := range mirrors {
		if item == mirror {
			return ConfigureResult{Path: path, Mirror: mirror}, nil
		}
	}
	value["registry-mirrors"] = append([]string{mirror}, mirrors...)
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return ConfigureResult{}, fmt.Errorf("encode Docker daemon config: %w", err)
	}
	encoded = append(encoded, '\n')
	if err := atomicWrite(path, encoded, mode); err != nil {
		return ConfigureResult{}, err
	}
	return ConfigureResult{Path: path, Mirror: mirror, Changed: true}, nil
}

func readMirrors(value map[string]any) ([]string, error) {
	raw, ok := value["registry-mirrors"]
	if !ok {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("registry-mirrors must be an array")
	}
	mirrors := make([]string, 0, len(items))
	for index, item := range items {
		mirror, ok := item.(string)
		if !ok || mirror == "" {
			return nil, fmt.Errorf("registry-mirrors[%d] must be a non-empty string", index)
		}
		mirrors = append(mirrors, mirror)
	}
	return mirrors, nil
}

func ensureEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create Docker daemon config directory %s: %w", directory, err)
	}
	temporary, err := os.CreateTemp(directory, ".daemon.json-*")
	if err != nil {
		return fmt.Errorf("create temporary Docker daemon config: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("set Docker daemon config permissions: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write Docker daemon config: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync Docker daemon config: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close Docker daemon config: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("replace Docker daemon config %s: %w", path, err)
	}
	return nil
}

// Restart uses the platform's native Docker manager. Linux prefers systemd,
// while macOS and Windows use Docker Desktop's CLI plugin.
func Restart() error {
	plan, err := restartPlan(runtime.GOOS, exec.LookPath)
	if err != nil {
		return err
	}
	command := exec.Command(plan.binary, plan.args...)
	if output, err := command.CombinedOutput(); err != nil {
		message := string(bytes.TrimSpace(output))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("restart Docker daemon: %s", message)
	}
	return nil
}

type restartCommand struct {
	binary string
	args   []string
}

func restartPlan(goos string, lookPath func(string) (string, error)) (restartCommand, error) {
	if goos == "darwin" || goos == "windows" {
		return desktopRestartPlan(lookPath)
	}
	if goos == "linux" {
		if systemctl, err := lookPath("systemctl"); err == nil {
			return restartCommand{binary: systemctl, args: []string{"try-restart", "docker.service"}}, nil
		}
		return desktopRestartPlan(lookPath)
	}
	return desktopRestartPlan(lookPath)
}

func desktopRestartPlan(lookPath func(string) (string, error)) (restartCommand, error) {
	docker, err := lookPath("docker")
	if err != nil {
		return restartCommand{}, errors.New("Docker Desktop CLI was not found; restart Docker manually for this operating system")
	}
	return restartCommand{binary: docker, args: []string{"desktop", "restart"}}, nil
}
