package volumes

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/andrewmyhre/huddle/integrations"
	kv "github.com/andrewmyhre/huddle/volumes"
)

// The built-in volumes (IMM-3151, ADR 0004 section 3.3, amended 2026-12-09,
// part B), MVP slice: the sessions volume and a session's repository workspace,
// at the global level only. The settings are the global config's `builtin`
// object. They decide NEW claims; a claim that exists is reused as it is.
//
// What is in force for a field, first found wins: the global config's
// `builtin`, then the fallback (the deployment's own values: the old
// HUDDLE_VOLUMES_SESSIONS_* and HUDDLE_REPO_WORKSPACE_* environment and the
// GitHub integration's repo_workspace_* keys, as they were at startup), then the
// code default. The fallback is what the first stored `builtin` is seeded from;
// while the global config cannot hold a `builtin` (the deployment supplies the
// kind) it is what keeps the claims as they were.

// builtinState is the fallback, set once at startup.
type builtinState struct {
	mu       sync.RWMutex
	fallback kv.Builtin
}

// SetBuiltinFallback sets the deployment's own built-in settings: the seed of
// the stored ones and what applies for a field the global config leaves out.
func (i *Integration) SetBuiltinFallback(b kv.Builtin) {
	i.builtinState.mu.Lock()
	defer i.builtinState.mu.Unlock()
	i.builtinState.fallback = b
}

// Builtin is the settings a claim made now is created with. It is a
// volumes.BuiltinResolver: it is called at every launch, so a save applies from
// the next new claim with no restart.
func (i *Integration) Builtin() (kv.Builtin, bool) {
	i.builtinState.mu.RLock()
	fb := i.builtinState.fallback
	i.builtinState.mu.RUnlock()
	var stored builtinCfg
	if i.global != nil {
		if cfg, ok := i.global(); ok {
			if raw, ok := cfg.Public["builtin"]; ok {
				var wrap struct {
					B builtinCfg `json:"builtin"`
				}
				// A config that does not decode was refused when it was saved;
				// read as nothing set, the fallback applies.
				if decode(map[string]any{"builtin": raw}, &wrap) == nil {
					stored = wrap.B
				}
			}
		}
	}
	pick := func(vals ...string) string {
		for _, v := range vals {
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
		return ""
	}
	return kv.Builtin{
		Sessions: kv.Volume{
			StorageClass: pick(stored.Sessions.Class, fb.Sessions.StorageClass, kv.DefaultSessionsStorageClass),
			AccessMode:   pick(stored.Sessions.AccessMode, fb.Sessions.AccessMode, string(kv.DefaultSessionsAccessMode)),
			Size:         pick(stored.Sessions.Size, fb.Sessions.Size, kv.DefaultSessionsSize),
		},
		Repos: kv.SessionRepos{
			Class: pick(stored.Repos.Class, fb.Repos.Class, kv.DefaultSessionsStorageClass),
			Size:  pick(stored.Repos.Size, fb.Repos.Size, kv.DefaultSessionReposSize),
		},
	}, true
}

// BuiltinPublic is b as the public `builtin` object of the global config: the
// seed. A field that is empty is left out, so it keeps its code default.
func BuiltinPublic(b kv.Builtin) map[string]any {
	set := func(m map[string]any, k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			m[k] = v
		}
	}
	sessions, repos := map[string]any{}, map[string]any{}
	set(sessions, "class", b.Sessions.StorageClass)
	set(sessions, "access_mode", b.Sessions.AccessMode)
	set(sessions, "size", b.Sessions.Size)
	set(repos, "class", b.Repos.Class)
	set(repos, "size", b.Repos.Size)
	return map[string]any{"sessions": sessions, "repos": repos}
}

// HasBuiltin reports whether a global config's public values carry a `builtin`
// key: the seed is keyed on its absence.
func HasBuiltin(public map[string]any) bool {
	_, ok := public["builtin"]
	return ok
}

// validateBuiltin holds the stored built-in settings to the rules of every
// save: each class is one the platform admits and is not empty (an empty class
// is the cluster default, which could be any class), the sessions access mode
// is ReadWriteMany or ReadWriteOnce, and each size is a positive whole number
// of bytes at most max_size.
func (i *Integration) validateBuiltin(ctx context.Context, public map[string]any) error {
	raw, ok := public["builtin"]
	if !ok || raw == nil {
		return nil
	}
	var wrap struct {
		B builtinCfg `json:"builtin"`
	}
	if err := decode(map[string]any{"builtin": raw}, &wrap); err != nil {
		return fmt.Errorf("builtin is not the built-in volume settings: %w", err)
	}
	b := wrap.B
	maxText := b.MaxSize
	if strings.TrimSpace(maxText) == "" {
		maxText = DefaultBuiltinMaxSize
	}
	maxQ, err := parseBytes("builtin.max_size", maxText)
	if err != nil {
		return err
	}
	save := integrations.AdmissionCheckRequested(ctx)
	var admitted func(string) (bool, string)
	checkClass := func(what, class string, present bool) error {
		if !present {
			return nil
		}
		class = strings.TrimSpace(class)
		if class == "" {
			return fmt.Errorf("%s is empty: name a storage class (an empty class means the cluster default, which is not allowed)", what)
		}
		if admitted == nil {
			var err error
			if admitted, err = i.admittedSet(ctx); err != nil {
				// Loading a stored row must not depend on the cluster being
				// readable now: only a save is refused for it.
				if !save {
					return nil
				}
				return err
			}
		}
		if ok, why := admitted(class); !ok {
			if !save {
				// A stored class that left the cap still loads; creating a claim
				// of it is refused by admission with a clear error.
				if i.warn != nil {
					i.warn(fmt.Sprintf("the stored Volumes %s is no longer admitted by the platform: %s", what, why))
				}
				return nil
			}
			return fmt.Errorf("%s: %s", what, why)
		}
		return nil
	}
	checkSize := func(what, size string) error {
		if size == "" {
			return nil
		}
		q, err := parseBytes(what, size)
		if err != nil {
			return err
		}
		if q.Cmp(maxQ) > 0 {
			return fmt.Errorf("%s %q is above builtin.max_size %s", what, size, maxText)
		}
		return nil
	}
	if err := checkClass("builtin.sessions.class", b.Sessions.Class, rawHas(raw, "sessions", "class")); err != nil {
		return err
	}
	if err := checkClass("builtin.repos.class", b.Repos.Class, rawHas(raw, "repos", "class")); err != nil {
		return err
	}
	switch b.Sessions.AccessMode {
	case "", "ReadWriteMany", "ReadWriteOnce":
	default:
		return fmt.Errorf("builtin.sessions.access_mode %q is not ReadWriteMany or ReadWriteOnce", b.Sessions.AccessMode)
	}
	if err := checkSize("builtin.sessions.size", b.Sessions.Size); err != nil {
		return err
	}
	return checkSize("builtin.repos.size", b.Repos.Size)
}

// rawHas reports whether the decoded builtin object has role.field.
func rawHas(raw any, role, field string) bool {
	m, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	r, ok := m[role].(map[string]any)
	if !ok {
		return false
	}
	_, ok = r[field]
	return ok
}
