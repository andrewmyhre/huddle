package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Global config (IMM-3025, IMM-3150): the deployment-wide settings of a kind
// that lists LevelGlobal. Since IMM-3150 (ADR 0004 section 3.3, amendment A)
// the database holds the value and wins. The environment only seeds it:
//
//	HUDDLE_INTEGRATION_K_CONFIG        the public values, one JSON object
//	HUDDLE_INTEGRATION_K_SECRETS       the secret values, one JSON object
//	HUDDLE_INTEGRATION_K_SECRETS_FILE  a file holding that object, used when
//	                                   the variable above is empty
//
// LoadGlobal reads those once and keeps them as a snapshot. Until the server
// package has read the stored rows the snapshot is also the config in use
// (source GlobalSourceSeed), so a process without a database behaves as it
// always did. The server then, per kind, either applies the stored row
// (SetStored, SetSeeded: the row wins and the snapshot is ignored) or, when
// there is no row, writes the snapshot as one. A value is checked against the
// kind's global schema and its own Validate; a kind whose value does not pass
// is held as invalid and its config is not offered. It never stops the server.
// No method serialises a config: the only thing a route may say about it is
// GlobalStatus. A GlobalConfig is safe for concurrent use; a save replaces a
// kind's whole Config (the maps a reader holds are never changed).

// GlobalStatus is all an API may say about a kind's global config.
type GlobalStatus struct {
	// Required: the kind lists the global level.
	Required bool
	// Present: some config or secrets were supplied.
	Present bool
	// Valid: what was supplied passed the schema and the kind's own checks.
	Valid bool
	// Source is where the config in use came from: GlobalSourceSeed (the
	// deployment's environment, first start only) or GlobalSourceStored (the
	// Admin's UI), or empty when nothing was supplied.
	Source string
	// Reason says why a supplied config was refused: the properties and
	// keywords it failed on ("/app_id: pattern") or the kind's own message.
	// It never carries a value. Empty while the config is valid or absent.
	Reason string
	// EnvIgnored: the deployment also supplies a value for the kind and it is
	// not used, because the Admin's stored value wins.
	EnvIgnored bool
	// UpdatedBy and UpdatedAt say who last wrote the stored row and when; zero
	// while nothing is stored.
	UpdatedBy string
	UpdatedAt time.Time
}

// The sources of a global config.
const (
	// GlobalSourceSeed: first set from the deployment's environment.
	GlobalSourceSeed = "seed"
	// GlobalSourceStored: set from the Integrations page.
	GlobalSourceStored = "stored"
)

// GlobalConfig is the loaded global config of every kind that lists the level.
type GlobalConfig struct {
	mu       sync.RWMutex
	status   map[string]GlobalStatus
	cfg      map[string]Config
	problems []string
	// env marks the kinds the deployment supplied anything for, and envStatus
	// and envCfg are what the environment's value came to at startup (the
	// seed, and what DELETE returns to).
	env       map[string]bool
	envStatus map[string]GlobalStatus
	envCfg    map[string]Config
}

// EnvName is the environment variable prefix of a kind's global config.
func EnvName(kind, suffix string) string {
	return "HUDDLE_INTEGRATION_" + strings.ToUpper(kind) + "_" + suffix
}

// LoadGlobal reads the global config of every registered kind that lists
// LevelGlobal. getenv and readFile are os.Getenv and os.ReadFile in
// production.
func LoadGlobal(ctx context.Context, reg *Registry, getenv func(string) string, readFile func(string) ([]byte, error)) *GlobalConfig {
	g := &GlobalConfig{status: map[string]GlobalStatus{}, cfg: map[string]Config{}, env: map[string]bool{},
		envStatus: map[string]GlobalStatus{}, envCfg: map[string]Config{}}
	for _, kind := range reg.Kinds() {
		sc, ok := reg.Schema(kind, LevelGlobal)
		if !ok {
			continue
		}
		st := GlobalStatus{Required: true}
		public, secrets, present, err := readGlobalEnv(kind, getenv, readFile)
		st.Present = present
		if present {
			st.Source = GlobalSourceSeed
			g.env[kind] = true
		}
		if err == nil && present {
			err = checkGlobal(ctx, reg, kind, sc, public, secrets)
		}
		switch {
		case err != nil:
			st.Reason = redactAll(err.Error(), secrets)
			g.problems = append(g.problems, fmt.Sprintf("%s: %v", kind, st.Reason))
		case present:
			st.Valid = true
			g.cfg[kind] = Config{Public: public, Secrets: secrets}
		}
		g.status[kind] = st
		g.envStatus[kind] = st
		if c, ok := g.cfg[kind]; ok {
			g.envCfg[kind] = c
		}
	}
	sort.Strings(g.problems)
	return g
}

