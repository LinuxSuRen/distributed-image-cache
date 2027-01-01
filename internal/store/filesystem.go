package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type FileStore struct{ root string }

func NewFileStore(root string) (*FileStore, error) {
	if root == "" {
		return nil, errors.New("store root is empty")
	}
	if err := os.MkdirAll(filepath.Join(root, "blobs", "sha256"), 0o755); err != nil {
		return nil, fmt.Errorf("create store: %w", err)
	}
	return &FileStore{root: root}, nil
}

func (s *FileStore) path(digest string) (string, error) {
	if !digestPattern.MatchString(digest) {
		return "", fmt.Errorf("unsupported digest %q", digest)
	}
	return filepath.Join(s.root, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:")), nil
}

func (s *FileStore) Has(_ context.Context, digest string) (bool, error) {
	p, err := s.path(digest)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func (s *FileStore) Open(_ context.Context, digest string) (io.ReadCloser, error) {
	p, err := s.path(digest)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	_ = os.Chtimes(p, time.Now(), time.Now())
	return f, nil
}

func (s *FileStore) Put(_ context.Context, digest string, src io.Reader) error {
	p, err := s.path(digest)
	if err != nil {
		return err
	}
	if ok, _ := s.Has(context.Background(), digest); ok {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".blob-*")
	if err != nil {
		return fmt.Errorf("create temporary blob: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	h := sha256.New()
	if _, err := io.Copy(tmp, io.TeeReader(src, h)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write blob: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close blob: %w", err)
	}
	got := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if got != digest {
		return fmt.Errorf("blob digest mismatch: expected %s, got %s", digest, got)
	}
	if err := os.Rename(tmpName, p); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return fmt.Errorf("commit blob: %w", err)
	}
	return nil
}

func (s *FileStore) Remove(_ context.Context, digest string) error {
	p, err := s.path(digest)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *FileStore) List(_ context.Context) ([]BlobInfo, error) {
	dir := filepath.Join(s.root, "blobs", "sha256")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	result := make([]BlobInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) != 64 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		result = append(result, BlobInfo{Digest: "sha256:" + entry.Name(), Size: info.Size(), Accessed: info.ModTime().UnixNano()})
	}
	return result, nil
}

func (s *FileStore) Root() string { return s.root }
