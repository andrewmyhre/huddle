package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/roles"
)

// Per-level integration config (IMM-3025): the org level through the org
// rig, the project level through the link rig, the Requires checks and the
// kinds route. The user level and the Postgres-backed parts are in
// integrationlevels_db_test.go.

const (
	// projectFakeSchema is the project level of the fake: a bounded string, a
	// bounded integer, one required secret and a server-set property.
	projectFakeSchema = `{"type":"object","required":["channel_prefix","api_key"],"properties":{
 "channel_prefix":{"type":"string","maxLength":10},
 "retries":{"type":"integer","minimum":0,"maximum":5},
 "mode":{"type":"string","enum":["fast","safe"]},
 "installation_ref":{"type":"string","readOnly":true},
 "api_key":{"type":"string","writeOnly":true}}}`
	// userFakeSchema is the user level: an optional public value and a secret.
	userFakeSchema = `{"type":"object","properties":{
 "display":{"type":"string","maxLength":10},
 "pat":{"type":"string","writeOnly":true}}}`
	globalFakeSchema = `{"type":"object","required":["app_id","private_key"],"properties":{
 "app_id":{"type":"integer"},
 "private_key":{"type":"string","writeOnly":true}}}`

	projectKey = "fake-project-api-key-do-not-leak-0003"
)

func allLevelSchemas() map[integrations.Level]string {
	return map[integrations.Level]string{
		integrations.LevelGlobal:  globalFakeSchema,
		integrations.LevelOrg:     orgFakeSchema,
		integrations.LevelProject: projectFakeSchema,
		integrations.LevelUser:    userFakeSchema,
	}
}

// putKind PUTs an org integration of any kind.
func (rig *integRig) putKind(t *testing.T, kind string, body map[string]any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	return rig.do(t, http.MethodPut, strings.Replace(OrganizationIntegrationPath, "{kind}", kind, 1), string(b)).Code
}

func (rig *integRig) deleteKind(t *testing.T, kind string) (int, string) {
	t.Helper()
	rec := rig.do(t, http.MethodDelete, strings.Replace(OrganizationIntegrationPath, "{kind}", kind, 1), "")
	return rec.Code, rec.Body.String()
}

func (rig *integRig) enabled(kind string) (installed, enabled bool) {
	r, ok := rig.store.rows[integKey(rig.orgID, kind)]
	return ok, ok && r.Enabled
}

// TestOrgConfigIsValidatedAgainstItsSchema: every JSON Schema keyword the
// core relies on refuses a bad org document with a 422, stores nothing and
// audits nothing; a good one is accepted.
func TestOrgConfigIsValidatedAgainstItsSchema(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.fake.schemas = map[integrations.Level]string{integrations.LevelOrg: `{"type":"object","required":["workspace","bot_token"],"properties":{
 "workspace":{"type":"string","maxLength":6},
 "tier":{"type":"integer","minimum":1,"maximum":3},
 "region":{"type":"string","enum":["eu","us"]},
 "on":{"type":"boolean"},
 "channels":{"type":"array","items":{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}}},
 "bot_token":{"type":"string","writeOnly":true}}}`}
	// The registry compiled the schema at registration, so a fake with another
	// schema is registered afresh.
	reg := integrations.NewRegistry()
	if err := reg.Register(rig.fake); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
	good := func(mod func(c map[string]any)) map[string]any {
		return integBody(func(b map[string]any) {
			b["secrets"] = map[string]any{"bot_token": fakeToken}
			mod(b["config"].(map[string]any))
		})
	}
	for name, mod := range map[string]func(c map[string]any){
		"string too long":     func(c map[string]any) { c["workspace"] = "toolongname" },
		"wrong type":          func(c map[string]any) { c["workspace"] = 12 },
		"integer below min":   func(c map[string]any) { c["tier"] = 0 },
		"integer above max":   func(c map[string]any) { c["tier"] = 9 },
		"enum":                func(c map[string]any) { c["region"] = "mars" },
		"boolean":             func(c map[string]any) { c["on"] = "yes" },
		"array item required": func(c map[string]any) { c["channels"] = []any{map[string]any{}} },
		"required missing":    func(c map[string]any) { delete(c, "workspace") },
	} {
		rec := rig.put(t, good(mod))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: put = %d %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), fakeToken) {
			t.Errorf("%s: the refusal carries a secret", name)
		}
	}
	if len(rig.store.rows) != 0 || len(rig.store.audit) != 0 {
		t.Error("a refused put stored or audited something")
	}
	if rec := rig.put(t, good(func(c map[string]any) {
		c["tier"], c["region"], c["on"] = 2, "eu", true
		c["channels"] = []any{map[string]any{"name": "general"}}
	})); rec.Code != http.StatusOK {
		t.Fatalf("a valid document = %d %s", rec.Code, rec.Body)
	}
	// The required secret is validated too: dropping it from a first save.
	fresh := newIntegRig(t)
	fresh.fake.schemas = rig.fake.schemas
	fresh.api.reg = reg
	if rec := fresh.put(t, map[string]any{"config": map[string]any{"workspace": "acme"}}); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "bot_token") {
		t.Errorf("a missing required secret = %d %s", rec.Code, rec.Body)
	}
}

