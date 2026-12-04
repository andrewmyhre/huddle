package integrations

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ErrUnknownKind is returned for a kind that is not registered.
var ErrUnknownKind = errors.New("integrations: unknown kind")

var validKinds = map[string]bool{KindGitHub: true, KindEmail: true, KindSlack: true, KindGoogle: true, KindVolumes: true}

// Registry is an in-process table of integrations by kind. It is filled once
// at startup (cmd/huddle-go) and read afterwards.
type Registry struct {
	mu      sync.RWMutex
	byKey   map[string]Integration
	schemas map[string]map[Level]*Schema
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{byKey: map[string]Integration{}, schemas: map[string]map[Level]*Schema{}}
}

// Register adds an integration. It refuses a nil value, a kind outside the
// closed set, a kind registered twice, a level that is unknown or listed
// twice, a level whose schema does not compile, and a kind that requires
// itself.
func (r *Registry) Register(i Integration) error {
	if i == nil {
		return errors.New("integrations: nil integration")
	}
	k := i.Kind()
	if !validKinds[k] {
		return fmt.Errorf("%w: %q is not one of the compiled-in kinds", ErrUnknownKind, k)
	}
	compiled := map[Level]*Schema{}
	for _, l := range i.Levels() {
		if !l.Valid() {
			return fmt.Errorf("integrations: kind %q lists unknown level %q", k, l)
		}
		if _, dup := compiled[l]; dup {
			return fmt.Errorf("integrations: kind %q lists level %q twice", k, l)
		}
		sc, err := CompileSchema(i.Schema(l))
		if err != nil {
			return fmt.Errorf("integrations: kind %q, level %q: %w", k, l, err)
		}
		compiled[l] = sc
	}
	for _, req := range i.Requires() {
		if req == k {
			return fmt.Errorf("integrations: kind %q requires itself", k)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byKey[k]; dup {
		return fmt.Errorf("integrations: kind %q is already registered", k)
	}
	r.byKey[k] = i
	r.schemas[k] = compiled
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

// Schema returns the compiled schema of kind at level. The second result is
// false when the kind is not registered or does not list the level.
func (r *Registry) Schema(kind string, level Level) (*Schema, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.schemas[kind][level]
	return s, ok
}

// HasLevel reports whether kind lists level.
func (r *Registry) HasLevel(kind string, level Level) bool {
	_, ok := r.Schema(kind, level)
	return ok
}

// Dependants returns the registered kinds that require kind, sorted.
func (r *Registry) Dependants(kind string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []string
	for k, i := range r.byKey {
		for _, req := range i.Requires() {
			if req == kind {
				out = append(out, k)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// CheckRequires verifies, once every kind is registered, that each required
// kind is registered and that the requirements have no cycle. A cycle could
// never be installed: each kind would need the other first.
func (r *Registry) CheckRequires() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for k, i := range r.byKey {
		for _, req := range i.Requires() {
			if _, ok := r.byKey[req]; !ok {
				return fmt.Errorf("integrations: kind %q requires %q, which is not registered", k, req)
			}
		}
	}
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(k string) error
	visit = func(k string) error {
		switch state[k] {
		case 1:
			return fmt.Errorf("integrations: kind %q is part of a requires cycle", k)
		case 2:
			return nil
		}
		state[k] = 1
		for _, req := range r.byKey[k].Requires() {
			if err := visit(req); err != nil {
				return err
			}
		}
		state[k] = 2
		return nil
	}
	for k := range r.byKey {
		if err := visit(k); err != nil {
			return err
		}
	}
	return nil
}
