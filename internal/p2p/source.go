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
	peers    []string
	client   *http.Client
	token    string
	registry string

	mu     sync.Mutex
	health map[string]*peerHealth
}

const (
	peerCircuitFailureThreshold = 3
	peerCircuitCooldown         = 30 * time.Second
	maxPeerHealthEntries        = 1024
)

type peerHealth struct {
	successes      uint64
	failures       uint64
	consecutiveErr int
	lastLatency    time.Duration
	lastError      string
	openUntil      time.Time
	lastUsed       time.Time
}

type peerHTTPError struct {
	status int
	text   string
}

func (e peerHTTPError) Error() string { return e.text }

func NewSource(peers []string, tokens ...string) *Source {
	return newSource(peers, "", tokens...)
}

// NewSourceForRegistry creates a peer source whose adaptive state is scoped to
// one upstream registry. A separate state bucket is kept for every repository
// so a peer that fails for one image path does not get penalized globally.
func NewSourceForRegistry(peers []string, registry string, tokens ...string) *Source {
	return newSource(peers, registry, tokens...)
}

func newSource(peers []string, registry string, tokens ...string) *Source {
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
	return &Source{
		peers:    normalized,
		client:   &http.Client{Timeout: 10 * time.Minute},
		token:    token,
		registry: strings.TrimRight(strings.TrimSpace(registry), "/"),
		health:   make(map[string]*peerHealth),
	}
}

const chunkSize int64 = 8 << 20
const chunkThreshold int64 = 16 << 20

func (s *Source) FetchBlob(ctx context.Context, repository, digest string) (io.ReadCloser, error) {
	peers := s.orderedPeers(repository)
	var lastErr error
	attempted := 0
	for _, peer := range peers {
		attempted++
		started := time.Now()
		reader, err := s.fetchPeer(ctx, peer, digest)
		s.recordResult(repository, peer, time.Since(started), err)
		if err == nil {
			return reader, nil
		}
		lastErr = err
	}
	if attempted == 0 && len(s.peers) > 0 {
		return nil, fmt.Errorf("all peers are temporarily unavailable for %s", s.selectionKey(repository))
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no peer has blob %s", digest)
	}
	return nil, lastErr
}

type orderedPeer struct {
	peer  string
	index int
	state peerHealth
	open  bool
}

func (s *Source) orderedPeers(repository string) []string {
	now := time.Now()
	s.mu.Lock()
	ordered := make([]orderedPeer, 0, len(s.peers))
	for index, peer := range s.peers {
		state := s.health[s.healthKey(repository, peer)]
		if state == nil {
			state = &peerHealth{}
		}
		ordered = append(ordered, orderedPeer{peer: peer, index: index, state: *state, open: state.openUntil.After(now)})
	}
	s.mu.Unlock()

	available := false
	for _, item := range ordered {
		if !item.open {
			available = true
			break
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		if available && left.open != right.open {
			return !left.open
		}
		leftRank := peerRank(left.state)
		rightRank := peerRank(right.state)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		if left.state.lastLatency > 0 && right.state.lastLatency > 0 && left.state.lastLatency != right.state.lastLatency {
			return left.state.lastLatency < right.state.lastLatency
		}
		return left.index < right.index
	})

	result := make([]string, 0, len(ordered))
	for _, item := range ordered {
		if available && item.open {
			continue
		}
		result = append(result, item.peer)
	}
	return result
}

func peerRank(state peerHealth) int {
	switch {
	case state.successes > 0 && state.consecutiveErr == 0:
		return 0
	case state.successes > uint64(state.consecutiveErr):
		return 1
	case state.successes == 0 && state.consecutiveErr == 0:
		return 2
	default:
		return 3
	}
}

func (s *Source) recordResult(repository, peer string, latency time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := s.healthKey(repository, peer)
	state := s.health[key]
	if state == nil {
		if len(s.health) >= maxPeerHealthEntries {
			var oldestKey string
			var oldest time.Time
			for candidateKey, candidate := range s.health {
				if oldestKey == "" || candidate.lastUsed.Before(oldest) {
					oldestKey = candidateKey
					oldest = candidate.lastUsed
				}
			}
			delete(s.health, oldestKey)
		}
		state = &peerHealth{}
		s.health[key] = state
	}
	state.lastUsed = time.Now()
	state.lastLatency = latency
	if err == nil {
		state.successes++
		state.consecutiveErr = 0
		state.lastError = ""
		state.openUntil = time.Time{}
		return
	}
	state.lastError = err.Error()
	if httpError, ok := err.(peerHTTPError); ok && httpError.status == http.StatusNotFound {
		return
	}
	state.failures++
	state.consecutiveErr++
	if state.consecutiveErr >= peerCircuitFailureThreshold {
		state.openUntil = time.Now().Add(peerCircuitCooldown)
	}
}

func (s *Source) selectionKey(repository string) string {
	if s.registry == "" {
		return repository
	}
	return s.registry + "/" + repository
}

func (s *Source) healthKey(repository, peer string) string {
	return s.selectionKey(repository) + "\x00" + peer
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
		return nil, peerHTTPError{status: response.StatusCode, text: fmt.Sprintf("peer %s returned %s", peer, response.Status)}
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
		return nil, peerHTTPError{status: response.StatusCode, text: fmt.Sprintf("peer %s returned %s", peer, response.Status)}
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
	URL            string `json:"url"`
	Healthy        bool   `json:"healthy"`
	StatusCode     int    `json:"status_code"`
	LatencyMS      int64  `json:"latency_ms"`
	SuccessCount   uint64 `json:"success_count,omitempty"`
	FailureCount   int    `json:"failure_count,omitempty"`
	CircuitOpen    bool   `json:"circuit_open"`
	LastFetchError string `json:"last_fetch_error,omitempty"`
	Error          string `json:"error,omitempty"`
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
			s.addHealthSnapshot(&status, peer)
			result = append(result, status)
			continue
		}
		response, requestErr := s.client.Do(req)
		status.LatencyMS = time.Since(started).Milliseconds()
		if requestErr != nil {
			status.Error = requestErr.Error()
			s.addHealthSnapshot(&status, peer)
			result = append(result, status)
			continue
		}
		status.StatusCode = response.StatusCode
		status.Healthy = response.StatusCode == http.StatusOK
		_ = response.Body.Close()
		s.addHealthSnapshot(&status, peer)
		result = append(result, status)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].URL < result[j].URL })
	return result
}

func (s *Source) addHealthSnapshot(status *PeerStatus, peer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, state := range s.health {
		if !strings.HasSuffix(key, "\x00"+peer) {
			continue
		}
		status.SuccessCount += state.successes
		status.FailureCount += int(state.failures)
		status.CircuitOpen = status.CircuitOpen || state.openUntil.After(now)
		if status.LastFetchError == "" && state.lastError != "" {
			status.LastFetchError = state.lastError
		}
	}
}
