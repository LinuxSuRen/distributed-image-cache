// Package provider defines extension points for remote blob sources.
package provider

import (
	"context"
	"io"
)

// BlobSource fetches an immutable OCI blob. The repository is included because
// some registries authorize a digest within a repository scope.
type BlobSource interface {
	FetchBlob(ctx context.Context, repository, digest string) (io.ReadCloser, error)
}
