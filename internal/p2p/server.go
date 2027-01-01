package p2p

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

type Server struct{ blobs store.BlobStore }

func NewServer(blobs store.BlobStore) *Server { return &Server{blobs: blobs} }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix = "/cache/v1/blobs/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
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