// TestOrgLevelWithoutOrgSchema: a kind that does not list the org level can
// still be installed (and so enabled and required) with no config; any
// property is refused.
func TestOrgLevelWithoutOrgSchema(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.fake.schemas = map[integrations.Level]string{integrations.LevelProject: projectFakeSchema}
	reg := integrations.NewRegistry()
	if err := reg.Register(rig.fake); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
	if rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "x"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("config for a kind with no org level = %d", rec.Code)
	}
	if rec := rig.put(t, map[string]any{}); rec.Code != http.StatusOK {
		t.Errorf("an empty install = %d %s", rec.Code, rec.Body)
	}
}

// requiresRig is an org rig with two fake kinds: slack requires github.
func requiresRig(t *testing.T) *integRig {
	t.Helper()
	rig := newIntegRig(t)
	rig.fake.requires = []integrations.Kind{integrations.KindGitHub}
	if err := rig.api.reg.Register(&fakeIntegration{kind: integrations.KindGitHub}); err != nil {
		t.Fatal(err)
	}
	return rig
}

// TestRequiresBothWays: installing or enabling a kind is refused while a kind
// it requires is not installed and enabled, and disabling or removing the
// required kind is refused while a dependant is enabled.
func TestRequiresBothWays(t *testing.T) {
	t.Parallel()
	rig := requiresRig(t)
	gh := func() map[string]any {
		return map[string]any{"config": map[string]any{"workspace": "g"}, "secrets": map[string]any{"bot_token": "t"}}
	}

	// Install the dependant first: refused, nothing stored or audited.
	rec := rig.put(t, integBody(nil))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "requires") {
		t.Fatalf("install without the required kind = %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 0 || len(rig.store.audit) != 0 {
		t.Error("a refused install stored or audited something")
	}
	// The required kind installed but disabled does not satisfy it.
	if code := rig.putKind(t, "github", mergeEnabled(gh(), false)); code != http.StatusOK {
		t.Fatalf("install github disabled = %d", code)
	}
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("install while the required kind is disabled = %d", rec.Code)
	}
	// Enabled: the dependant installs.
	if code := rig.putKind(t, "github", gh()); code != http.StatusOK {
		t.Fatalf("enable github = %d", code)
	}
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusOK {
		t.Fatalf("install with the required kind enabled = %d %s", rec.Code, rec.Body)
	}
	// Disabling or removing the required kind while the dependant is enabled.
	if code := rig.putKind(t, "github", mergeEnabled(gh(), false)); code != http.StatusUnprocessableEntity {
		t.Errorf("disable a required kind = %d", code)
	}
	if code, body := rig.deleteKind(t, "github"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "slack") {
		t.Errorf("remove a required kind = %d %s", code, body)
	}
	if _, en := rig.enabled("github"); !en {
		t.Error("a refused change altered the required kind")
	}
	// Disable the dependant: the required kind can now be disabled; but then
	// enabling the dependant again is refused.
	if rec := rig.put(t, mergeEnabled(integBody(nil), false)); rec.Code != http.StatusOK {
		t.Fatalf("disable the dependant = %d %s", rec.Code, rec.Body)
	}
	if code := rig.putKind(t, "github", mergeEnabled(gh(), false)); code != http.StatusOK {
		t.Fatalf("disable the required kind with no enabled dependant = %d", code)
	}
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("enable a dependant while its requirement is disabled = %d", rec.Code)
	}
	// And a requirement removed with a merely disabled dependant installed.
	if code, _ := rig.deleteKind(t, "github"); code != http.StatusNoContent && code != http.StatusOK {
		t.Errorf("remove a required kind whose dependant is disabled = %d", code)
	}
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("enable a dependant whose requirement was removed = %d", rec.Code)
	}
}

