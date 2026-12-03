package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
)

// The organization default's routes over the real test Postgres and the real
// guard (IMM-2730): GET and PUT /api/v1/orgs/{orgID}/provider-default.

func orgDefaultPath(org string) string { return OrganizationsPath + "/" + org + "/provider-default" }

type orgDefaultBody struct {
	ProviderID *string `json:"provider_id"`
	Model      *string `json:"model"`
	// InstallDefault is the install's, beside the organization's (IMM-2789).
	InstallDefault orgDefaultBodyInstall `json:"install_default"`
}

type orgDefaultBodyInstall struct {
	ProviderID *string `json:"provider_id"`
	Model      *string `json:"model"`
}

func (rig *orgProviderRig) readDefault(t *testing.T, sub, org string) orgDefaultBody {
	t.Helper()
	rec := rig.as(t, sub, http.MethodGet, orgDefaultPath(org), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET default in %s = %d %s", org, rec.Code, rec.Body)
	}
	var b orgDefaultBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func (rig *orgProviderRig) newProvider(t *testing.T, sub, org, name, allowed string) string {
	t.Helper()
	rec := rig.as(t, sub, http.MethodPost, orgProviders(org), `{"name":"`+name+`","kind":"deepseek","allowed_models":`+allowed+`}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s = %d %s", name, rec.Code, rec.Body)
	}
	return decodeProvider(t, rec).ID
}

// TestOrganizationDefaultRoutes: a Provider Manager of the organization sets
// the pair with one of its own providers, or one of the install's, reads it
// back by id and by slug, and clears it. A half pair, a model the provider
// does not allow, another organization's provider and one that does not
// exist are 422 and leave the stored default as it was.
func TestOrganizationDefaultRoutes(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	own := rig.newProvider(t, pmSubManagerA, rigOrgA, "own", `["m1","m2"]`)
	foreign := rig.newProvider(t, pmSubManagerB, rigOrgB, "theirs", `["m1"]`)
	instIn := &InstallCreateProviderInput{}
	instIn.Body.Name, instIn.Body.Kind = "inst", KindDeepSeek
	models := []string{"i1"}
	instIn.Body.AllowedModels = &models
	inst, err := rig.api.InstallCreate(context.Background(), instIn)
	if err != nil {
		t.Fatal(err)
	}
	put := func(sub, org, body string) int {
		t.Helper()
		return rig.as(t, sub, http.MethodPut, orgDefaultPath(org), body).Code
	}
	if d := rig.readDefault(t, pmSubManagerA, rigOrgA); d.ProviderID != nil || d.Model != nil {
		t.Errorf("default before any set = %+v, want both null", d)
	}

	if code := put(pmSubManagerA, rigOrgA, `{"provider_id":"`+own+`","model":"m2"}`); code != http.StatusOK {
		t.Fatalf("set own = %d", code)
	}
	for _, ref := range []string{rigOrgA, "acme"} {
		if d := rig.readDefault(t, pmSubManagerA, ref); d.ProviderID == nil || *d.ProviderID != own || d.Model == nil || *d.Model != "m2" {
			t.Errorf("default by %s = %+v, want %s m2", ref, d, own)
		}
	}
	// B's default is its own and untouched.
	if d := rig.readDefault(t, pmSubManagerB, rigOrgB); d.Model != nil {
		t.Errorf("B's default = %+v, want none", d)
	}

	for name, body := range map[string]string{
		"provider without model":       `{"provider_id":"` + own + `"}`,
		"model without provider":       `{"model":"m1"}`,
		"blank model":                  `{"provider_id":"` + own + `","model":"  "}`,
		"model the provider refuses":   `{"provider_id":"` + own + `","model":"nope"}`,
		"another organization's":       `{"provider_id":"` + foreign + `","model":"m1"}`,
		"a provider that is not there": `{"provider_id":"e9999999-9999-4999-8999-999999999999","model":"m1"}`,
		"not a uuid":                   `{"provider_id":"x","model":"m1"}`,
	} {
		rec := rig.as(t, pmSubManagerA, http.MethodPut, orgDefaultPath(rigOrgA), body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: PUT = %d %s, want 422", name, rec.Code, rec.Body)
		}
		if d := rig.readDefault(t, pmSubManagerA, rigOrgA); d.ProviderID == nil || *d.ProviderID != own || *d.Model != "m2" {
			t.Errorf("%s changed the stored default to %+v", name, d)
		}
	}
	// The refusal of another organization's provider says nothing about it.
	rec := rig.as(t, pmSubManagerA, http.MethodPut, orgDefaultPath(rigOrgA), `{"provider_id":"`+foreign+`","model":"m1"}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "names no provider of this organization or of the install") || strings.Contains(rec.Body.String(), "theirs") {
		t.Errorf("another organization's provider = %d %s, want the plain 422", rec.Code, rec.Body)
	}

	// The install's provider is in scope, and its organization is derived.
	if code := put(pmSubManagerA, rigOrgA, `{"provider_id":"`+inst.Body.ID+`","model":"i1"}`); code != http.StatusOK {
		t.Fatalf("set install provider = %d", code)
	}
	var orgOfProvider string
	if err := rig.pool.QueryRow(context.Background(), `SELECT provider_organization_id::text FROM organization_settings WHERE organization_id = $1`, rigOrgA).Scan(&orgOfProvider); err != nil || orgOfProvider != db.InstallOrganizationID {
		t.Errorf("provider_organization_id = %q, %v, want the install's", orgOfProvider, err)
	}
	if code := put(pmSubManagerA, rigOrgA, `{"provider_id":"`+inst.Body.ID+`","model":"nope"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("a model the install provider refuses = %d, want 422", code)
	}

	// Deleting the provider keeps the model and shows no provider.
	if code := rig.as(t, pmSubManagerA, http.MethodPut, orgDefaultPath(rigOrgA), `{"provider_id":"`+own+`","model":"m1"}`).Code; code != http.StatusOK {
		t.Fatalf("set own again = %d", code)
	}
	if rec := rig.as(t, pmSubManagerA, http.MethodDelete, orgProviders(rigOrgA)+"/"+own, ""); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("delete provider = %d %s", rec.Code, rec.Body)
	}
	if d := rig.readDefault(t, pmSubManagerA, rigOrgA); d.ProviderID != nil || d.Model == nil || *d.Model != "m1" {
		t.Errorf("default after its provider was deleted = %+v, want provider null and model m1", d)
	}

	// Clear.
	if code := put(pmSubManagerA, rigOrgA, `{"provider_id":null,"model":null}`); code != http.StatusOK {
		t.Fatalf("clear = %d", code)
	}
	if d := rig.readDefault(t, pmSubManagerA, rigOrgA); d.ProviderID != nil || d.Model != nil {
		t.Errorf("default after clear = %+v, want none", d)
	}
}

// TestOrganizationDefaultPermissions: setting needs Providers: Patch in the
// organization (a Provider Manager and an Owner hold it), reading needs
// Providers: Read (an Organization Manager holds it). Another organization's
// manager and a caller bound nowhere here get 403, and the install
// organization is 404.
func TestOrganizationDefaultPermissions(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	own := rig.newProvider(t, pmSubManagerA, rigOrgA, "own", `["m1"]`)
	body := `{"provider_id":"` + own + `","model":"m1"}`
	for _, tc := range []struct {
		name, sub, method, org string
		want                   int
	}{
		{"owner sets", pmSubOwnerA, http.MethodPut, rigOrgA, http.StatusOK},
		{"manager of B sets in A", pmSubManagerB, http.MethodPut, rigOrgA, http.StatusForbidden},
		{"manager of B reads A", pmSubManagerB, http.MethodGet, rigOrgA, http.StatusForbidden},
		{"organization manager reads", pmSubOrgMgrA, http.MethodGet, rigOrgA, http.StatusOK},
		{"organization manager sets", pmSubOrgMgrA, http.MethodPut, rigOrgA, http.StatusForbidden},
		{"install organization reads", pmSubManagerA, http.MethodGet, db.InstallOrganizationID, http.StatusNotFound},
		{"install organization sets", pmSubManagerA, http.MethodPut, db.InstallOrganizationID, http.StatusNotFound},
	} {
		b := ""
		if tc.method == http.MethodPut {
			b = body
		}
		if rec := rig.as(t, tc.sub, tc.method, orgDefaultPath(tc.org), b); rec.Code != tc.want {
			t.Errorf("%s: %s = %d %s, want %d", tc.name, tc.method, rec.Code, rec.Body, tc.want)
		}
	}
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM organization_settings WHERE organization_id <> $1`, rigOrgA).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d settings rows for other organizations, %v, want 0", n, err)
	}
}

