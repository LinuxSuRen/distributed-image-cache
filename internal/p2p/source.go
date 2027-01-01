package p2p

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Source struct {
	peers  []string
	client *http.Client
	token  string
}

func NewSource(peers []string, tokens ...string) *Source {
	normalized := make([]string, 0, len(peers))
	for _, peer := range peers {
		peer = strings.TrimRight(strings.TrimSpace(peer), "/")
		if peer != "" {
			normalized = append(normalized, peer)
		}
	}
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	return &Source{peers: normalized, client: &http.Client{Timeout: 10 * time.Minute}, token: token}
}

func (s *Source) FetchBlob(ctx context.Context, _ string, digest string) (io.ReadCloser, error) {
	var lastErr error
	for _, peer := range s.peers {
		endpoint := peer + "/cache/v1/blobs/" + url.PathEscape(digest)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusOK {
			return resp.Body, nil
		}
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("peer %s returned %s", peer, resp.Status)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no peer has blob %s", digest)
	}
	return nil, lastErr
}

func (s *Source) Peers() []string { return append([]string(nil), s.peers...) }

type PeerStatus struct {
	URL        string `json:"url"`
	Healthy    bool   `json:"healthy"`
	StatusCode int    `json:"status_code"`
	LatencyMS  int64  `json:"latency_ms"`
	Error      string `json:"error,omitempty"`
}

func (s *Source) Health(ctx context.Context) []PeerStatus {
	result := make([]PeerStatus, 0, len(s.peers))
	for _, peer := range s.peers {
		started := time.Now()
		status := PeerStatus{URL: peer}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, peer+"/cache/v1/health", nil)
		if err == nil && s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		if err != nil {
			status.Error = err.Error()
			result = append(result, status)
			continue
		}
		response, requestErr := s.client.Do(req)
		status.LatencyMS = time.Since(started).Milliseconds()
		if requestErr != nil {
			status.Error = requestErr.Error()
			result = append(result, status)
			continue
		}
		status.StatusCode = response.StatusCode
		status.Healthy = response.StatusCode == http.StatusOK
		_ = response.Body.Close()
		result = append(result, status)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].URL < result[j].URL })
	return result
}
