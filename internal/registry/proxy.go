package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
	"github.com/linuxsuren/distributed-image-cache/pkg/provider"
)

type BlobSource = provider.BlobSource

type Proxy struct {
	blobs       store.BlobStore
	resolver    *Resolver
	manifestDir string
	ttl         time.Duration
	mu          sync.Mutex
	hits        uint64
	misses      uint64
}

func NewProxy(blobs store.BlobStore, upstream *Client, source BlobSource, manifestDir string, ttl time.Duration) (*Proxy, error) {
	resolver, err := NewResolver(Route{Client: upstream, Source: source}, nil)
	if err != nil {
		return nil, fmt.Errorf("proxy dependencies are required: %w", err)
	}
	return NewProxyWithResolver(blobs, resolver, manifestDir, ttl)
}

func NewProxyWithResolver(blobs store.BlobStore, resolver *Resolver, manifestDir string, ttl time.Duration) (*Proxy, error) {
	if blobs == nil || resolver == nil {
		return nil, errors.New("proxy dependencies are required")
	}
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return nil, fmt.Errorf("create manifest cache: %w", err)
	}
	return &Proxy{blobs: blobs, resolver: resolver, manifestDir: manifestDir, ttl: ttl}, nil
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v2/" || r.URL.Path == "/v2" {
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.WriteHeader(http.StatusOK)
		return
	}
	const prefix = "/v2/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, prefix)
	if strings.HasSuffix(path, "/_catalog") {
		http.NotFound(w, r)
		return
	}
	marker := "/manifests/"
	if i := strings.Index(path, marker); i >= 0 {
		p.serveManifest(w, r, path[:i], strings.TrimPrefix(path[i+len(marker):], "/"))
		return
	}
	marker = "/blobs/"
	if i := strings.Index(path, marker); i >= 0 {
		p.serveBlob(w, r, path[:i], strings.TrimPrefix(path[i+len(marker):], "/"))
		return
	}
	http.NotFound(w, r)
}

