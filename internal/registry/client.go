package registry

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Client struct {
	baseURL string
	http    *http.Client
}

func NewClient(baseURL string) (*Client, error) {
	normalized := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	parsed, err := url.Parse(normalized)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("invalid upstream URL %q", baseURL)
	}
	return &Client{baseURL: normalized, http: &http.Client{Timeout: 10 * time.Minute}}, nil
}

// BaseURL returns the normalized upstream URL. Routing uses it as part of the
// manifest cache key so a configuration change cannot reuse entries produced
// by a different upstream.
func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) Fetch(ctx context.Context, path string, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	_ = resp.Body.Close()
	token, err := c.token(ctx, challenge)
	if err != nil {
		return nil, err
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return c.http.Do(req)
}

func (c *Client) FetchManifest(ctx context.Context, repository, reference string, accept string) (*http.Response, error) {
	return c.Fetch(ctx, "/v2/"+repository+"/manifests/"+url.PathEscape(reference), accept)
}

func (c *Client) FetchBlob(ctx context.Context, repository, digest string) (*http.Response, error) {
	return c.Fetch(ctx, "/v2/"+repository+"/blobs/"+url.PathEscape(digest), "application/octet-stream")
}

var challengePattern = regexp.MustCompile(`(?i)^Bearer\s+(.+)$`)

func (c *Client) token(ctx context.Context, challenge string) (string, error) {
	matches := challengePattern.FindStringSubmatch(challenge)
	if len(matches) != 2 {
		return "", fmt.Errorf("unsupported registry auth challenge")
	}
	values := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(matches[1]))
	scanner.Split(splitComma)
	for scanner.Scan() {
		piece := strings.TrimSpace(scanner.Text())
		key, value, ok := strings.Cut(piece, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"`)
	}
	realm := values["realm"]
	if realm == "" {
		return "", fmt.Errorf("registry auth realm is missing")
	}
	query := url.Values{}
	if service := values["service"]; service != "" {
		query.Set("service", service)
	}
	if scope := values["scope"]; scope != "" {
		query.Set("scope", scope)
	}
	tokenURL := realm
	if encoded := query.Encode(); encoded != "" {
		tokenURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("registry token request returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var payload struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := jsonUnmarshal(body, &payload); err != nil {
		return "", err
	}
	if payload.Token == "" {
		payload.Token = payload.AccessToken
	}
	if payload.Token == "" {
		return "", fmt.Errorf("registry token response is empty")
	}
	return payload.Token, nil
}

func splitComma(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == ',' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) != 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// Kept as a variable to keep the client easy to replace in tests.
var jsonUnmarshal = func(data []byte, value any) error {
	return json.Unmarshal(data, value)
}