// TestRequiresIsPerOrganization: another organization's installed kind does
// not satisfy a requirement.
func TestRequiresIsPerOrganization(t *testing.T) {
	t.Parallel()
	rig := requiresRig(t)
	other, _ := newUUID()
	rig.store.orgs[other] = "Other"
	// github enabled in the OTHER organization only.
	rig.store.rows[integKey(other, "github")] = rowOf(other, "github", true)
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("install satisfied by another organization's kind = %d", rec.Code)
	}
}

// TestRequiresDoesNotBlockUnrelatedSaves: saving an enabled dependant again does
// not re-check its requirements (they cannot have lapsed: removing the
// required kind was refused), so a config change is never blocked by them.
func TestRequiresDoesNotBlockUnrelatedSaves(t *testing.T) {
	t.Parallel()
	rig := requiresRig(t)
	rig.putKind(t, "github", map[string]any{"config": map[string]any{"workspace": "g"}, "secrets": map[string]any{"bot_token": "t"}})
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusOK {
		t.Fatalf("install = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.put(t, integBody(func(b map[string]any) { b["config"].(map[string]any)["workspace"] = "again" })); rec.Code != http.StatusOK {
		t.Errorf("an unchanged-state save = %d %s", rec.Code, rec.Body)
	}
}

func mergeEnabled(b map[string]any, enabled bool) map[string]any {
	b["enabled"] = enabled
	return b
}

// TestKindsReturnsLevelsSchemasAndRequires: the kinds route lists the levels a
// kind needs, each level's schema, what the kind requires and, for a kind with
// a global level, only whether the deployment's config is present and valid.
func TestKindsReturnsLevelsSchemasAndRequires(t *testing.T) {
	t.Parallel()
	rig := requiresRig(t)
	rig.fake.schemas = allLevelSchemas()
	reg := integrations.NewRegistry()
	if err := reg.Register(rig.fake); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&fakeIntegration{kind: integrations.KindGitHub}); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
	const privateKey = "fake-global-private-key-do-not-leak-0004"
	rig.api.WithGlobal(integrations.LoadGlobal(context.Background(), reg, func(k string) string {
		return map[string]string{
			"HUDDLE_INTEGRATION_SLACK_CONFIG":  `{"app_id":7}`,
			"HUDDLE_INTEGRATION_SLACK_SECRETS": `{"private_key":"` + privateKey + `"}`,
		}[k]
	}, func(string) ([]byte, error) { return nil, os.ErrNotExist }))

	rec := rig.do(t, http.MethodGet, OrganizationIntegrationKindsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("kinds = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), privateKey) || strings.Contains(rec.Body.String(), `"app_id":7`) {
		t.Errorf("the kinds route returned global config: %s", rec.Body)
	}
	var out IntegrationKindsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	by := map[string]IntegrationKind{}
	for _, k := range out.Body.Kinds {
		by[k.Kind] = k
	}
	sl := by["slack"]
	var levels []string
	for _, l := range sl.Levels {
		levels = append(levels, l.Level)
	}
	if strings.Join(levels, ",") != "global,org,project,user" {
		t.Errorf("slack levels = %v", levels)
	}
	if len(sl.Requires) != 1 || sl.Requires[0] != "github" {
		t.Errorf("slack requires = %v", sl.Requires)
	}
	if sl.Global == nil || !sl.Global.Present || !sl.Global.Valid {
		t.Errorf("slack global status = %+v", sl.Global)
	}
	if len(sl.Levels) != 4 {
		t.Fatalf("slack has %d levels", len(sl.Levels))
	}
	pr, _ := sl.Levels[2].Schema["properties"].(map[string]any)
	if key, _ := pr["api_key"].(map[string]any); key["writeOnly"] != true || sl.Levels[2].Level != "project" {
		t.Errorf("project schema lost its secret marker: %v", sl.Levels[2].Schema)
	}
	gh := by["github"]
	if len(gh.Levels) != 1 || gh.Levels[0].Level != "org" || gh.Global != nil || len(gh.Requires) != 0 {
		t.Errorf("github = %+v", gh)
	}
}

// TestGlobalConfigStatusOnly: a kind whose global config is missing or invalid
// says so, without a value.
func TestGlobalConfigStatusOnly(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		env            map[string]string
		present, valid bool
	}{
		"absent":  {map[string]string{}, false, false},
		"invalid": {map[string]string{"HUDDLE_INTEGRATION_SLACK_CONFIG": `{"app_id":"nope"}`}, true, false},
	} {
		rig := newIntegRig(t)
		rig.fake.schemas = allLevelSchemas()
		reg := integrations.NewRegistry()
		if err := reg.Register(rig.fake); err != nil {
			t.Fatal(err)
		}
		rig.api.reg = reg
		rig.api.WithGlobal(integrations.LoadGlobal(context.Background(), reg, func(k string) string { return tc.env[k] }, func(string) ([]byte, error) { return nil, os.ErrNotExist }))
		var out IntegrationKindsOutput
		rec := rig.do(t, http.MethodGet, OrganizationIntegrationKindsPath, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil || len(out.Body.Kinds) != 1 {
			t.Fatalf("%s: %v %s", name, err, rec.Body)
		}
		g := out.Body.Kinds[0].Global
		if g == nil || g.Present != tc.present || g.Valid != tc.valid {
			t.Errorf("%s: global = %+v", name, g)
		}
	}
}

// Project level.

func (rig *linkRig) configPath(project, kind string) string {
	return pathOf(strings.Replace(ProjectIntegrationConfigPath, "{kind}", kind, 1), project)
}

func (rig *linkRig) putConfig(project, kind string, body map[string]any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	return rig.do(http.MethodPut, rig.configPath(project, kind), string(b))
}

func projectBody(mod func(c, s map[string]any)) map[string]any {
	c := map[string]any{"channel_prefix": "eng-", "retries": 3}
	s := map[string]any{"api_key": projectKey}
	if mod != nil {
		mod(c, s)
	}
	return map[string]any{"config": c, "secrets": s}
}

func TestProjectConfigSaveReadAndSecrets(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	// Nothing saved: configured false, empty.
	rec := rig.do(http.MethodGet, rig.configPath(rig.project, "slack"), "")
	var got ProjectIntegrationConfig
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Configured || len(got.Config) != 0 || len(got.SecretsSet) != 0 {
		t.Fatalf("empty get = %d %s", rec.Code, rec.Body)
	}
	rec = rig.putConfig(rig.project, "slack", projectBody(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !got.Configured || got.Config["channel_prefix"] != "eng-" || strings.Join(got.SecretsSet, ",") != "api_key" {
		t.Fatalf("put answer = %+v %v", got, err)
	}
	// No answer, list or log line carries the secret.
	list := rig.do(http.MethodGet, pathOf(ProjectIntegrationsPath, rig.project), "").Body.String()
	read := rig.do(http.MethodGet, rig.configPath(rig.project, "slack"), "").Body.String()
	for _, s := range []string{rec.Body.String(), list, read, rig.logs.String()} {
		if strings.Contains(s, projectKey) {
			t.Errorf("a secret leaked: %s", s)
		}
	}
	if !strings.Contains(list, `"configurable":[`) || !strings.Contains(list, `"secrets_set":["api_key"]`) {
		t.Errorf("the list does not show the project level: %s", list)
	}
	// Sealed as one box under the PROJECT domain, bound to the row.
	if len(rig.store.configs) != 1 {
		t.Fatalf("%d rows", len(rig.store.configs))
	}
	row := rig.store.configs[0]
	if strings.Contains(string(row.SecretsCiphertext), projectKey) || strings.Contains(string(row.Config), projectKey) {
		t.Error("the secret is stored in the clear")
	}
	if _, err := rig.box.Open(row.SecretsCiphertext, projectIntegrationAAD(row.ID, projectIntegrationColSecrets)); err != nil {
		t.Errorf("the box does not open under its own row: %v", err)
	}
	for name, aad := range map[string][]byte{
		"org domain, same id":  integrationAAD(row.ID, integrationColSecrets),
		"user domain, same id": userIntegrationAAD(row.ID, userIntegrationColConfigSecrets),
		"another column":       projectIntegrationAAD(row.ID, "config"),
	} {
		if _, err := rig.box.Open(row.SecretsCiphertext, aad); err == nil {
			t.Errorf("the project box opened under %s", name)
		}
	}
	// A save that leaves the secret out keeps it; one that gives it replaces it.
	rig.putConfig(rig.project, "slack", map[string]any{"config": map[string]any{"channel_prefix": "ops-"}})
	row = rig.store.configs[0]
	if m, err := openMap(rig.box, projectIntegrationAAD(row.ID, projectIntegrationColSecrets), row.SecretsCiphertext); err != nil || m["api_key"] != projectKey {
		t.Errorf("secret after a keep = %v %v", m, err)
	}
	if string(row.Config) != `{"channel_prefix": "ops-"}` && !strings.Contains(string(row.Config), "ops-") {
		t.Errorf("config not replaced: %s", row.Config)
	}
	rig.putConfig(rig.project, "slack", map[string]any{"config": map[string]any{"channel_prefix": "ops-"}, "secrets": map[string]any{"api_key": "replacement"}})
	if m, _ := openMap(rig.box, projectIntegrationAAD(row.ID, projectIntegrationColSecrets), rig.store.configs[0].SecretsCiphertext); m["api_key"] != "replacement" {
		t.Errorf("secret after a replace = %v", m)
	}
	if len(rig.store.configs) != 1 {
		t.Error("a second save made a second row")
	}
	// Audit rows name the kind and the project, never a value.
	if len(rig.store.audit) != 3 {
		t.Fatalf("%d audit rows", len(rig.store.audit))
	}
	for _, e := range rig.store.audit {
		if e.Kind != "integration" || e.Action != "set" || !strings.Contains(e.Subject, rig.project) || strings.Contains(e.Subject, projectKey) {
			t.Errorf("audit = %+v", e)
		}
	}
}

func TestProjectConfigIsValidatedAgainstItsSchema(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	for name, tc := range map[string]struct {
		body map[string]any
		code int
	}{
		"string too long":     {projectBody(func(c, _ map[string]any) { c["channel_prefix"] = "much-too-long-a-prefix" }), 422},
		"integer too big":     {projectBody(func(c, _ map[string]any) { c["retries"] = 6 }), 422},
		"enum":                {projectBody(func(c, _ map[string]any) { c["mode"] = "reckless" }), 422},
		"required secret":     {projectBody(func(_, s map[string]any) { delete(s, "api_key") }), 422},
		"required public":     {projectBody(func(c, _ map[string]any) { delete(c, "channel_prefix") }), 422},
		"server-set property": {projectBody(func(c, _ map[string]any) { c["installation_ref"] = "x" }), 422},
		"unknown property":    {projectBody(func(c, _ map[string]any) { c["nope"] = "x" }), 422},
		"secret in config":    {projectBody(func(c, _ map[string]any) { c["api_key"] = "x" }), 422},
		"public in secrets":   {projectBody(func(_, s map[string]any) { s["channel_prefix"] = "x" }), 422},
		"org-only property":   {projectBody(func(c, _ map[string]any) { c["workspace"] = "x" }), 422},
	} {
		rec := rig.putConfig(rig.project, "slack", tc.body)
		if rec.Code != tc.code {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), projectKey) {
			t.Errorf("%s: the refusal carries the secret", name)
		}
	}
	if len(rig.store.configs) != 0 || len(rig.store.audit) != 0 {
		t.Error("a refused save stored or audited something")
	}
	// The kind's own project-level rule runs, with the level, and its message
	// loses the secret.
	rig.linker.failWith = "rejected " + projectKey
	rec := rig.putConfig(rig.project, "slack", projectBody(nil))
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), projectKey) || !strings.Contains(rec.Body.String(), "rejected") {
		t.Errorf("own Validate = %d %s", rec.Code, rec.Body)
	}
	if n := len(rig.linker.validatedLevels); n == 0 || rig.linker.validatedLevels[n-1] != integrations.LevelProject {
		t.Errorf("Validate saw levels %v", rig.linker.validatedLevels)
	}
}

