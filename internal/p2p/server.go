package p2p

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

type Server struct {
	blobs store.BlobStore
	token string
}

func NewServer(blobs store.BlobStore, tokens ...string) *Server {
	token := ""
	if len(tokens) > 0 {
		token = tokens[0]
	}
	return &Server{blobs: blobs, token: token}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/cache/v1/health" {
		if s.token != "" && !authorized(r, s.token) {
			http.Error(w, "peer authorization required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"healthy":true}}`))
		return
	}
	const prefix = "/cache/v1/blobs/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	if s.token != "" && !authorized(r, s.token) {
		http.Error(w, "peer authorization required", http.StatusUnauthorized)
		return
	}
	digest := strings.TrimPrefix(r.URL.Path, prefix)
	reader, err := s.blobs.Open(r.Context(), digest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	if r.Method == http.MethodHead {
		return
	}
	if seeker, ok := reader.(io.ReadSeeker); ok {
		http.ServeContent(w, r, digest, time.Unix(0, 0), seeker)
		return
	}
	_, _ = io.Copy(w, reader)
}

func (s *Server) Has(ctx context.Context, digest string) bool {
	ok, err := s.blobs.Has(ctx, digest)
	return err == nil && ok
}

func authorized(r *http.Request, expected string) bool {
	provided := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(provided, "Bearer ") {
		provided = strings.TrimSpace(strings.TrimPrefix(provided, "Bearer "))
	}
	if provided == "" {
		provided = strings.TrimSpace(r.Header.Get("X-Cluster-Token"))
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}
