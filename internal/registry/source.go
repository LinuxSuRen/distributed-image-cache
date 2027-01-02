package registry

import (
	"context"
	"fmt"
	"io"
)

type UpstreamSource struct{ Client *Client }

// SourceLabel identifies the source in debug request logs.
func (s UpstreamSource) SourceLabel() string { return "upstream" }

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

// BlobSourceList exposes an ordered list of candidate blob sources. The proxy
// uses it to continue with the next source when fetching succeeds at the HTTP
// level but the payload fails digest verification or cannot be committed to
// the local CAS.
type BlobSourceList interface {
	Sources() []BlobSource
}

// Sources returns the configured candidates in priority order.
func (s FallbackSource) Sources() []BlobSource {
	candidates := make([]BlobSource, 0, 2)
	if s.First != nil {
		candidates = append(candidates, s.First)
	}
	if s.Second != nil {
		candidates = append(candidates, s.Second)
	}
	return candidates
}

// BlobSourceListFor exposes candidates whose order depends on the repository.
// Peer providers use it so a corrupt payload from one peer can be retried
// against the next peer before reaching the upstream.
type BlobSourceListFor interface {
	SourcesFor(repository string) []BlobSource
}

// SourcesFor returns the configured candidates; repositories do not affect
// the order of a simple fallback source.
func (s FallbackSource) SourcesFor(string) []BlobSource { return s.Sources() }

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

func blobSources(source BlobSource, repository string) []BlobSource {
	if source == nil {
		return nil
	}
	if list, ok := source.(BlobSourceListFor); ok {
		var result []BlobSource
		for _, candidate := range list.SourcesFor(repository) {
			result = append(result, blobSources(candidate, repository)...)
		}
		return result
	}
	if list, ok := source.(BlobSourceList); ok {
		var result []BlobSource
		for _, candidate := range list.Sources() {
			result = append(result, blobSources(candidate, repository)...)
		}
		return result
	}
	return []BlobSource{source}
}