func TestProjectConfigServerSetIsKept(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rig.putConfig(rig.project, "slack", projectBody(nil))
	row := rig.store.configs[0]
	row.Config = []byte(`{"channel_prefix":"eng-","installation_ref":"inst-1"}`)
	rig.store.configs[0] = row
	if rec := rig.putConfig(rig.project, "slack", projectBody(func(c, _ map[string]any) { c["channel_prefix"] = "new-" })); rec.Code != http.StatusOK {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(string(rig.store.configs[0].Config), `"installation_ref":"inst-1"`) {
		t.Errorf("the server-set property was lost: %s", rig.store.configs[0].Config)
	}
}

func TestProjectConfigPermissionsAndScope(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rig.putConfig(rig.project, "slack", projectBody(nil))
	rig.bind(t, roles.Contributor, rig.project)
	if rec := rig.do(http.MethodGet, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusOK {
		t.Errorf("a member reads = %d", rec.Code)
	}
	if rec := rig.putConfig(rig.project, "slack", projectBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("a member saves = %d", rec.Code)
	}
	if rec := rig.do(http.MethodDelete, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusForbidden {
		t.Errorf("a member removes = %d", rec.Code)
	}
	rig.bind(t, roles.ProjectManager, rig.project)
	// The other organization has installed nothing.
	if _, err := rig.enforcer.AddGroupingPolicy(testSub, roles.ProjectManager, rig.other); err != nil {
		t.Fatal(err)
	}
	if rec := rig.putConfig(rig.other, "slack", projectBody(nil)); rec.Code != http.StatusNotFound {
		t.Errorf("a project whose organization has not installed the kind = %d %s", rec.Code, rec.Body)
	}
	// A kind that does not list the project level.
	if rec := rig.putConfig(rig.project, "email", projectBody(nil)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "project-level") {
		t.Errorf("a kind without a project level = %d %s", rec.Code, rec.Body)
	}
	// A disabled integration.
	rig.install(t, rig.orgA, "slack", false)
	if rec := rig.putConfig(rig.project, "slack", projectBody(nil)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a disabled integration = %d", rec.Code)
	}
	if rec := rig.do(http.MethodGet, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("reading the config of a disabled integration = %d", rec.Code)
	}
	if got := rig.list(t, rig.project); len(got.Body.Configurable) != 0 {
		t.Errorf("a disabled integration is configurable: %+v", got.Body.Configurable)
	}
}

func TestProjectConfigDelete(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	if rec := rig.do(http.MethodDelete, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusNotFound {
		t.Errorf("remove with none = %d", rec.Code)
	}
	rig.putConfig(rig.project, "slack", projectBody(nil))
	if rec := rig.do(http.MethodDelete, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.configs) != 0 {
		t.Error("the row survived")
	}
	last := rig.store.audit[len(rig.store.audit)-1]
	if last.Action != "delete" || last.Kind != "integration" {
		t.Errorf("audit = %+v", last)
	}
	// A failed audit rolls the removal back.
	rig.putConfig(rig.project, "slack", projectBody(nil))
	rig.store.failAudit = true
	if rec := rig.do(http.MethodDelete, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("remove with a failing audit = %d", rec.Code)
	}
	if len(rig.store.configs) != 1 {
		t.Error("a removal survived its failed audit")
	}
}

func rowOf(org pgtype.UUID, kind string, enabled bool) sqlc.OrganizationIntegration {
	id, _ := newUUID()
	return sqlc.OrganizationIntegration{ID: id, OrganizationID: org, Kind: kind, Enabled: enabled, Config: []byte(`{}`), SecretsVersion: 1, UpdatedBy: "u"}
}

// withOrgSchema registers the rig's fake afresh with an org-level schema.
func (rig *integRig) withOrgSchema(t *testing.T, schema string) {
	t.Helper()
	rig.fake.schemas = map[integrations.Level]string{integrations.LevelOrg: schema}
	reg := integrations.NewRegistry()
	if err := reg.Register(rig.fake); err != nil {
		t.Fatal(err)
	}
	rig.api.reg = reg
}

// TestRefusalNeverEchoesAStoredSecret: a kept secret is part of the document
// that is validated, so a schema that has since tightened must not echo it in
// its 422 or the log, whatever characters it holds (quote, backslash, a
// Go-escaped separator) and whatever the validator would quote.
func TestRefusalNeverEchoesAStoredSecret(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	secret := "zq'x\"y\\w kv"
	if rec := rig.put(t, integBody(func(b map[string]any) { b["secrets"] = map[string]any{"bot_token": secret} })); rec.Code != http.StatusOK {
		t.Fatalf("store the secret = %d %s", rec.Code, rec.Body)
	}
	// The schema now demands lower-case letters only, which the stored value breaks.
	rig.withOrgSchema(t, strings.Replace(orgFakeSchema, `"bot_token":{"type":"string","writeOnly":true}`, `"bot_token":{"type":"string","writeOnly":true,"pattern":"^[a-z]+$"}`, 1))
	// A save that never sends it: the stored one is kept and fails.
	rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "acme"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "/bot_token: pattern") {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	for _, s := range []string{rec.Body.String(), rig.logs.String()} {
		for _, leak := range []string{"zq", "kv", "\\u2028", " ", "x\\\"y", "x\"y", "y\\\\w", "'x"} {
			if strings.Contains(s, leak) {
				t.Errorf("a stored secret leaked as %q: %s", leak, s)
			}
		}
	}
}

// TestStoredSecretNoLongerDeclaredIsDropped: a save keeps only the secrets the
// schema declares now; one it stopped declaring is not carried forward.
func TestStoredSecretNoLongerDeclaredIsDropped(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	if m, _ := rig.api.openSecrets(rig.row()); m["signing_secret"] != fakeSecret {
		t.Fatalf("setup: %v", m)
	}
	rig.withOrgSchema(t, `{"type":"object","required":["workspace","bot_token"],"properties":{"workspace":{"type":"string"},"bot_token":{"type":"string","writeOnly":true}}}`)
	if rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "acme"}}); rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	m, err := rig.api.openSecrets(rig.row())
	if err != nil || len(m) != 1 || m["bot_token"] != fakeToken {
		t.Errorf("stored secrets after the schema dropped one = %v, %v", m, err)
	}
}

// TestProjectListSurvivesAnUnreadableBox: one project config whose secrets box
// does not open (a rotated key) is reported on its row and does not fail the
// list; reading that config on its own still fails loudly.
func TestProjectListSurvivesAnUnreadableBox(t *testing.T) {
	t.Parallel()
	rig := newLinkRig(t)
	rig.putConfig(rig.project, "slack", projectBody(nil))
	rig.store.configs[0].SecretsCiphertext = []byte("not a box")
	got := rig.list(t, rig.project)
	if len(got.Body.Configurable) != 1 {
		t.Fatalf("configurable = %+v", got.Body.Configurable)
	}
	c := got.Body.Configurable[0]
	if !c.SecretsError || len(c.SecretsSet) != 0 || !c.Configured || c.Config["channel_prefix"] != "eng-" {
		t.Errorf("row = %+v", c)
	}
	if rec := rig.do(http.MethodGet, rig.configPath(rig.project, "slack"), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("reading the broken config = %d", rec.Code)
	}
}
