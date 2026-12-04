package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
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

// GlobalStatus is all an API may say about a kind's global config.
type GlobalStatus struct {
	// Required: the kind lists the global level.
	Required bool
	// Present: some config or secrets were supplied.
	Present bool
	// Valid: what was supplied passed the schema and the kind's own checks.
	Valid bool
}

// GlobalConfig is the loaded global config of every kind that lists the level.
type GlobalConfig struct {
	status   map[string]GlobalStatus
	cfg      map[string]Config
	problems []string
}

// EnvName is the environment variable prefix of a kind's global config.
func EnvName(kind, suffix string) string {
	return "HUDDLE_INTEGRATION_" + strings.ToUpper(kind) + "_" + suffix
}

// LoadGlobal reads the global config of every registered kind that lists
// LevelGlobal. getenv and readFile are os.Getenv and os.ReadFile in
// production.
func LoadGlobal(ctx context.Context, reg *Registry, getenv func(string) string, readFile func(string) ([]byte, error)) *GlobalConfig {
	g := &GlobalConfig{status: map[string]GlobalStatus{}, cfg: map[string]Config{}}
	for _, kind := range reg.Kinds() {
		sc, ok := reg.Schema(kind, LevelGlobal)
		if !ok {
			continue
		}
		st := GlobalStatus{Required: true}
		public, secrets, present, err := readGlobalEnv(kind, getenv, readFile)
		st.Present = present
		if err == nil && present {
			err = checkGlobal(ctx, reg, kind, sc, public, secrets)
		}
		switch {
		case err != nil:
			g.problems = append(g.problems, fmt.Sprintf("%s: %v", kind, redactAll(err.Error(), secrets)))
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
	return g.status[kind]
}

// Config is kind's valid global config, for the server-side code that acts on
// it. It never reaches a response.
func (g *GlobalConfig) Config(kind string) (Config, bool) {
	if g == nil {
		return Config{}, false
	}
	c, ok := g.cfg[kind]
	return c, ok
}

// Problems lists the kinds whose supplied global config was refused, each with
// a reason that carries no secret value, for the startup log.
func (g *GlobalConfig) Problems() []string {
	if g == nil {
		return nil
	}
	return append([]string(nil), g.problems...)
}
