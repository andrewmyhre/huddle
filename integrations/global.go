package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Global config (IMM-3025): the deployment's own settings for a kind that
// lists LevelGlobal, read once at startup from the environment (or a mounted
// file for the secrets) and held in memory. It is never written to the
// database and no API returns it: GlobalConfig has no method that serialises
// it, and the only thing a route may say about it is GlobalStatus.
//
// Per kind K (upper case):
//
//	HUDDLE_INTEGRATION_K_CONFIG        the public values, one JSON object
//	HUDDLE_INTEGRATION_K_SECRETS       the secret values, one JSON object
//	HUDDLE_INTEGRATION_K_SECRETS_FILE  a file holding that object, used when
//	                                   the variable above is empty
//
// A value is checked against the kind's global schema and its own Validate.
// A kind whose value does not pass is held as invalid and its config is not
// offered; it does not stop the server.
//
// IMM-3040: the Admin can also set a kind's global config from the UI. That
// config is stored (sealed) by the server package and handed here with
// SetStored, at startup and on every save, so a save takes effect without a
// restart. The environment wins: while it supplies anything for a kind, the
// stored config is not used and SetStored refuses (ErrSetByDeployment). A
// GlobalConfig is safe for concurrent use; a reload replaces a kind's whole
// Config (the maps a reader holds are never changed).

// GlobalStatus is all an API may say about a kind's global config.
type GlobalStatus struct {
	// Required: the kind lists the global level.
	Required bool
	// Present: some config or secrets were supplied.
	Present bool
	// Valid: what was supplied passed the schema and the kind's own checks.
	Valid bool
	// Source is where the config in use came from: GlobalSourceEnv (the
	// deployment, which always wins), GlobalSourceStored (the Admin's UI) or
	// empty when nothing was supplied.
	Source string
	// Reason says why a supplied config was refused: the properties and
	// keywords it failed on ("/app_id: pattern") or the kind's own message.
	// It never carries a value. Empty while the config is valid or absent.
	Reason string
}

// The sources of a global config.
const (
	GlobalSourceEnv    = "env"
	GlobalSourceStored = "stored"
)

// ErrSetByDeployment is returned when a stored config is offered for a kind
// whose config the deployment supplies: the environment wins.
var ErrSetByDeployment = errors.New("integrations: the deployment supplies this kind's global config")

// GlobalConfig is the loaded global config of every kind that lists the level.
type GlobalConfig struct {
	mu       sync.RWMutex
	status   map[string]GlobalStatus
	cfg      map[string]Config
	problems []string
	// env marks the kinds the deployment supplied anything for.
	env map[string]bool
}

// EnvName is the environment variable prefix of a kind's global config.
func EnvName(kind, suffix string) string {
	return "HUDDLE_INTEGRATION_" + strings.ToUpper(kind) + "_" + suffix
}

// LoadGlobal reads the global config of every registered kind that lists
// LevelGlobal. getenv and readFile are os.Getenv and os.ReadFile in
// production.
func LoadGlobal(ctx context.Context, reg *Registry, getenv func(string) string, readFile func(string) ([]byte, error)) *GlobalConfig {
	g := &GlobalConfig{status: map[string]GlobalStatus{}, cfg: map[string]Config{}, env: map[string]bool{}}
	for _, kind := range reg.Kinds() {
		sc, ok := reg.Schema(kind, LevelGlobal)
		if !ok {
			continue
		}
		st := GlobalStatus{Required: true}
		public, secrets, present, err := readGlobalEnv(kind, getenv, readFile)
		st.Present = present
		if present {
			st.Source = GlobalSourceEnv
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

// SetByDeployment reports whether the environment supplies anything for kind,
// in which case a stored config is ignored and an edit is refused.
func (g *GlobalConfig) SetByDeployment(kind string) bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.env[kind]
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
// nothing. It returns ErrSetByDeployment, changing nothing, while the
// environment supplies the kind. public and secrets must not be changed
// afterwards.
func (g *GlobalConfig) SetStored(ctx context.Context, reg *Registry, kind string, public map[string]any, secrets map[string]string) error {
	if g == nil {
		return errors.New("integrations: no global config")
	}
	sc, ok := reg.Schema(kind, LevelGlobal)
	if !ok {
		return fmt.Errorf("%w: %q has no global level", ErrUnknownKind, kind)
	}
	if g.SetByDeployment(kind) {
		return ErrSetByDeployment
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
	st := GlobalStatus{Required: true, Present: true, Source: GlobalSourceStored}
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

// ClearStored drops the stored config of kind, so the kind reads as not
// configured. It returns ErrSetByDeployment, changing nothing, while the
// environment supplies the kind.
func (g *GlobalConfig) ClearStored(reg *Registry, kind string) error {
	if g == nil {
		return errors.New("integrations: no global config")
	}
	if _, ok := reg.Schema(kind, LevelGlobal); !ok {
		return fmt.Errorf("%w: %q has no global level", ErrUnknownKind, kind)
	}
	if g.SetByDeployment(kind) {
		return ErrSetByDeployment
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.cfg, kind)
	g.status[kind] = GlobalStatus{Required: true}
	g.problems = withoutKind(g.problems, kind)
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
