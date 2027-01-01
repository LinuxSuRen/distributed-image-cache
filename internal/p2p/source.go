package p2p

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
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

const chunkSize int64 = 8 << 20
const chunkThreshold int64 = 16 << 20

func (s *Source) FetchBlob(ctx context.Context, _ string, digest string) (io.ReadCloser, error) {
	var lastErr error
	for _, peer := range s.peers {
		reader, err := s.fetchPeer(ctx, peer, digest)
		if err == nil {
			return reader, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no peer has blob %s", digest)
	}
	return nil, lastErr
}

func (s *Source) fetchPeer(ctx context.Context, peer, digest string) (io.ReadCloser, error) {
	endpoint := peer + "/cache/v1/blobs/" + url.PathEscape(digest)
	head, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint, nil)
	if err != nil {
		return nil, err
	}
	s.setToken(head)
	response, err := s.client.Do(head)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("peer %s returned %s", peer, response.Status)
	}
	size, parseErr := strconv.ParseInt(response.Header.Get("Content-Length"), 10, 64)
	_ = response.Body.Close()
	if parseErr == nil && size >= chunkThreshold {
		return s.fetchChunked(ctx, endpoint, size)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	s.setToken(request)
	response, err = s.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("peer %s returned %s", peer, response.Status)
	}
	return response.Body, nil
}

func (s *Source) fetchChunked(ctx context.Context, endpoint string, size int64) (io.ReadCloser, error) {
	file, err := os.CreateTemp("", ".image-cache-blob-*")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = file.Close(); _ = os.Remove(file.Name()) }
	if err := file.Truncate(size); err != nil {
		cleanup()
		return nil, err
	}
	chunks := int((size + chunkSize - 1) / chunkSize)
	jobs := make(chan int, chunks)
	for i := 0; i < chunks; i++ {
		jobs <- i
	}
	close(jobs)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var firstErr error
	var errMu sync.Mutex
	workers := chunks
	if workers > 4 {
		workers = 4
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				start := int64(index) * chunkSize
				end := start + chunkSize - 1
				if end >= size {
					end = size - 1
				}
				request, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
				if reqErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = reqErr
						cancel()
					}
					errMu.Unlock()
					return
				}
				request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
				s.setToken(request)
				response, doErr := s.client.Do(request)
				if doErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = doErr
						cancel()
					}
					errMu.Unlock()
					return
				}
				data, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if response.StatusCode != http.StatusPartialContent && response.StatusCode != http.StatusOK {
					readErr = fmt.Errorf("peer range returned %s", response.Status)
				}
				if readErr == nil && int64(len(data)) != end-start+1 {
					readErr = fmt.Errorf("peer range size mismatch")
				}
				if readErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = readErr
						cancel()
					}
					errMu.Unlock()
					return
				}
				if _, writeErr := file.WriteAt(data, start); writeErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = writeErr
						cancel()
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		cleanup()
		return nil, firstErr
	}
	if _, err := file.Seek(0, 0); err != nil {
		cleanup()
		return nil, err
	}
	return file, nil
}

func (s *Source) setToken(request *http.Request) {
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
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
