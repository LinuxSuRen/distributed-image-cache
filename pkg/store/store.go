// Package store exposes the data-layer contracts used by cache-agent. A future
// object-store or chunked P2P implementation can satisfy BlobStore without
// changing the Registry proxy.
package store

import internalstore "github.com/linuxsuren/distributed-image-cache/internal/store"

type BlobStore = internalstore.BlobStore
type BlobInfo = internalstore.BlobInfo
type FileStore = internalstore.FileStore

var NewFileStore = internalstore.NewFileStore
