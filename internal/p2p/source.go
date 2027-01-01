package p2p

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