func readGlobalEnv(kind string, getenv func(string) string, readFile func(string) ([]byte, error)) (public map[string]any, secrets map[string]string, present bool, err error) {
	public, secrets = map[string]any{}, map[string]string{}
	if v := strings.TrimSpace(getenv(EnvName(kind, "CONFIG"))); v != "" {
		present = true
		if e := json.Unmarshal([]byte(v), &public); e != nil || public == nil {
			return nil, nil, present, fmt.Errorf("%s is not a JSON object", EnvName(kind, "CONFIG"))
		}
	}
	raw := strings.TrimSpace(getenv(EnvName(kind, "SECRETS")))
	if raw == "" {
		if path := strings.TrimSpace(getenv(EnvName(kind, "SECRETS_FILE"))); path != "" {
			present = true
			b, e := readFile(path)
			if e != nil {
				return nil, nil, present, fmt.Errorf("cannot read %s", EnvName(kind, "SECRETS_FILE"))
			}
			raw = strings.TrimSpace(string(b))
		}
	}
	if raw != "" {
		present = true
		if e := json.Unmarshal([]byte(raw), &secrets); e != nil || secrets == nil {
			return nil, nil, present, fmt.Errorf("the secrets of %s are not a JSON object of strings", kind)
		}
	}
	return public, secrets, present, nil
}

// checkGlobal validates one kind's global document the way every other level
// is validated on write.
func checkGlobal(ctx context.Context, reg *Registry, kind string, sc *Schema, public map[string]any, secrets map[string]string) error {
	doc := map[string]any{}
	for k, v := range public {
		if !sc.Has(k) || sc.IsSecret(k) {
			return fmt.Errorf("config has no public field %q", k)
		}
		doc[k] = v
	}
	for k, v := range secrets {
		if !sc.IsSecret(k) {
			return fmt.Errorf("secrets has no secret field %q", k)
		}
		doc[k] = v
	}
	if err := sc.Validate(doc); err != nil {
		return err
	}
	i, err := reg.Get(kind)
	if err != nil {
		return err
	}
	return i.Validate(ctx, LevelGlobal, Config{Public: public, Secrets: secrets})
}

func redactAll(text string, secrets map[string]string) string {
	for _, v := range secrets {
		if v != "" {
			text = strings.ReplaceAll(text, v, "[redacted]")
		}
	}
	return text
}

