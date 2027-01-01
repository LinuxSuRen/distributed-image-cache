package store

import (
	"context"
	"io"
)

// BlobStore is the storage boundary for immutable OCI blobs. Implementations
// may use a local filesystem, object storage, or a remote cache.
type BlobStore interface {
	Has(ctx context.Context, digest string) (bool, error)
	Open(ctx context.Context, digest string) (io.ReadCloser, error)
	Put(ctx context.Context, digest string, src io.Reader) error
	Remove(ctx context.Context, digest string) error
	List(ctx context.Context) ([]BlobInfo, error)
}

type BlobInfo struct {
	Digest   string
	Size     int64
	Accessed int64
}
