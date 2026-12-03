package mcpauth

import (
	"context"
	"sync"
)

// MemStore is an in-memory Store for tests.
type MemStore struct {
	mu    sync.Mutex
	m     map[string]State
	locks map[string]*sync.Mutex
	// Saves counts Save calls.
	Saves int
}

// NewMemStore returns an empty MemStore.
func NewMemStore() *MemStore {
	return &MemStore{m: map[string]State{}, locks: map[string]*sync.Mutex{}}
}

func (s *MemStore) Load(_ context.Context, id string) (*State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &st, nil
}

func (s *MemStore) Save(_ context.Context, id string, st *State) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[id] = *st
	s.Saves++
	return nil
}

func (s *MemStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
	return nil
}

func (s *MemStore) Lock(_ context.Context, id string) (func(), error) {
	s.mu.Lock()
	l, ok := s.locks[id]
	if !ok {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock, nil
}