func (p *Proxy) serveManifest(w http.ResponseWriter, r *http.Request, repository, reference string) {
	if !validRepository(repository) || reference == "" {
		http.Error(w, "invalid manifest path", http.StatusBadRequest)
		return
	}
	route := p.resolver.Resolve(r)
	key := cacheKey(route.Name + "@" + repository + "@" + reference + "@" + r.Header.Get("Accept"))
	cached, contentType, digest, ok := p.readManifest(key)
	if ok {
		writeManifest(w, cached, contentType, digest, r.Method == http.MethodHead)
		return
	}
	response, err := route.Client.FetchManifest(r.Context(), repository, reference, r.Header.Get("Accept"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		copyResponse(w, response)
		return
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		http.Error(w, "read upstream manifest: "+err.Error(), http.StatusBadGateway)
		return
	}
	contentType = response.Header.Get("Content-Type")
	digest = response.Header.Get("Docker-Content-Digest")
	p.writeManifest(key, body, contentType, digest)
	writeManifest(w, body, contentType, digest, r.Method == http.MethodHead)
}

func (p *Proxy) serveBlob(w http.ResponseWriter, r *http.Request, repository, digest string) {
	if !validRepository(repository) || !validDigest(digest) {
		http.Error(w, "invalid blob path", http.StatusBadRequest)
		return
	}
	route := p.resolver.Resolve(r)
	reader, err := p.blobs.Open(r.Context(), digest)
	if err == nil {
		atomic.AddUint64(&p.hits, 1)
	}
	if err != nil {
		atomic.AddUint64(&p.misses, 1)
		reader, err = p.fetchBlobFromSources(r.Context(), route.Source, repository, digest)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "blob unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	if info, statErr := p.blobsInfo(r.Context(), digest); statErr == nil {
		w.Header().Set("Content-Length", fmt.Sprint(info.Size))
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, reader)
}

// fetchBlobFromSources tries every candidate source and includes the local CAS
// write in the attempt. A peer can return HTTP 200 with a truncated or
// corrupted body; only a successful Put (with its SHA-256 verification) makes
// that attempt count as a success and stops the fallback chain.
func (p *Proxy) fetchBlobFromSources(ctx context.Context, source BlobSource, repository, digest string) (io.ReadCloser, error) {
	var lastErr error
	for _, candidate := range blobSources(source, repository) {
		reader, err := candidate.FetchBlob(ctx, repository, digest)
		if err != nil {
			lastErr = err
			continue
		}
		err = p.blobs.Put(ctx, digest, reader)
		_ = reader.Close()
		if err != nil {
			lastErr = err
			continue
		}
		reader, err = p.blobs.Open(ctx, digest)
		if err != nil {
			lastErr = err
			continue
		}
		return reader, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no blob source available")
	}
	return nil, lastErr
}

func (p *Proxy) blobsInfo(ctx context.Context, digest string) (store.BlobInfo, error) {
	entries, err := p.blobs.List(ctx)
	if err != nil {
		return store.BlobInfo{}, err
	}
	for _, entry := range entries {
		if entry.Digest == digest {
			return entry, nil
		}
	}
	return store.BlobInfo{}, os.ErrNotExist
}

type BlobStats struct {
	Hits    uint64  `json:"hits"`
	Misses  uint64  `json:"misses"`
	HitRate float64 `json:"hit_rate"`
}

func (p *Proxy) Stats() BlobStats {
	hits := atomic.LoadUint64(&p.hits)
	misses := atomic.LoadUint64(&p.misses)
	total := hits + misses
	rate := float64(0)
	if total > 0 {
		rate = float64(hits) / float64(total)
	}
	return BlobStats{Hits: hits, Misses: misses, HitRate: rate}
}

func (p *Proxy) ManifestCacheDir() string { return p.manifestDir }

func cacheKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
func validDigest(digest string) bool {
	if len(digest) != 71 || !strings.HasPrefix(digest, "sha256:") {
		return false
	}
	for _, value := range digest[len("sha256:"):] {
		if !((value >= '0' && value <= '9') || (value >= 'a' && value <= 'f')) {
			return false
		}
	}
	return true
}

func validRepository(repository string) bool {
	return repository != "" && !strings.Contains(repository, "..") && !strings.ContainsAny(repository, "\\\x00")
}

func (p *Proxy) readManifest(key string) ([]byte, string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	metaPath := filepath.Join(p.manifestDir, key+".meta")
	bodyPath := filepath.Join(p.manifestDir, key+".body")
	info, err := os.Stat(metaPath)
	if err != nil || time.Since(info.ModTime()) > p.ttl {
		return nil, "", "", false
	}
	meta, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, "", "", false
	}
	fields := strings.SplitN(string(meta), "\n", 2)
	if len(fields) != 2 {
		return nil, "", "", false
	}
	body, err := os.ReadFile(bodyPath)
	if err != nil {
		return nil, "", "", false
	}
	return body, fields[0], fields[1], true
}

func (p *Proxy) writeManifest(key string, body []byte, contentType, digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	bodyPath := filepath.Join(p.manifestDir, key+".body")
	metaPath := filepath.Join(p.manifestDir, key+".meta")
	_ = os.WriteFile(bodyPath+".tmp", body, 0o644)
	_ = os.Rename(bodyPath+".tmp", bodyPath)
	_ = os.WriteFile(metaPath+".tmp", []byte(contentType+"\n"+digest), 0o644)
	_ = os.Rename(metaPath+".tmp", metaPath)
}

func writeManifest(w http.ResponseWriter, body []byte, contentType, digest string, head bool) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if digest != "" {
		w.Header().Set("Docker-Content-Digest", digest)
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if len(body) > 0 && !head {
		_, _ = w.Write(body)
	}
}

func copyResponse(w http.ResponseWriter, response *http.Response) {
	for key, values := range response.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}