// Status is what an API may say about kind's global config. A kind that does
// not list the level has the zero value.
func (g *GlobalConfig) Status(kind string) GlobalStatus {
	if g == nil {
		return GlobalStatus{}
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.status[kind]
}

// Config is kind's valid global config, for the server-side code that acts on
// it. It never reaches a response.
func (g *GlobalConfig) Config(kind string) (Config, bool) {
	if g == nil {
		return Config{}, false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	c, ok := g.cfg[kind]
	return c, ok
}

// Problems lists the kinds whose supplied global config was refused, each with
// a reason that carries no secret value, for the startup log.
func (g *GlobalConfig) Problems() []string {
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return append([]string(nil), g.problems...)
}

// EnvSupplied reports whether the environment supplies anything for kind
// (valid or not). It no longer blocks an edit: it says a seed exists.
func (g *GlobalConfig) EnvSupplied(kind string) bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.env[kind]
}

// EnvSeed is the environment's value for kind as read at startup, when it
// supplied one and it passed the checks: what a first start stores.
func (g *GlobalConfig) EnvSeed(kind string) (Config, bool) {
	if g == nil {
		return Config{}, false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	c, ok := g.envCfg[kind]
	return c, ok
}

// EnvDiffers names what the environment's value for kind differs in from a
// stored one: "config" when the public JSON differs, "secrets a, b" for the
// secret names present on one side only. Values of secrets are never compared
// or returned. Empty when the same, or when the environment supplies nothing.
func (g *GlobalConfig) EnvDiffers(kind string, public map[string]any, secretNames []string) string {
	if g == nil {
		return ""
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.envDiffersLocked(kind, public, secretNames)
}

func (g *GlobalConfig) envDiffersLocked(kind string, public map[string]any, secretNames []string) string {
	if !g.env[kind] {
		return ""
	}
	envPublic, envSecrets := g.envCfg[kind].Public, g.envCfg[kind].Secrets
	var parts []string
	a, _ := json.Marshal(envPublic)
	b, _ := json.Marshal(public)
	if string(a) != string(b) && !(len(envPublic) == 0 && len(public) == 0) {
		parts = append(parts, "config")
	}
	have := map[string]bool{}
	for _, n := range secretNames {
		have[n] = true
	}
	var diff []string
	for n := range envSecrets {
		if !have[n] {
			diff = append(diff, n)
		}
		delete(have, n)
	}
	for n := range have {
		diff = append(diff, n)
	}
	sort.Strings(diff)
	if len(diff) > 0 {
		parts = append(parts, "secrets "+strings.Join(diff, ", "))
	}
	return strings.Join(parts, ", ")
}

// Check validates a global document for kind without storing it: the schema
// (public values and secrets together) and the kind's own Validate. The error
// names properties and keywords or the kind's own message, never a value. A
// kind that does not list the global level is ErrUnknownKind.
func Check(ctx context.Context, reg *Registry, kind string, public map[string]any, secrets map[string]string) error {
	sc, ok := reg.Schema(kind, LevelGlobal)
	if !ok {
		return fmt.Errorf("%w: %q has no global level", ErrUnknownKind, kind)
	}
	if err := checkGlobal(ctx, reg, kind, sc, public, secrets); err != nil {
		return errors.New(redactAll(err.Error(), secrets))
	}
	return nil
}

// SetStored makes the Admin's stored config the one in use for kind, live: the
// next Config call returns it. It is checked like the environment's; a
// refused config leaves the kind held as invalid, with the reason, and offers
// nothing. The stored value wins over the environment (IMM-3150). public and
// secrets must not be changed afterwards.
func (g *GlobalConfig) SetStored(ctx context.Context, reg *Registry, kind string, public map[string]any, secrets map[string]string) error {
	return g.set(ctx, reg, kind, GlobalSourceStored, public, secrets)
}

// SetSeeded is SetStored for a row whose source is the seed: what the
// environment supplied on a first start, read back from the database.
func (g *GlobalConfig) SetSeeded(ctx context.Context, reg *Registry, kind string, public map[string]any, secrets map[string]string) error {
	return g.set(ctx, reg, kind, GlobalSourceSeed, public, secrets)
}

func (g *GlobalConfig) set(ctx context.Context, reg *Registry, kind, source string, public map[string]any, secrets map[string]string) error {
	if g == nil {
		return errors.New("integrations: no global config")
	}
	sc, ok := reg.Schema(kind, LevelGlobal)
	if !ok {
		return fmt.Errorf("%w: %q has no global level", ErrUnknownKind, kind)
	}
	if public == nil {
		public = map[string]any{}
	}
	if secrets == nil {
		secrets = map[string]string{}
	}
	err := checkGlobal(ctx, reg, kind, sc, public, secrets)
	g.mu.Lock()
	defer g.mu.Unlock()
	names := make([]string, 0, len(secrets))
	for n, v := range secrets {
		if v != "" {
			names = append(names, n)
		}
	}
	// The environment is ignored once a row exists; say so unless the row is
	// the seed itself and still the same.
	st := GlobalStatus{Required: true, Present: true, Source: source,
		EnvIgnored: g.env[kind] && (source == GlobalSourceStored || g.envDiffersLocked(kind, public, names) != "")}
	if err != nil {
		st.Reason = redactAll(err.Error(), secrets)
		delete(g.cfg, kind)
	} else {
		st.Valid = true
		g.cfg[kind] = Config{Public: public, Secrets: secrets}
	}
	g.status[kind] = st
	g.problems = withoutKind(g.problems, kind)
	if err != nil {
		g.problems = append(g.problems, fmt.Sprintf("%s: %v", kind, st.Reason))
		sort.Strings(g.problems)
	}
	return nil
}

// Stamp records who wrote kind's stored row and when, for the status.
func (g *GlobalConfig) Stamp(kind, by string, at time.Time) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.status[kind]
	st.UpdatedBy, st.UpdatedAt = by, at
	g.status[kind] = st
}

// MarkUnreadable holds kind as invalid with reason when its stored row could
// not be read, so the environment's value is not silently used in its place:
// the row wins even when it cannot be opened. reason must carry no value.
func (g *GlobalConfig) MarkUnreadable(kind, reason string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.cfg, kind)
	g.status[kind] = GlobalStatus{Required: true, Present: true, Source: GlobalSourceStored, Reason: reason, EnvIgnored: g.env[kind]}
	g.problems = append(withoutKind(g.problems, kind), kind+": "+reason)
	sort.Strings(g.problems)
}

// ClearStored drops the stored config of kind after its row was deleted: the
// kind returns to what the environment supplied at startup, or reads as not
// configured when it supplied nothing.
func (g *GlobalConfig) ClearStored(reg *Registry, kind string) error {
	if g == nil {
		return errors.New("integrations: no global config")
	}
	if _, ok := reg.Schema(kind, LevelGlobal); !ok {
		return fmt.Errorf("%w: %q has no global level", ErrUnknownKind, kind)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.cfg, kind)
	g.status[kind] = GlobalStatus{Required: true}
	g.problems = withoutKind(g.problems, kind)
	if g.env[kind] {
		g.status[kind] = g.envStatus[kind]
		if c, ok := g.envCfg[kind]; ok {
			g.cfg[kind] = c
		}
		if st := g.envStatus[kind]; st.Reason != "" {
			g.problems = append(g.problems, fmt.Sprintf("%s: %v", kind, st.Reason))
			sort.Strings(g.problems)
		}
	}
	return nil
}

func withoutKind(problems []string, kind string) []string {
	var out []string
	for _, p := range problems {
		if !strings.HasPrefix(p, kind+": ") {
			out = append(out, p)
		}
	}
	return out
}
