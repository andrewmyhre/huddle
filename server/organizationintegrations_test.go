package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

func TestOrganizationIntegrationsNothingInstalled(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	if code, _, body := rig.get(t); code != http.StatusNotFound {
		t.Errorf("get with none = %d %s", code, body)
	}
	rec := rig.do(t, http.MethodGet, OrganizationIntegrationsPath, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"integrations":[]`) {
		t.Errorf("list with none = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodDelete, OrganizationIntegrationPath, ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete with none = %d", rec.Code)
	}
}

// TestOrganizationIntegrationSecretsAreWriteOnly: no answer, log line or audit
// row carries a secret, the stored box is sealed, and secrets_set names them.
func TestOrganizationIntegrationSecretsAreWriteOnly(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rec := rig.put(t, integBody(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("put = %d: %s", rec.Code, rec.Body)
	}
	_, got, getBody := rig.get(t)
	list := rig.do(t, http.MethodGet, OrganizationIntegrationsPath, "").Body.String()
	for _, s := range []string{rec.Body.String(), getBody, list, rig.logs.String()} {
		for _, secret := range []string{fakeToken, fakeSecret} {
			if strings.Contains(s, secret) {
				t.Errorf("a secret is in an answer or the log: %s", s)
			}
		}
	}
	if strings.Join(got.SecretsSet, ",") != "bot_token,signing_secret" || got.Config["workspace"] != "acme" || !got.Enabled {
		t.Errorf("answer = %+v", got)
	}
	ct := string(rig.row().SecretsCiphertext)
	if ct == "" || strings.Contains(ct, fakeToken) || strings.Contains(ct, "bot_token") {
		t.Error("the secrets are not sealed as one box")
	}
	for _, e := range rig.store.audit {
		if strings.Contains(e.Subject+e.Kind+e.Action+e.Actor, fakeToken) {
			t.Errorf("audit row carries a secret: %+v", e)
		}
	}
}

// TestOrganizationIntegrationOmittedSecretIsKept: a PUT that leaves a secret
// out keeps the stored value (the box still opens to it), a PUT that gives one
// replaces only that one, and a required secret with none stored is 422.
func TestOrganizationIntegrationOmittedSecretIsKept(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	if rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "acme2"}}); rec.Code != http.StatusOK {
		t.Fatalf("put without secrets = %d: %s", rec.Code, rec.Body)
	}
	m, err := rig.api.openSecrets(rig.row())
	if err != nil || m["bot_token"] != fakeToken || m["signing_secret"] != fakeSecret {
		t.Fatalf("stored secrets after a keep = %v, %v", m, err)
	}
	if _, got, _ := rig.get(t); got.Config["workspace"] != "acme2" {
		t.Errorf("config not replaced: %+v", got.Config)
	}
	if last := rig.fake.validated[len(rig.fake.validated)-1]; last.Secrets["bot_token"] != fakeToken {
		t.Errorf("Validate saw %v, want the kept secret too", last.Secrets)
	}
	rig.put(t, map[string]any{"config": map[string]any{"workspace": "acme2"}, "secrets": map[string]any{"bot_token": "new-token"}})
	m, _ = rig.api.openSecrets(rig.row())
	if m["bot_token"] != "new-token" || m["signing_secret"] != fakeSecret {
		t.Errorf("after replacing one = %v", m)
	}
	// Nothing stored and a required secret left out.
	fresh := newIntegRig(t)
	rec := fresh.put(t, map[string]any{"config": map[string]any{"workspace": "acme"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "bot_token") {
		t.Errorf("put with no required secret = %d %s", rec.Code, rec.Body)
	}
	if len(fresh.store.rows) != 0 {
		t.Error("a refused put stored a row")
	}
}

// TestOrganizationIntegrationSealingIsBound: the box opens only under its own
// integration's AAD, so a ciphertext moved to another integration's row does
// not open, and one handled as another column does not either.
func TestOrganizationIntegrationSealingIsBound(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	row := rig.row()
	if m, err := rig.api.openSecrets(row); err != nil || m["bot_token"] != fakeToken {
		t.Fatalf("open = %v, %v", m, err)
	}
	other, _ := newUUID()
	moved := row
	moved.ID = other
	if _, err := rig.api.openSecrets(moved); err == nil {
		t.Error("a ciphertext opened under another integration's id")
	}
	if _, err := rig.api.box.Open(row.SecretsCiphertext, integrationAAD(row.ID, "config")); err == nil {
		t.Error("a ciphertext opened under another column")
	}
	// Moved in the store: a second row carrying the first's box is unreadable.
	other2 := rig.row()
	other2.Kind, other2.ID = integrations.KindGitHub, other
	rig.store.rows[integKey(rig.orgID, integrations.KindGitHub)] = other2
	if rec := rig.do(t, http.MethodGet, OrganizationIntegrationsPath, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("list with a transplanted box = %d", rec.Code)
	}
}

func TestOrganizationIntegrationPermissions(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	rig.grant(integRead)
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("put with Read only = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, OrganizationIntegrationPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("delete with Read only = %d", rec.Code)
	}
	rig.grant(integPatch, integDelete)
	if code, _, _ := rig.get(t); code != http.StatusForbidden {
		t.Errorf("get without Read = %d", code)
	}
	if rec := rig.do(t, http.MethodGet, OrganizationIntegrationsPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("list without Read = %d", rec.Code)
	}
	if len(rig.store.rows) != 1 || len(rig.store.audit) != 1 {
		t.Error("a refused request changed or audited something")
	}
}

func TestOrganizationIntegrationAudit(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	rig.put(t, integBody(nil))
	if rec := rig.do(t, http.MethodDelete, OrganizationIntegrationPath, ""); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 0 {
		t.Error("delete left the row")
	}
	want := []string{"set", "set", "delete"}
	if len(rig.store.audit) != len(want) {
		t.Fatalf("%d audit rows, want %d", len(rig.store.audit), len(want))
	}
	for i, w := range want {
		e := rig.store.audit[i]
		if e.Kind != "integration" || e.Action != w || e.Subject != "slack" || e.Actor != testSub {
			t.Errorf("audit[%d] = %+v", i, e)
		}
	}
	// A failed audit write rolls the change back, for a save and a removal.
	rig.put(t, integBody(nil))
	rig.store.failAudit = true
	if rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "changed"}}); rec.Code != http.StatusInternalServerError {
		t.Errorf("put with a failing audit = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, OrganizationIntegrationPath, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("delete with a failing audit = %d", rec.Code)
	}
	if _, got, _ := rig.get(t); got.Config["workspace"] != "acme" {
		t.Errorf("a change or removal survived its failed audit: %+v", got)
	}
}

// TestOrganizationIntegrationServerSetFieldsAreNotTyped: no request sets a
// field the server owns (ADR 0004 G1), whether the integration declares it or
// the core reserves it, and a save keeps the stored value.
func TestOrganizationIntegrationServerSetFieldsAreNotTyped(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	for _, name := range []string{"team_id", "app_ref", "installation_id"} {
		rec := rig.put(t, integBody(func(b map[string]any) { b["config"].(map[string]any)[name] = "T0001" }))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("put with config.%s = %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(rig.store.rows) != 0 {
		t.Error("a refused put stored a row")
	}
	// The server binds one (as the later setup callback will); a save keeps it.
	rig.put(t, integBody(nil))
	k := integKey(rig.orgID, integrations.KindSlack)
	r := rig.store.rows[k]
	r.Config = []byte(`{"workspace":"acme","team_id":"T0001","app_ref":"A9"}`)
	rig.store.rows[k] = r
	if rec := rig.put(t, map[string]any{"config": map[string]any{"workspace": "acme3"}}); rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body)
	}
	_, got, _ := rig.get(t)
	if got.Config["team_id"] != "T0001" || got.Config["app_ref"] != "A9" || got.Config["workspace"] != "acme3" {
		t.Errorf("config after a save = %+v", got.Config)
	}
}

// TestOrganizationIntegrationReservedIdsNeedNoDeclaration: a github
// integration that declares no installation_id field at all still cannot have
// one typed, and a save keeps the one the server stored.
func TestOrganizationIntegrationReservedIdsNeedNoDeclaration(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	if err := rig.api.reg.Register(&fakeIntegration{kind: integrations.KindGitHub}); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/orgs/" + rig.org + "/integrations/github"
	good := `{"config":{"workspace":"w"},"secrets":{"bot_token":"t"}}`
	rec := rig.do(t, http.MethodPut, path, `{"config":{"workspace":"w","installation_id":"42"},"secrets":{"bot_token":"t"}}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "set by the server") {
		t.Fatalf("typed installation_id = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodPut, path, good); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	k := integKey(rig.orgID, integrations.KindGitHub)
	r := rig.store.rows[k]
	r.Config = []byte(`{"workspace":"w","installation_id":"42"}`)
	rig.store.rows[k] = r
	rec = rig.do(t, http.MethodPut, path, good)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"installation_id":"42"`) {
		t.Errorf("a save dropped the server's installation id: %d %s", rec.Code, rec.Body)
	}
}

// leakMark is a submitted value no response may echo.
const leakMark = "leakmark7q2"

func TestOrganizationIntegrationValidation(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	for name, mod := range map[string]func(map[string]any){
		"unknown config field":   func(b map[string]any) { b["config"].(map[string]any)["nope"] = leakMark },
		"secret in config":       func(b map[string]any) { b["config"].(map[string]any)["bot_token"] = leakMark },
		"unknown secret":         func(b map[string]any) { b["secrets"].(map[string]any)["nope"] = leakMark },
		"public field as secret": func(b map[string]any) { b["secrets"].(map[string]any)["workspace"] = leakMark },
		"control character":      func(b map[string]any) { b["secrets"].(map[string]any)["bot_token"] = leakMark + "\x00b" },
		"missing required":       func(b map[string]any) { delete(b["config"].(map[string]any), "workspace") },
	} {
		// Every refused value carries leakMark: a 422 must name the field and
		// never echo what was sent, since that may be a secret.
		rec := rig.put(t, integBody(mod))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s", name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), leakMark) {
			t.Errorf("%s echoed the submitted value: %s", name, rec.Body)
		}
	}
	// The kind's own Validate runs, and its message never carries a secret.
	rig.fake.failWith = "token " + fakeToken + " was refused"
	rec := rig.put(t, integBody(nil))
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), fakeToken) || !strings.Contains(rec.Body.String(), "was refused") {
		t.Errorf("put with a failing Validate = %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 0 {
		t.Error("a refused put stored a row")
	}
	// A kind nobody registered is 404, not a row.
	rec = rig.do(t, http.MethodPut, "/api/v1/orgs/"+rig.org+"/integrations/github", `{"config":{}}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("put of an unregistered kind = %d", rec.Code)
	}
}

func TestOrganizationIntegrationEnabledDefaultsTrue(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.put(t, integBody(nil))
	if _, got, _ := rig.get(t); !got.Enabled {
		t.Error("enabled is not true by default")
	}
	rig.put(t, integBody(func(b map[string]any) { b["enabled"] = false }))
	if _, got, _ := rig.get(t); got.Enabled {
		t.Error("enabled false was not kept")
	}
}

// TestOrganizationIntegrationConflictIs409: a unique violation from the store
// (a GitHub installation or Slack team another organization holds) is 409 and
// writes no audit row.
func TestOrganizationIntegrationConflictIs409(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rig.store.upsertErr = errUnique
	rec := rig.put(t, integBody(nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("put on a unique violation = %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.audit) != 0 || len(rig.store.rows) != 0 {
		t.Error("a conflicting put audited or stored something")
	}
}

func TestOrganizationIntegrationUnknownOrganization(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	delete(rig.store.orgs, rig.orgID)
	if rec := rig.put(t, integBody(nil)); rec.Code != http.StatusNotFound {
		t.Errorf("put in an unknown organization = %d %s", rec.Code, rec.Body)
	}
}

// TestOrganizationIntegrationKinds: the kinds route lists what is registered
// with each field's schema, marking secret and server-set fields (also the
// ones the core reserves whatever the integration declares), needs Read, and
// does not shadow the per-kind route.
func TestOrganizationIntegrationKinds(t *testing.T) {
	t.Parallel()
	rig := newIntegRig(t)
	rec := rig.do(t, http.MethodGet, OrganizationIntegrationKindsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("kinds = %d: %s", rec.Code, rec.Body)
	}
	var out IntegrationKindsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	if len(out.Body.Kinds) != 1 || out.Body.Kinds[0].Kind != "slack" || out.Body.Kinds[0].Name != "Fake" || out.Body.Kinds[0].Linkable || out.Body.Kinds[0].AuthModel != "keys" {
		t.Fatalf("kinds = %+v", out.Body.Kinds)
	}
	k := out.Body.Kinds[0]
	if len(k.Levels) != 1 || k.Levels[0].Level != "org" || len(k.Requires) != 0 || k.Global != nil {
		t.Fatalf("levels = %+v requires = %v global = %v", k.Levels, k.Requires, k.Global)
	}
	props, _ := k.Levels[0].Schema["properties"].(map[string]any)
	for name, flag := range map[string]string{"bot_token": "writeOnly", "signing_secret": "writeOnly", "team_id": "readOnly", "app_ref": "readOnly"} {
		p, _ := props[name].(map[string]any)
		if p[flag] != true {
			t.Errorf("%s is not marked %s in the schema the route returns: %v", name, flag, p)
		}
	}
	if p, _ := props["workspace"].(map[string]any); p["writeOnly"] != nil || p["readOnly"] != nil {
		t.Errorf("workspace is marked: %v", p)
	}
	// A field the core reserves is server-set even when the schema says not.
	sc, _ := rig.api.reg.Schema(integrations.KindSlack, integrations.LevelOrg)
	if !serverSetIn(integrations.KindSlack, sc, "team_id") || !serverSetIn(integrations.KindGitHub, sc, "installation_id") || serverSetIn(integrations.KindSlack, sc, "workspace") {
		t.Error("server-set classification is wrong")
	}
	// The static segment does not take the per-kind route's place.
	if code, _, _ := rig.get(t); code != http.StatusNotFound {
		t.Errorf("get slack with none installed = %d", code)
	}
	rig.grant(integPatch)
	if rec := rig.do(t, http.MethodGet, OrganizationIntegrationKindsPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("kinds without Read = %d", rec.Code)
	}
}
