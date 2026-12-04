package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	emailkind "github.com/andrewmyhre/huddle/integrations/email"
)

// The email backend as an organization integration (IMM-3005, IMM-3006, ADR
// 0004 sections 3 and 7.1): its row of organization_integrations, edited only at its own
// route, and checked through OrganizationIntegrations.

// emailRowsStore reads the generic integration rows from the email rig's own
// store, so the list shows what the email route wrote. Generic writes are
// refused before they reach a transaction.
type emailRowsStore struct{ m *memEmailStore }

func (s emailRowsStore) ListOrganizationIntegrations(_ context.Context, org pgtype.UUID) ([]sqlc.OrganizationIntegration, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if r, ok := s.m.rows[org]; ok {
		return []sqlc.OrganizationIntegration{r}, nil
	}
	return nil, nil
}

func (s emailRowsStore) GetOrganizationIntegration(ctx context.Context, a sqlc.GetOrganizationIntegrationParams) (sqlc.OrganizationIntegration, error) {
	return s.m.GetOrganizationIntegration(ctx, a)
}

func (s emailRowsStore) inTx(context.Context, func(organizationIntegrationTx) error) error {
	return errors.New("the generic routes must not write email")
}

type emailIntegRig struct {
	*emailRig
	integ *OrganizationIntegrationsAPI
	h     http.Handler
}

func newEmailIntegRig(t *testing.T) *emailIntegRig {
	t.Helper()
	rig := newEmailRig(t)
	reg := integrations.NewRegistry()
	if err := reg.Register(emailkind.New()); err != nil {
		t.Fatal(err)
	}
	integ := &OrganizationIntegrationsAPI{store: emailRowsStore{rig.store}, reg: reg, box: rig.box, log: rig.api.log}
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(rig.api.log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, OrganizationIntegrationsPath, InOrganization(integRead)), integ.List),
		Register(r, op(http.MethodGet, OrganizationIntegrationKindsPath, InOrganization(integRead)), integ.Kinds),
		Register(r, op(http.MethodGet, OrganizationIntegrationPath, InOrganization(integRead)), integ.Get),
		Register(r, op(http.MethodPut, OrganizationIntegrationPath, InOrganization(integPatch)), integ.Set),
		Register(r, op(http.MethodDelete, OrganizationIntegrationPath, InOrganization(integDelete)), integ.Delete),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.grant(integRead, integPatch, integDelete)
	return &emailIntegRig{emailRig: rig, integ: integ, h: mustBuild(t, r, rig.api.log)}
}

func (rig *emailIntegRig) call(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	path = strings.Replace(strings.Replace(path, "{"+OrganizationIDParam+"}", rig.org, 1), "{kind}", "email", 1)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *emailIntegRig) list(t *testing.T) []OrganizationIntegration {
	t.Helper()
	rec := rig.call(http.MethodGet, OrganizationIntegrationsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Integrations []OrganizationIntegration `json:"integrations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Integrations
}

// TestEmailIntegrationListedWithItsStatus: an organization with no backend
// lists nothing; one with a backend lists email, enabled as the backend is,
// with the public sender settings and the names (never the values) of the
// secrets that are stored; disabling the backend shows as disabled.
func TestEmailIntegrationListedWithItsStatus(t *testing.T) {
	t.Parallel()
	rig := newEmailIntegRig(t)
	if got := rig.list(t); len(got) != 0 {
		t.Fatalf("list with no backend = %+v", got)
	}
	if rec := rig.call(http.MethodGet, OrganizationIntegrationPath, ""); rec.Code != http.StatusNotFound {
		t.Errorf("get with no backend = %d", rec.Code)
	}
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusOK {
		t.Fatalf("configure email = %d %s", rec.Code, rec.Body)
	}
	got := rig.list(t)
	if len(got) != 1 || got[0].Kind != "email" || !got[0].Enabled || got[0].Config["kind"] != "ses" ||
		got[0].Config["sender_address"] != "agents@acme.example" || strings.Join(got[0].SecretsSet, ",") != "ses_secret_access_key" ||
		got[0].ID != uuidString(rig.store.rows[rig.orgID].ID) {
		t.Fatalf("list = %+v", got)
	}
	rec := rig.call(http.MethodGet, OrganizationIntegrationPath, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), sesSecret) {
		t.Errorf("get = %d %s", rec.Code, rec.Body)
	}
	off := false
	if rec := rig.put(t, sesBody(func(b map[string]any) { b["enabled"] = off })); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	if got := rig.list(t); len(got) != 1 || got[0].Enabled {
		t.Errorf("list after disabling = %+v", got)
	}
	if body := rig.call(http.MethodGet, OrganizationIntegrationKindsPath, "").Body.String(); !strings.Contains(body, `"managed_elsewhere":true`) {
		t.Errorf("kinds does not say email is managed elsewhere: %s", body)
	}
}

// TestEmailIntegrationIsNotWrittenThroughTheGenericRoutes: a PUT or DELETE
// through the integration routes would skip the email route's checks (the
// public SMTP host rule, the sender identity, the keep-secret rule), so both
// are 409 naming the email route, and nothing is stored.
func TestEmailIntegrationIsNotWrittenThroughTheGenericRoutes(t *testing.T) {
	t.Parallel()
	rig := newEmailIntegRig(t)
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		body := ""
		if m == http.MethodPut {
			body = `{"enabled":true}`
		}
		rec := rig.call(m, OrganizationIntegrationPath, body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "/api/v1/orgs/{orgID}/email") {
			t.Errorf("%s = %d %s, want 409 naming the email route", m, rec.Code, rec.Body)
		}
	}
	if len(rig.store.rows) != 0 {
		t.Error("a refused write stored a backend")
	}
}

// TestEmailRoutesAreCheckedThroughTheIntegrationResources: the email routes
// answer to OrganizationIntegrations (Read to read, Patch to replace and send
// the test) and no longer to a resource of their own: the old grant opens
// nothing.
func TestEmailRoutesAreCheckedThroughTheIntegrationResources(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.grant(Permission{Resource: "OrganizationEmail", Verb: Read}, Permission{Resource: "OrganizationEmail", Verb: Patch})
	if code, _, _ := rig.get(t); code != http.StatusForbidden {
		t.Errorf("get with the retired OrganizationEmail grant = %d", code)
	}
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("put with the retired OrganizationEmail grant = %d", rec.Code)
	}
	rig.grant(integRead)
	if code, _, _ := rig.get(t); code != http.StatusOK {
		t.Errorf("get with OrganizationIntegrations: Read = %d", code)
	}
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("put with OrganizationIntegrations: Read only = %d", rec.Code)
	}
	rig.grant(integPatch)
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusOK {
		t.Errorf("put with OrganizationIntegrations: Patch = %d %s", rec.Code, rec.Body)
	}
}
