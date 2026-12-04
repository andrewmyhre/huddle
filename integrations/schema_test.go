package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

const orgSchema = `{"type":"object","required":["workspace","bot_token","team_id"],"properties":{
 "workspace":{"type":"string","maxLength":8},
 "tier":{"type":"integer","minimum":1,"maximum":3},
 "region":{"type":"string","enum":["eu","us"]},
 "on":{"type":"boolean"},
 "channels":{"type":"array","items":{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}}},
 "team_id":{"type":"string","readOnly":true},
 "bot_token":{"type":"string","writeOnly":true}}}`

func TestCompileSchemaClassifiesProperties(t *testing.T) {
	s, err := CompileSchema(json.RawMessage(orgSchema))
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsSecret("bot_token") || s.IsSecret("workspace") || s.IsSecret("team_id") {
		t.Error("secret classification wrong")
	}
	if !s.IsServerSet("team_id") || s.IsServerSet("bot_token") {
		t.Error("server-set classification wrong")
	}
	if !s.Has("tier") || s.Has("nope") {
		t.Error("Has wrong")
	}
	if !s.IsRequired("workspace") || !s.IsRequired("bot_token") || s.IsRequired("team_id") || s.IsRequired("tier") {
		t.Error("a server-set property must never be required of a request")
	}
	if got := s.SecretNames(); !reflect.DeepEqual(got, []string{"bot_token"}) {
		t.Errorf("SecretNames = %v", got)
	}
}

