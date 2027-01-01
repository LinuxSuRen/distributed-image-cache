package dockerdaemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

const DefaultConfigPath = "/etc/docker/daemon.json"
const DefaultMirror = "http://127.0.0.1:5000"

type ConfigureResult struct {
	Path    string
	Mirror  string
	Changed bool
}

// ConfigureMirror adds mirror to Docker's registry-mirrors list while
// preserving all other daemon settings. The update is atomic and idempotent.
func ConfigureMirror(path, mirror string) (ConfigureResult, error) {
	if path == "" {
		path = DefaultConfigPath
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

// Restart asks systemd to reload Docker after a configuration change.
func Restart() error {
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return errors.New("systemctl was not found, restart Docker daemon manually")
	}
	command := exec.Command(systemctl, "try-restart", "docker.service")
	if output, err := command.CombinedOutput(); err != nil {
		message := string(bytes.TrimSpace(output))
		if message == "" {
			message = err.Error()
		}
		return fmt.Errorf("restart Docker daemon: %s", message)
	}
	return nil
}
