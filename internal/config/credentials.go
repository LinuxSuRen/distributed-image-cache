package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
)

// UpstreamCredential configures the HTTP Basic credentials used to access one
// upstream Registry. Username is required and exactly one password source may
// be configured. password_env and password_file are resolved when a Registry
// client is built; the resolved secret is never written back to the config.
// An inline password is part of the user's configuration and is preserved by
// Save, which restricts the containing file to mode 0600.
type UpstreamCredential struct {
	Username     string `yaml:"username,omitempty"`
	Password     string `yaml:"password,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
}

// ResolvedUpstreamCredential is the runtime credential for one upstream. The
// yaml tags keep a resolved secret from ever being serialized by accident.
type ResolvedUpstreamCredential struct {
	Username string `yaml:"-"`
	Password string `yaml:"-"`
}

// NormalizeUpstreamCredentialKey canonicalizes a credential map key. The
// special key "default" selects the default upstream; host aliases are matched
// case-insensitively, matching how Registry routes normalize request hosts.
func NormalizeUpstreamCredentialKey(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "default" {
		return value
	}
	if host, port, err := net.SplitHostPort(value); err == nil {
		return net.JoinHostPort(strings.TrimSuffix(host, "."), port)
	}
	return strings.TrimSuffix(value, ".")
}

func (c Config) validateUpstreamCredentials() error {
	if len(c.UpstreamCredentials) == 0 {
		return nil
	}
	aliases := make(map[string]struct{}, len(c.Upstreams))
	for alias := range c.Upstreams {
		aliases[NormalizeUpstreamCredentialKey(alias)] = struct{}{}
	}
	keys := make(map[string]string, len(c.UpstreamCredentials))
	for key, credential := range c.UpstreamCredentials {
		normalized := NormalizeUpstreamCredentialKey(key)
		if normalized == "" {
			return errors.New("upstream_credentials key is required")
		}
		if normalized != "default" {
			if _, ok := aliases[normalized]; !ok {
				return fmt.Errorf("upstream_credentials[%q] must be \"default\" or an upstreams host alias", key)
			}
		}
		if previous, ok := keys[normalized]; ok {
			return fmt.Errorf("upstream_credentials[%q] duplicates upstream_credentials[%q]", key, previous)
		}
		keys[normalized] = key
		if err := credential.validate(); err != nil {
			return fmt.Errorf("upstream_credentials[%q]: %w", key, err)
		}
	}
	return nil
}

func (c UpstreamCredential) validate() error {
	if strings.TrimSpace(c.Username) == "" {
		return errors.New("username is required")
	}
	sources := 0
	if c.Password != "" {
		sources++
	}
	if strings.TrimSpace(c.PasswordEnv) != "" {
		sources++
	}
	if strings.TrimSpace(c.PasswordFile) != "" {
		sources++
	}
	switch sources {
	case 0:
		return errors.New("one of password, password_env, or password_file is required")
	case 1:
		return nil
	default:
		return errors.New("only one of password, password_env, or password_file may be set")
	}
}

// ResolveUpstreamCredentials validates the credential configuration and
// resolves env/file password sources. The returned map is keyed by canonical
// credential key; the Config value is read-only, so a resolved secret can never
// be persisted by Save.
func (c Config) ResolveUpstreamCredentials() (map[string]ResolvedUpstreamCredential, error) {
	if err := c.validateUpstreamCredentials(); err != nil {
		return nil, err
	}
	resolved := make(map[string]ResolvedUpstreamCredential, len(c.UpstreamCredentials))
	for key, credential := range c.UpstreamCredentials {
		password, err := credential.resolvePassword()
		if err != nil {
			return nil, fmt.Errorf("upstream_credentials[%q]: %w", key, err)
		}
		resolved[NormalizeUpstreamCredentialKey(key)] = ResolvedUpstreamCredential{
			Username: strings.TrimSpace(credential.Username),
			Password: password,
		}
	}
	return resolved, nil
}

func (c UpstreamCredential) resolvePassword() (string, error) {
	if c.Password != "" {
		return c.Password, nil
	}
	if name := strings.TrimSpace(c.PasswordEnv); name != "" {
		value, ok := os.LookupEnv(name)
		if !ok || value == "" {
			return "", fmt.Errorf("environment variable %s is not set or is empty", name)
		}
		return value, nil
	}
	if path := strings.TrimSpace(c.PasswordFile); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read password file %s: %w", path, err)
		}
		value := strings.TrimRight(string(data), "\r\n")
		if value == "" {
			return "", fmt.Errorf("password file %s is empty", path)
		}
		return value, nil
	}
	return "", errors.New("one of password, password_env, or password_file is required")
}

func cloneUpstreamCredentials(values map[string]UpstreamCredential) map[string]UpstreamCredential {
	if values == nil {
		return nil
	}
	result := make(map[string]UpstreamCredential, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func (c Config) hasInlineUpstreamPassword() bool {
	for _, credential := range c.UpstreamCredentials {
		if credential.Password != "" {
			return true
		}
	}
	return false
}