func TestSchemaValidate(t *testing.T) {
	s, err := CompileSchema(json.RawMessage(orgSchema))
	if err != nil {
		t.Fatal(err)
	}
	ok := func() map[string]any { return map[string]any{"workspace": "acme", "bot_token": "x"} }
	if err := s.Validate(ok()); err != nil {
		t.Fatalf("a valid document: %v", err)
	}
	for name, mod := range map[string]func(map[string]any){
		"required missing":    func(m map[string]any) { delete(m, "workspace") },
		"required secret":     func(m map[string]any) { delete(m, "bot_token") },
		"wrong type string":   func(m map[string]any) { m["workspace"] = 5 },
		"maxLength":           func(m map[string]any) { m["workspace"] = "123456789" },
		"integer minimum":     func(m map[string]any) { m["tier"] = 0 },
		"integer maximum":     func(m map[string]any) { m["tier"] = 4 },
		"integer not integer": func(m map[string]any) { m["tier"] = 1.5 },
		"enum":                func(m map[string]any) { m["region"] = "mars" },
		"boolean":             func(m map[string]any) { m["on"] = "yes" },
		"array item required": func(m map[string]any) { m["channels"] = []any{map[string]any{}} },
		"array not array":     func(m map[string]any) { m["channels"] = "x" },
	} {
		m := ok()
		mod(m)
		if err := s.Validate(m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := ok()
	good["tier"], good["region"], good["on"] = 2, "eu", true
	good["channels"] = []any{map[string]any{"name": "a"}}
	if err := s.Validate(good); err != nil {
		t.Errorf("a valid full document: %v", err)
	}
	m := ok()
	m["workspace"] = "123456789"
	if err := s.Validate(m); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Errorf("the message should name the property, got %v", err)
	}
}

func TestCompileSchemaRefuses(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":          `{`,
		"not object type":   `{"type":"string"}`,
		"secret not string": `{"type":"object","properties":{"k":{"type":"integer","writeOnly":true}}}`,
		"both flags":        `{"type":"object","properties":{"k":{"type":"string","writeOnly":true,"readOnly":true}}}`,
		"unknown required":  `{"type":"object","required":["ghost"],"properties":{}}`,
		"bad keyword":       `{"type":"object","properties":{"k":{"type":"nonsense"}}}`,
	} {
		if _, err := CompileSchema(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
}

// levelFake lists chosen levels with chosen schemas and requirements.
type levelFake struct {
	kind     string
	schemas  map[Level]string
	requires []Kind
	failWith string
}

func (f levelFake) Kind() string         { return f.kind }
func (f levelFake) Display() Display     { return Display{Name: f.kind} }
func (f levelFake) AuthModel() AuthModel { return AuthKeys }
func (f levelFake) Requires() []Kind     { return f.requires }
func (f levelFake) Test(context.Context, Host, Config) (TestResult, error) {
	return TestResult{OK: true}, nil
}
func (f levelFake) Levels() []Level {
	var out []Level
	for _, l := range AllLevels {
		if _, ok := f.schemas[l]; ok {
			out = append(out, l)
		}
	}
	return out
}
func (f levelFake) Schema(l Level) json.RawMessage { return json.RawMessage(f.schemas[l]) }
func (f levelFake) Validate(_ context.Context, _ Level, c Config) error {
	if f.failWith != "" {
		return errors.New(f.failWith + " " + c.Secrets["token"])
	}
	return nil
}

func TestRegisterCompilesEveryLevel(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(levelFake{kind: KindGitHub, schemas: map[Level]string{LevelOrg: `{"type":"string"}`}}); err == nil {
		t.Error("registered a kind whose level schema does not compile")
	}
	if err := r.Register(badLevel{levelFake{kind: KindSlack}}); err == nil {
		t.Error("registered a kind with an unknown level")
	}
	if err := r.Register(dupLevel{levelFake{kind: KindEmail, schemas: map[Level]string{LevelOrg: `{"type":"object"}`}}}); err == nil {
		t.Error("registered a kind listing a level twice")
	}
	if err := r.Register(levelFake{kind: KindGoogle, requires: []Kind{KindGoogle}}); err == nil {
		t.Error("registered a kind that requires itself")
	}
	all := levelFake{kind: KindGitHub, schemas: map[Level]string{
		LevelGlobal: `{"type":"object"}`, LevelOrg: `{"type":"object"}`, LevelProject: `{"type":"object"}`, LevelUser: `{"type":"object"}`}}
	if err := r.Register(all); err != nil {
		t.Fatal(err)
	}
	for _, l := range AllLevels {
		if !r.HasLevel(KindGitHub, l) {
			t.Errorf("level %s not held", l)
		}
	}
	if r.HasLevel(KindGitHub, "galaxy") || r.HasLevel(KindSlack, LevelOrg) {
		t.Error("HasLevel true for a level the kind does not list")
	}
	// A kind may list a subset.
	if err := r.Register(levelFake{kind: KindEmail, schemas: map[Level]string{LevelProject: `{"type":"object"}`}}); err != nil {
		t.Fatal(err)
	}
	if r.HasLevel(KindEmail, LevelOrg) || !r.HasLevel(KindEmail, LevelProject) {
		t.Error("a subset of levels is not honoured")
	}
}

type badLevel struct{ levelFake }

func (badLevel) Levels() []Level { return []Level{"galaxy"} }

type dupLevel struct{ levelFake }

func (d dupLevel) Levels() []Level { return []Level{LevelOrg, LevelOrg} }

func TestRequiresChecks(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(levelFake{kind: KindGoogle})
	_ = r.Register(levelFake{kind: KindGitHub, requires: []Kind{KindGoogle}})
	_ = r.Register(levelFake{kind: KindSlack, requires: []Kind{KindGoogle}})
	if got := r.Dependants(KindGoogle); !reflect.DeepEqual(got, []string{KindGitHub, KindSlack}) {
		t.Errorf("Dependants = %v", got)
	}
	if got := r.Dependants(KindGitHub); len(got) != 0 {
		t.Errorf("Dependants(github) = %v", got)
	}
	if err := r.CheckRequires(); err != nil {
		t.Errorf("a sound graph: %v", err)
	}
	missing := NewRegistry()
	_ = missing.Register(levelFake{kind: KindGitHub, requires: []Kind{KindGoogle}})
	if err := missing.CheckRequires(); err == nil {
		t.Error("a requirement on an unregistered kind passed")
	}
	cyc := NewRegistry()
	_ = cyc.Register(levelFake{kind: KindGitHub, requires: []Kind{KindGoogle}})
	_ = cyc.Register(levelFake{kind: KindGoogle, requires: []Kind{KindGitHub}})
	if err := cyc.CheckRequires(); err == nil {
		t.Error("a requires cycle passed")
	}
}

func globalRegistry(t *testing.T, failWith string) *Registry {
	t.Helper()
	r := NewRegistry()
	err := r.Register(levelFake{kind: KindGitHub, failWith: failWith, schemas: map[Level]string{
		LevelGlobal: `{"type":"object","required":["app_id","token"],"properties":{"app_id":{"type":"integer"},"token":{"type":"string","writeOnly":true}}}`}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(levelFake{kind: KindSlack, schemas: map[Level]string{LevelOrg: `{"type":"object"}`}}); err != nil {
		t.Fatal(err)
	}
	return r
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func noFile(string) ([]byte, error) { return nil, os.ErrNotExist }

func TestLoadGlobal(t *testing.T) {
	ctx := context.Background()
	const secret = "s3cret-token-value"
	r := globalRegistry(t, "")

	g := LoadGlobal(ctx, r, envOf(map[string]string{
		"HUDDLE_INTEGRATION_GITHUB_CONFIG":  `{"app_id":42}`,
		"HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"` + secret + `"}`,
		"HUDDLE_INTEGRATION_SLACK_CONFIG":   `{"x":1}`, // slack lists no global level: ignored
	}), noFile)
	if st := g.Status(KindGitHub); !st.Required || !st.Present || !st.Valid {
		t.Errorf("status = %+v", st)
	}
	if c, ok := g.Config(KindGitHub); !ok || c.Secrets["token"] != secret || c.Public["app_id"] != float64(42) {
		t.Errorf("config = %+v %v", c, ok)
	}
	if st := g.Status(KindSlack); st != (GlobalStatus{}) {
		t.Errorf("a kind without the level has status %+v", st)
	}
	if len(g.Problems()) != 0 {
		t.Errorf("problems = %v", g.Problems())
	}

	// The secrets come from a file when the variable is empty.
	g = LoadGlobal(ctx, r, envOf(map[string]string{
		"HUDDLE_INTEGRATION_GITHUB_CONFIG":       `{"app_id":42}`,
		"HUDDLE_INTEGRATION_GITHUB_SECRETS_FILE": "/run/secrets/gh",
	}), func(p string) ([]byte, error) {
		if p != "/run/secrets/gh" {
			return nil, os.ErrNotExist
		}
		return []byte(`{"token":"` + secret + `"}`), nil
	})
	if c, ok := g.Config(KindGitHub); !ok || c.Secrets["token"] != secret {
		t.Errorf("file secrets = %+v %v", c, ok)
	}

	// Absent: present false, no config.
	g = LoadGlobal(ctx, r, envOf(nil), noFile)
	if st := g.Status(KindGitHub); !st.Required || st.Present || st.Valid {
		t.Errorf("absent status = %+v", st)
	}
	if _, ok := g.Config(KindGitHub); ok {
		t.Error("config offered for an absent kind")
	}
}

func TestLoadGlobalRefusesInvalid(t *testing.T) {
	ctx := context.Background()
	const secret = "s3cret-token-value"
	for name, env := range map[string]map[string]string{
		"schema type":      {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":"x"}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"` + secret + `"}`},
		"required secret":  {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1}`},
		"unknown public":   {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1,"extra":1}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"` + secret + `"}`},
		"unknown secret":   {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"` + secret + `","other":"y"}`},
		"not json":         {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `nope`},
		"secrets not json": {"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `[1]`},
	} {
		g := LoadGlobal(ctx, globalRegistry(t, ""), envOf(env), noFile)
		st := g.Status(KindGitHub)
		if !st.Present || st.Valid {
			t.Errorf("%s: status %+v", name, st)
		}
		if _, ok := g.Config(KindGitHub); ok {
			t.Errorf("%s: config offered", name)
		}
		if len(g.Problems()) != 1 {
			t.Errorf("%s: problems %v", name, g.Problems())
		}
	}
	// The kind's own Validate runs, and a secret in its message is redacted.
	g := LoadGlobal(ctx, globalRegistry(t, "bad token"), envOf(map[string]string{
		"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS": `{"token":"` + secret + `"}`}), noFile)
	if st := g.Status(KindGitHub); st.Valid {
		t.Errorf("own Validate ignored: %+v", st)
	}
	if p := strings.Join(g.Problems(), "|"); !strings.Contains(p, "bad token") || strings.Contains(p, secret) {
		t.Errorf("problems = %q", p)
	}
	// A secrets file that cannot be read.
	g = LoadGlobal(ctx, globalRegistry(t, ""), envOf(map[string]string{
		"HUDDLE_INTEGRATION_GITHUB_CONFIG": `{"app_id":1}`, "HUDDLE_INTEGRATION_GITHUB_SECRETS_FILE": "/nope"}), noFile)
	if g.Status(KindGitHub).Valid || len(g.Problems()) != 1 {
		t.Errorf("unreadable file: %+v %v", g.Status(KindGitHub), g.Problems())
	}
}

func TestNilGlobalConfigIsEmpty(t *testing.T) {
	var g *GlobalConfig
	if g.Status(KindGitHub) != (GlobalStatus{}) || g.Problems() != nil {
		t.Error("nil GlobalConfig not empty")
	}
	if _, ok := g.Config(KindGitHub); ok {
		t.Error("nil GlobalConfig offered config")
	}
}

// TestCompileSchemaRefusesMisplacedFlags: only a direct top-level property may
// carry writeOnly or readOnly. Anywhere else the value would be stored and
// returned as public JSON while the schema claimed it secret.
func TestCompileSchemaRefusesMisplacedFlags(t *testing.T) {
	for name, raw := range map[string]string{
		"root writeOnly":       `{"type":"object","writeOnly":true,"properties":{}}`,
		"nested object":        `{"type":"object","properties":{"o":{"type":"object","properties":{"k":{"type":"string","writeOnly":true}}}}}`,
		"nested readOnly":      `{"type":"object","properties":{"o":{"type":"object","properties":{"k":{"type":"string","readOnly":true}}}}}`,
		"array items":          `{"type":"object","properties":{"a":{"type":"array","items":{"type":"string","writeOnly":true}}}}`,
		"array of objects":     `{"type":"object","properties":{"a":{"type":"array","items":{"type":"object","properties":{"k":{"type":"string","writeOnly":true}}}}}}`,
		"$defs":                `{"type":"object","$defs":{"s":{"type":"string","writeOnly":true}},"properties":{}}`,
		"definitions":          `{"type":"object","definitions":{"s":{"type":"string","writeOnly":true}},"properties":{}}`,
		"root allOf":           `{"type":"object","allOf":[{"properties":{"k":{"type":"string","writeOnly":true}}}],"properties":{}}`,
		"property anyOf":       `{"type":"object","properties":{"p":{"anyOf":[{"type":"string","writeOnly":true}]}}}`,
		"property oneOf":       `{"type":"object","properties":{"p":{"oneOf":[{"type":"string","readOnly":true}]}}}`,
		"additionalProperties": `{"type":"object","properties":{},"additionalProperties":{"type":"string","writeOnly":true}}`,
		"patternProperties":    `{"type":"object","properties":{},"patternProperties":{"^x":{"type":"string","writeOnly":true}}}`,
		"if then":              `{"type":"object","properties":{},"if":{"properties":{}},"then":{"properties":{"k":{"writeOnly":true}}}}`,
		"$ref on a property":   `{"type":"object","$defs":{"s":{"type":"string"}},"properties":{"p":{"$ref":"#/$defs/s"}}}`,
		"$ref to a flag":       `{"type":"object","properties":{"a":{"type":"string","writeOnly":true},"b":{"$ref":"#/properties/a"}}}`,
		"$ref to a file":       `{"type":"object","properties":{"p":{"$ref":"file:///etc/hostname"}}}`,
		"$ref to a remote":     `{"type":"object","properties":{"p":{"$ref":"https://example.com/s.json"}}}`,
		"$dynamicRef":          `{"type":"object","properties":{"p":{"$dynamicRef":"#x"}}}`,
		"$schema file":         `{"$schema":"file:///etc/hostname","type":"object","properties":{}}`,
	} {
		if _, err := CompileSchema(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
	// A property NAMED like a keyword is a name, not a flag; flags on a direct property stay allowed.
	ok := `{"type":"object","properties":{"writeOnly":{"type":"string"},"readOnly":{"type":"string"},"k":{"type":"string","writeOnly":true},"a":{"type":"array","items":{"type":"string"}}}}`
	s, err := CompileSchema(json.RawMessage(ok))
	if err != nil {
		t.Fatalf("a schema with properties named like keywords: %v", err)
	}
	if s.IsSecret("writeOnly") || !s.IsSecret("k") {
		t.Error("classification wrong for keyword-named properties")
	}
}

// TestValidationMessageCarriesNoValue: a refusal names the path and keyword,
// never any part of the document, even a value the validator itself would
// quote (a pattern failure) and one Go would escape.
func TestValidationMessageCarriesNoValue(t *testing.T) {
	s, err := CompileSchema(json.RawMessage(`{"type":"object","required":["a"],"properties":{
 "tok":{"type":"string","writeOnly":true,"pattern":"^[a-z]+$"},
 "n":{"type":"integer","maximum":3},
 "a":{"type":"string"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	secret := "zq'x\"y\\w kv"
	err = s.Validate(map[string]any{"tok": secret, "n": 99999, "a": "x"})
	if err == nil {
		t.Fatal("accepted")
	}
	for _, leak := range []string{"zq", "kv", "99999", " ", "x\"y", "'", "\\w"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("message %q carries %q", err.Error(), leak)
		}
	}
	if want := "/n: maximum; /tok: pattern"; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	if err := s.Validate(map[string]any{}); err == nil || err.Error() != "/: required a" {
		t.Errorf("required message = %v", err)
	}
}
