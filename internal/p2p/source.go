package p2p

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/logging"
	"github.com/linuxsuren/distributed-image-cache/pkg/provider"
)

type Source struct {
	peers    []string
	client   *http.Client
	token    string
	registry string
	timeout  time.Duration

	mu     sync.Mutex
	health map[string]*peerHealth
}

const (
	peerCircuitFailureThreshold = 3
	peerCircuitCooldown         = 30 * time.Second
	maxPeerHealthEntries        = 1024
	// DefaultPeerTimeout is used when no explicit peer timeout is supplied.
	DefaultPeerTimeout = 5 * time.Second
	// healthScopeRepository is a reserved empty repository used only to make
	// health probe failures visible in the aggregate snapshot. Selection for
	// real repositories keeps its own independent state.
	healthScopeRepository = ""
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
	return NewSourceWithTimeout(peers, DefaultPeerTimeout, tokens...)
}

// NewSourceWithTimeout creates a peer source with a short timeout for health
// probes, TCP/TLS setup and response headers. Large blob bodies keep streaming
// without this short deadline.
func NewSourceWithTimeout(peers []string, timeout time.Duration, tokens ...string) *Source {
	return newSource(peers, "", timeout, tokens...)
}

// NewSourceForRegistry creates a peer source whose adaptive state is scoped to
// one upstream registry. A separate state bucket is kept for every repository
// so a peer that fails for one image path does not get penalized globally.
func NewSourceForRegistry(peers []string, registry string, tokens ...string) *Source {
	return NewSourceForRegistryWithTimeout(peers, registry, DefaultPeerTimeout, tokens...)
}

// NewSourceForRegistryWithTimeout is NewSourceForRegistry with an explicit
// peer timeout.
func NewSourceForRegistryWithTimeout(peers []string, registry string, timeout time.Duration, tokens ...string) *Source {
	return newSource(peers, registry, timeout, tokens...)
}

func newSource(peers []string, registry string, timeout time.Duration, tokens ...string) *Source {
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
	if timeout <= 0 {
		timeout = DefaultPeerTimeout
	}
	return &Source{
		peers:    normalized,
		client:   newPeerHTTPClient(timeout),
		token:    token,
		registry: strings.TrimRight(strings.TrimSpace(registry), "/"),
		timeout:  timeout,
		health:   make(map[string]*peerHealth),
	}
}

