package registry

import (
	"context"
	"fmt"
	"io"
)

type UpstreamSource struct{ Client *Client }

func (s UpstreamSource) FetchBlob(ctx context.Context, repository, digest string) (io.ReadCloser, error) {
	response, err := s.Client.FetchBlob(ctx, repository, digest)
	if err != nil {
		return nil, err
	}
	if response.StatusCode/100 != 2 {
		_ = response.Body.Close()
		return nil, fmt.Errorf("upstream blob returned %s", response.Status)
	}
	return response.Body, nil
}

type FallbackSource struct{ First, Second BlobSource }

func (s FallbackSource) FetchBlob(ctx context.Context, repository, digest string) (io.ReadCloser, error) {
	if s.First != nil {
		if body, err := s.First.FetchBlob(ctx, repository, digest); err == nil {
			return body, nil
		}
	}
	if s.Second == nil {
		return nil, fmt.Errorf("no blob source available")
	}
	return s.Second.FetchBlob(ctx, repository, digest)
}
