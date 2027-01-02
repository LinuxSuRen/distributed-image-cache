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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/logging"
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
	// Repository names may contain "manifests" and "blobs" as path segments,
	// while manifest references (tags or digests) and blob digests never
	// contain "/". The separator is therefore the last occurrence; if both
	// markers occur, the one closest to the end of the path wins.
	const (
		manifestMarker = "/manifests/"
		blobMarker     = "/blobs/"
	)
	manifestIndex := strings.LastIndex(path, manifestMarker)
	blobIndex := strings.LastIndex(path, blobMarker)
	if manifestIndex >= 0 && manifestIndex > blobIndex {
		p.serveManifest(w, r, path[:manifestIndex], strings.TrimPrefix(path[manifestIndex+len(manifestMarker):], "/"))
		return
	}
	if blobIndex >= 0 {
		p.serveBlob(w, r, path[:blobIndex], strings.TrimPrefix(path[blobIndex+len(blobMarker):], "/"))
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
	noteRouteDetails(r.Context(), route)
	key := manifestCacheKey(route, repository, reference, r.Header.Get("Accept"))
	cached, contentType, digest, ok := p.readManifest(key)
	if ok {
		logging.Note(r.Context(), logging.DetailCache, "hit")
		logging.Note(r.Context(), logging.DetailSource, "manifest-cache")
		writeManifest(w, cached, contentType, digest, r.Method == http.MethodHead)
		return
	}
	logging.Note(r.Context(), logging.DetailCache, "miss")
	logging.Note(r.Context(), logging.DetailSource, "upstream")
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
	noteRouteDetails(r.Context(), route)
	reader, err := p.blobs.Open(r.Context(), digest)
	if err == nil {
		atomic.AddUint64(&p.hits, 1)
		logging.Note(r.Context(), logging.DetailCache, "hit")
		logging.Note(r.Context(), logging.DetailSource, "local")
	}
	if err != nil {
		atomic.AddUint64(&p.misses, 1)
		logging.Note(r.Context(), logging.DetailCache, "miss")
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

func noteRouteDetails(ctx context.Context, route Route) {
	if route.Name != "" {
		logging.Note(ctx, logging.DetailRoute, route.Name)
	}
	if route.Client != nil {
		if upstream := logging.RedactURL(route.Client.BaseURL()); upstream != "" {
			logging.Note(ctx, logging.DetailUpstream, upstream)
		}
	}
}

type blobSourceLabeler interface {
	SourceLabel() string
}

func blobSourceLabel(source BlobSource) string {
	if labeler, ok := source.(blobSourceLabeler); ok {
		if label := strings.TrimSpace(labeler.SourceLabel()); label != "" {
			return label
		}
	}
	return "source"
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
		logging.Note(ctx, logging.DetailSource, blobSourceLabel(candidate))
		return reader, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no blob source available")
	}
	logging.Note(ctx, logging.DetailSource, "none")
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

// manifestCacheKey identifies a manifest by the selected route, the upstream
// it currently points at, and the request coordinates. Including the upstream
// URL means replacing a route or the default upstream changes the key, so a
// TTL entry from the previous upstream can never be served for the new one.
func manifestCacheKey(route Route, repository, reference, accept string) string {
	upstream := ""
	if route.Client != nil {
		upstream = route.Client.BaseURL()
	}
	return cacheKey(strings.Join([]string{route.Name, upstream, repository, reference, accept}, "\x00"))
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

// ManifestEntry describes one complete cached manifest pair (.body + .meta).
type ManifestEntry struct {
	Key       string
	Size      int64
	UpdatedAt time.Time
}

// ManifestStats describes the on-disk manifest cache. Count is the number of
// complete manifest entries; Bytes covers both .body and .meta files, so it
// also reflects incomplete pairs until the next cleanup removes them.
type ManifestStats struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

// ManifestStats reports the current manifest cache usage without modifying it.
func (p *Proxy) ManifestStats() (ManifestStats, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	files, _, err := p.scanManifestFiles()
	if err != nil {
		return ManifestStats{}, err
	}
	stats := ManifestStats{}
	for _, file := range files {
		stats.Bytes += file.size
		if file.hasBody && file.hasMeta {
			stats.Count++
		}
	}
	return stats, nil
}

// ManifestEntries returns complete manifest entries ordered from oldest to
// newest. The global collector uses it to evict manifest files alongside
// cached blobs.
func (p *Proxy) ManifestEntries() ([]ManifestEntry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	files, _, err := p.scanManifestFiles()
	if err != nil {
		return nil, err
	}
	entries := make([]ManifestEntry, 0, len(files))
	for _, file := range files {
		if !file.hasBody || !file.hasMeta {
			continue
		}
		entries = append(entries, ManifestEntry{Key: file.key, Size: file.size, UpdatedAt: file.updated})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].UpdatedAt.Equal(entries[j].UpdatedAt) {
			return entries[i].Key < entries[j].Key
		}
		return entries[i].UpdatedAt.Before(entries[j].UpdatedAt)
	})
	return entries, nil
}

// CleanupExpiredManifests deletes manifest entries older than the configured
// TTL together with incomplete pairs and temporary files left behind by
// interrupted writes. It holds the proxy lock while scanning and deleting, so
// a concurrent reader or writer observes either the old or the new files.
func (p *Proxy) CleanupExpiredManifests(now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	files, temporary, err := p.scanManifestFiles()
	if err != nil {
		return err
	}
	for _, name := range temporary {
		if err := os.Remove(filepath.Join(p.manifestDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, file := range files {
		expired := now.Sub(file.updated) > p.ttl
		if !expired && file.hasBody && file.hasMeta {
			continue
		}
		if err := p.removeManifestLocked(file.key); err != nil {
			return err
		}
	}
	return nil
}

// RemoveManifest deletes a single manifest entry by its cache key.
func (p *Proxy) RemoveManifest(key string) error {
	if !validManifestKey(key) {
		return errors.New("invalid manifest cache key")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.removeManifestLocked(key)
}

type manifestFile struct {
	key     string
	size    int64
	updated time.Time
	hasBody bool
	hasMeta bool
}

func (p *Proxy) scanManifestFiles() (map[string]*manifestFile, []string, error) {
	dirEntries, err := os.ReadDir(p.manifestDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]*manifestFile{}, nil, nil
		}
		return nil, nil, err
	}
	files := make(map[string]*manifestFile, len(dirEntries))
	temporary := []string{}
	for _, dirEntry := range dirEntries {
		if dirEntry.IsDir() {
			continue
		}
		name := dirEntry.Name()
		if strings.HasSuffix(name, ".tmp") {
			if _, _, ok := parseManifestFileName(strings.TrimSuffix(name, ".tmp")); ok {
				temporary = append(temporary, name)
			}
			continue
		}
		key, kind, ok := parseManifestFileName(name)
		if !ok {
			continue
		}
		info, err := dirEntry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, nil, err
		}
		file := files[key]
		if file == nil {
			file = &manifestFile{key: key, updated: info.ModTime()}
			files[key] = file
		} else if info.ModTime().After(file.updated) {
			file.updated = info.ModTime()
		}
		file.size += info.Size()
		if kind == "body" {
			file.hasBody = true
		} else {
			file.hasMeta = true
		}
	}
	return files, temporary, nil
}

func parseManifestFileName(name string) (key, kind string, ok bool) {
	for _, suffix := range []string{".body", ".meta"} {
		if strings.HasSuffix(name, suffix) {
			candidate := strings.TrimSuffix(name, suffix)
			if validManifestKey(candidate) {
				return candidate, strings.TrimPrefix(suffix, "."), true
			}
		}
	}
	return "", "", false
}

func validManifestKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for _, value := range key {
		if !((value >= '0' && value <= '9') || (value >= 'a' && value <= 'f')) {
			return false
		}
	}
	return true
}

func (p *Proxy) removeManifestLocked(key string) error {
	for _, suffix := range []string{".body", ".meta"} {
		if err := os.Remove(filepath.Join(p.manifestDir, key+suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (p *Proxy) readManifest(key string) ([]byte, string, string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	metaPath := filepath.Join(p.manifestDir, key+".meta")
	bodyPath := filepath.Join(p.manifestDir, key+".body")
	metaInfo, err := os.Stat(metaPath)
	if err != nil {
		return nil, "", "", false
	}
	bodyInfo, err := os.Stat(bodyPath)
	if err != nil {
		return nil, "", "", false
	}
	updated := metaInfo.ModTime()
	if bodyInfo.ModTime().After(updated) {
		updated = bodyInfo.ModTime()
	}
	if time.Since(updated) > p.ttl {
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
	if err := writeManifestFile(bodyPath, body); err != nil {
		return
	}
	_ = writeManifestFile(metaPath, []byte(contentType+"\n"+digest))
}

func writeManifestFile(path string, data []byte) error {
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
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