func newPeerHTTPClient(timeout time.Duration) *http.Client {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		transport = transport.Clone()
	} else {
		transport = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	transport.DialContext = (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = timeout
	transport.ResponseHeaderTimeout = timeout
	// Keep a long upper bound for blob bodies. Connection setup and response
	// headers are bounded by the much shorter transport timeouts above.
	return &http.Client{Transport: transport, Timeout: 10 * time.Minute}
}

const chunkSize int64 = 8 << 20
const chunkThreshold int64 = 16 << 20

func (s *Source) FetchBlob(ctx context.Context, repository, digest string) (io.ReadCloser, error) {
	peers := s.orderedPeers(repository)
	var lastErr error
	attempted := 0
	for _, peer := range peers {
		attempted++
		reader, err := (peerBlobSource{source: s, repository: repository, peer: peer}).FetchBlob(ctx, repository, digest)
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

// SourcesFor exposes one candidate per peer in the current repository-scoped
// preference order. The proxy can retry another peer after a payload
// verification failure before falling back to the upstream.
func (s *Source) SourcesFor(repository string) []provider.BlobSource {
	peers := s.orderedPeers(repository)
	result := make([]provider.BlobSource, 0, len(peers))
	for _, peer := range peers {
		result = append(result, peerBlobSource{source: s, repository: repository, peer: peer})
	}
	return result
}

type peerBlobSource struct {
	source     *Source
	repository string
	peer       string
}

// SourceLabel reports the selected peer in debug request logs without leaking
// credentials that might be embedded in the configured peer URL.
func (p peerBlobSource) SourceLabel() string {
	endpoint := logging.RedactURL(p.peer)
	if endpoint == "" {
		return "peer"
	}
	return "peer:" + endpoint
}

func (p peerBlobSource) FetchBlob(ctx context.Context, _ string, digest string) (io.ReadCloser, error) {
	started := time.Now()
	reader, err := p.source.fetchPeer(ctx, p.peer, digest)
	if err != nil {
		p.source.recordResult(p.repository, p.peer, time.Since(started), err)
		return nil, err
	}
	return &verifiedBlobReader{
		source:     p.source,
		repository: p.repository,
		peer:       p.peer,
		digest:     digest,
		started:    started,
		body:       reader,
		hasher:     sha256.New(),
	}, nil
}

// verifiedBlobReader hashes the payload while the caller consumes it. A peer
// success is recorded only after EOF and a matching digest; corrupted,
// truncated or abandoned transfers are recorded as peer failures.
type verifiedBlobReader struct {
	source     *Source
	repository string
	peer       string
	digest     string
	started    time.Time
	body       io.ReadCloser
	hasher     hash.Hash

	mu        sync.Mutex
	finished  bool
	readBytes int64
}

func (r *verifiedBlobReader) Read(buffer []byte) (int, error) {
	n, err := r.body.Read(buffer)
	if n > 0 {
		_, _ = r.hasher.Write(buffer[:n])
		r.mu.Lock()
		r.readBytes += int64(n)
		r.mu.Unlock()
	}
	if err == nil {
		return n, nil
	}
	if err == io.EOF {
		if finishErr := r.finish(nil); finishErr != nil {
			return n, finishErr
		}
		return n, io.EOF
	}
	r.finish(err)
	return n, err
}

func (r *verifiedBlobReader) Close() error {
	closeErr := r.body.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return closeErr
	}
	if r.readBytes > 0 {
		r.finishLocked(fmt.Errorf("peer %s blob read was closed after %d bytes", r.peer, r.readBytes))
		return closeErr
	}
	// The caller may have stopped without reading any payload (for example
	// because another request populated the local CAS first). There is not
	// enough evidence to count this as either a success or a failure.
	r.finished = true
	return closeErr
}

func (r *verifiedBlobReader) finish(readErr error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return nil
	}
	return r.finishLocked(readErr)
}

func (r *verifiedBlobReader) finishLocked(readErr error) error {
	r.finished = true
	if readErr == nil {
		got := "sha256:" + hex.EncodeToString(r.hasher.Sum(nil))
		if got != r.digest {
			readErr = fmt.Errorf("peer %s returned blob digest %s, want %s", r.peer, got, r.digest)
		}
	}
	r.source.recordResult(r.repository, r.peer, time.Since(r.started), readErr)
	return readErr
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
	reader := &temporaryBlobReader{file: file}
	cleanup := func() { _ = reader.Close() }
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
	return reader, nil
}

// temporaryBlobReader owns the temporary file used to assemble a chunked peer
// download. Closing the reader removes that file, so finished and abandoned
// transfers do not leave full-size blobs in the system temporary directory.
type temporaryBlobReader struct {
	file *os.File
	once sync.Once
	err  error
}

func (r *temporaryBlobReader) Read(buffer []byte) (int, error) {
	return r.file.Read(buffer)
}

func (r *temporaryBlobReader) Close() error {
	r.once.Do(func() {
		closeErr := r.file.Close()
		removeErr := os.Remove(r.file.Name())
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		r.err = errors.Join(closeErr, removeErr)
	})
	return r.err
}

func (s *Source) setToken(request *http.Request) {
	if s.token != "" {
		request.Header.Set("Authorization", "Bearer "+s.token)
	}
}

func (s *Source) Peers() []string { return append([]string(nil), s.peers...) }

type PeerStatus struct {
	URL string `json:"url"`
	// Route and Upstream identify the registry route that owns this health
	// entry. The default route reports "default"; an upstreams route reports
	// its cache Host alias. Upstream is the configured upstream URL.
	Route          string `json:"route,omitempty"`
	Upstream       string `json:"upstream,omitempty"`
	Healthy        bool   `json:"healthy"`
	StatusCode     int    `json:"status_code"`
	LatencyMS      int64  `json:"latency_ms"`
	SuccessCount   uint64 `json:"success_count,omitempty"`
	FailureCount   int    `json:"failure_count,omitempty"`
	CircuitOpen    bool   `json:"circuit_open"`
	LastFetchError string `json:"last_fetch_error,omitempty"`
	Error          string `json:"error,omitempty"`
}

// Health probes every peer concurrently. Each probe is bounded by the
// configured peer timeout, so unreachable peers do not accumulate delay.
func (s *Source) Health(ctx context.Context) []PeerStatus {
	result := make([]PeerStatus, len(s.peers))
	var wg sync.WaitGroup
	for index, peer := range s.peers {
		wg.Add(1)
		go func(index int, peer string) {
			defer wg.Done()
			result[index] = s.probeHealth(ctx, peer)
		}(index, peer)
	}
	wg.Wait()
	for index := range result {
		s.addHealthSnapshot(&result[index], result[index].URL)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].URL < result[j].URL })
	return result
}

func (s *Source) probeHealth(ctx context.Context, peer string) PeerStatus {
	started := time.Now()
	status := PeerStatus{URL: peer}
	probeCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, peer+"/cache/v1/health", nil)
	if err != nil {
		status.Error = err.Error()
		s.recordHealthResult(peer, time.Since(started), err)
		return status
	}
	s.setToken(request)
	response, requestErr := s.client.Do(request)
	status.LatencyMS = time.Since(started).Milliseconds()
	if requestErr != nil {
		status.Error = requestErr.Error()
		s.recordHealthResult(peer, time.Since(started), requestErr)
		return status
	}
	status.StatusCode = response.StatusCode
	status.Healthy = response.StatusCode == http.StatusOK
	statusText := response.Status
	_ = response.Body.Close()
	if status.Healthy {
		s.recordHealthSuccess(peer, time.Since(started))
		return status
	}
	healthErr := fmt.Errorf("peer %s health returned %s", peer, statusText)
	s.recordHealthResult(peer, time.Since(started), healthErr)
	return status
}

// recordHealthResult records probe failures under an empty repository scope.
// The aggregate health snapshot includes that scope, while orderedPeers only
// reads real repository scopes, so probe failures cannot change the existing
// per-repository selection order.
func (s *Source) recordHealthResult(peer string, latency time.Duration, err error) {
	s.recordResult(healthScopeRepository, peer, latency, err)
}

// recordHealthSuccess clears a previous probe failure and circuit without
// incrementing success_count. Only a fully validated blob fetch is a success.
func (s *Source) recordHealthSuccess(peer string, latency time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.health[s.healthKey(healthScopeRepository, peer)]
	if state == nil {
		return
	}
	state.lastUsed = time.Now()
	state.lastLatency = latency
	state.consecutiveErr = 0
	state.lastError = ""
	state.openUntil = time.Time{}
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