// TestOrganizationDefaultCarriesTheInstallDefault (IMM-2789): an organization
// reader sees the install default beside its own, so the page can show an
// inherited choice and tell an override from it. The install default is
// read live: it is not copied into the organization.
func TestOrganizationDefaultCarriesTheInstallDefault(t *testing.T) {
	t.Parallel()
	rig := newOrgProviderRig(t)
	if d := rig.readDefault(t, pmSubManagerA, rigOrgA); d.InstallDefault.ProviderID != nil || d.InstallDefault.Model != nil {
		t.Errorf("install default before any is set = %+v, want both null", d.InstallDefault)
	}
	in := &InstallCreateProviderInput{}
	in.Body.Name, in.Body.Kind = "inst", KindDeepSeek
	models := []string{"i1", "i2"}
	in.Body.AllowedModels = &models
	inst, err := rig.api.InstallCreate(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	setIn := &SetInstallDefaultInput{}
	setIn.Body.ProviderID, setIn.Body.Model = &inst.Body.ID, new(string)
	*setIn.Body.Model = "i1"
	if _, err := rig.api.InstallSetDefault(context.Background(), setIn); err != nil {
		t.Fatal(err)
	}
	d := rig.readDefault(t, pmSubManagerA, rigOrgA)
	if d.InstallDefault.ProviderID == nil || *d.InstallDefault.ProviderID != inst.Body.ID || d.InstallDefault.Model == nil || *d.InstallDefault.Model != "i1" {
		t.Errorf("install default = %+v, want %s i1", d.InstallDefault, inst.Body.ID)
	}
	if d.ProviderID != nil || d.Model != nil {
		t.Errorf("the organization's own default = %+v, want none (inherited, not copied)", d)
	}
	// A PUT answers with it too, and the organization's own choice stays its own.
	rec := rig.as(t, pmSubManagerA, http.MethodPut, orgDefaultPath(rigOrgA), `{"provider_id":"`+inst.Body.ID+`","model":"i2"}`)
	var put orgDefaultBody
	if err := json.Unmarshal(rec.Body.Bytes(), &put); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s, %v", rec.Code, rec.Body, err)
	}
	if put.InstallDefault.ProviderID == nil || *put.InstallDefault.ProviderID != inst.Body.ID || put.InstallDefault.Model == nil || *put.InstallDefault.Model != "i1" || put.Model == nil || *put.Model != "i2" {
		t.Errorf("PUT answer = %+v, want own i2 beside install i1", put)
	}
}
