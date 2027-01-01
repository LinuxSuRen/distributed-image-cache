package cluster

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/hashicorp/raft"
)

type fileRaftStore struct {
	mu     sync.Mutex
	path   string
	logs   map[uint64]raft.Log
	stable map[string][]byte
}

type fileRaftState struct {
	Logs   map[uint64]raft.Log `json:"logs"`
	Stable map[string][]byte   `json:"stable"`
}

func newFileRaftStore(path string) (*fileRaftStore, error) {
	s := &fileRaftStore{path: path, logs: map[uint64]raft.Log{}, stable: map[string][]byte{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var state fileRaftState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("decode raft state: %w", err)
	}
	if state.Logs != nil {
		s.logs = state.Logs
	}
	if state.Stable != nil {
		s.stable = state.Stable
	}
	return s, nil
}

func (s *fileRaftStore) persistLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(fileRaftState{Logs: s.logs, Stable: s.stable})
	if err != nil {
		return err
	}
	temp := s.path + ".tmp"
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, s.path)
}
func (s *fileRaftStore) FirstIndex() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result uint64
	for index := range s.logs {
		if result == 0 || index < result {
			result = index
		}
	}
	return result, nil
}
func (s *fileRaftStore) LastIndex() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result uint64
	for index := range s.logs {
		if index > result {
			result = index
		}
	}
	return result, nil
}
func (s *fileRaftStore) GetLog(index uint64, output *raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.logs[index]
	if !ok {
		return raft.ErrLogNotFound
	}
	*output = value
	output.Data = append([]byte(nil), value.Data...)
	return nil
}
func (s *fileRaftStore) StoreLog(value *raft.Log) error { return s.StoreLogs([]*raft.Log{value}) }
func (s *fileRaftStore) StoreLogs(values []*raft.Log) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, value := range values {
		clone := *value
		clone.Data = append([]byte(nil), value.Data...)
		s.logs[value.Index] = clone
	}
	return s.persistLocked()
}
func (s *fileRaftStore) DeleteRange(min, max uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.logs {
		if index >= min && index <= max {
			delete(s.logs, index)
		}
	}
	return s.persistLocked()
}
func (s *fileRaftStore) Set(key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stable[hex.EncodeToString(key)] = append([]byte(nil), value...)
	return s.persistLocked()
}
func (s *fileRaftStore) Get(key []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.stable[hex.EncodeToString(key)]
	if !ok {
		return nil, nil
	}
	return append([]byte(nil), value...), nil
}
func (s *fileRaftStore) SetUint64(key []byte, value uint64) error {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], value)
	return s.Set(key, encoded[:])
}
func (s *fileRaftStore) GetUint64(key []byte) (uint64, error) {
	value, err := s.Get(key)
	if err != nil || len(value) == 0 {
		return 0, err
	}
	if len(value) != 8 {
		return 0, fmt.Errorf("invalid stable uint64")
	}
	return binary.BigEndian.Uint64(value), nil
}

var _ raft.LogStore = (*fileRaftStore)(nil)
var _ raft.StableStore = (*fileRaftStore)(nil)
