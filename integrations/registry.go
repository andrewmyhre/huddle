package integrations

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ErrUnknownKind is returned for a kind that is not registered.
var ErrUnknownKind = errors.New("integrations: unknown kind")

var validKinds = map[string]bool{KindGitHub: true, KindEmail: true, KindSlack: true, KindGoogle: true}

// Registry is an in-process table of integrations by kind. It is filled once
// at startup (cmd/huddle-go) and read afterwards.
type Registry struct {
	mu    sync.RWMutex
	byKey map[string]Integration
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byKey: map[string]Integration{}}
}

// Register adds an integration. It refuses a nil value, a kind outside the
// closed set, and a kind registered twice.
func (r *Registry) Register(i Integration) error {
	if i == nil {
		return errors.New("integrations: nil integration")
	}
	k := i.Kind()
	if !validKinds[k] {
		return fmt.Errorf("%w: %q is not one of the compiled-in kinds", ErrUnknownKind, k)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byKey[k]; dup {
		return fmt.Errorf("integrations: kind %q is already registered", k)
	}
	r.byKey[k] = i
	return nil
}

// Get returns the integration registered for kind, or ErrUnknownKind.
func (r *Registry) Get(kind string) (Integration, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	i, ok := r.byKey[kind]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	return i, nil
}

// Kinds returns the registered kinds, sorted.
func (r *Registry) Kinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.byKey))
	for k := range r.byKey {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
