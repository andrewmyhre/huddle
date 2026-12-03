package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// Sealed header credentials at the organization and install tiers (IMM-2744).

const hdrSecretValue = "Bearer s3cr3t-value-0123456789"

func hdrBody(extra string) string {
	return `{"name":"wiki","url":"https://api.example.com/mcp","auth_kind":"header","header_name":"X-Api-Key","header_value":"` + hdrSecretValue + `"` + extra + `}`
}

type tierCase struct{ tier, base string }

func (rig *tieredRig) tiers() []tierCase {
	return []tierCase{{MCPTierOrganization, rig.orgPath(rig.orgA, "")}, {MCPTierInstall, AdminMCPServersPath}}
}

func (rig *tieredRig) onlyRow() sqlc.ProjectMcpServer {
	rig.t.Helper()
	if len(rig.store.rows) != 1 {
		rig.t.Fatalf("%d rows, want 1", len(rig.store.rows))
	}
	return rig.store.rows[0]
}

func (rig *tieredRig) open(id pgtype.UUID) string {
	rig.t.Helper()
	ct := rig.store.headers[id]
	if ct == nil {
		rig.t.Fatalf("no sealed credential for %s", uuidString(id))
	}
	plain, err := rig.box.Open(ct, mcpTierHeaderAAD(id))
	if err != nil {
		rig.t.Fatalf("open: %v", err)
	}
	return string(plain)
}

// Round trip: a create seals the value, never returns it, and the same value
// comes back out of the sealed row (what the proxy reads).
func TestTieredHeaderCreateSealsAndNeverReturns(t *testing.T) {
	for _, tier := range []string{MCPTierOrganization, MCPTierInstall} {
		t.Run(tier, func(t *testing.T) {
			rig := newTieredRig(t)
			base := rig.tiers()[map[string]int{MCPTierOrganization: 0, MCPTierInstall: 1}[tier]].base
			rec := rig.do(http.MethodPost, base, hdrBody(""))
			if rec.Code != http.StatusCreated {
				t.Fatalf("create %d %s", rec.Code, rec.Body)
			}
			row := rig.onlyRow()
			s := decodeServer(t, rec.Body.String())
			if s.AuthKind != "header" || s.HeaderName != "X-Api-Key" || !s.HeaderValueSet || s.HeaderSecretName != "" || s.Status != MCPStatusConnected {
				t.Errorf("server = %+v", s)
			}
			if row.HeaderSecretName.Valid {
				t.Error("a tier row names a project secret")
			}
			if got := rig.open(row.ID); got != hdrSecretValue {
				t.Errorf("sealed value opens to %q", got)
			}
			if bytes.Contains(rig.store.headers[row.ID], []byte("s3cr3t")) {
				t.Error("the stored credential is not sealed")
			}
			// No route returns it: the create's answer, the get, the list.
			for _, r := range []*httptest.ResponseRecorder{rec, rig.do(http.MethodGet, base+"/"+uuidString(row.ID), ""), rig.do(http.MethodGet, base, "")} {
				if strings.Contains(r.Body.String(), "s3cr3t") || strings.Contains(r.Body.String(), "header_value\":\"") {
					t.Errorf("a response carries the credential: %s", r.Body)
				}
			}
			if rec := rig.do(http.MethodGet, base, ""); !strings.Contains(rec.Body.String(), `"header_value_set":true`) {
				t.Errorf("list does not say the credential is set: %s", rec.Body)
			}
			// Nothing logged or audited carries it.
			for _, e := range rig.store.orgAudit {
				if strings.Contains(e.Subject, "s3cr3t") {
					t.Error("audit subject carries the credential")
				}
			}
		})
	}
}

func TestTieredHeaderCreateRefusals(t *testing.T) {
	rig := newTieredRig(t)
	const head = `{"name":"wiki","url":"https://api.example.com/mcp",`
	for _, base := range []string{rig.orgPath(rig.orgA, ""), AdminMCPServersPath} {
		for name, body := range map[string]string{
			"no header name":     head + `"auth_kind":"header","header_value":"v"}`,
			"no value":           head + `"auth_kind":"header","header_name":"X-Key"}`,
			"bad header name":    head + `"auth_kind":"header","header_name":"X Key","header_value":"v"}`,
			"reserved header":    head + `"auth_kind":"header","header_name":"Host","header_value":"v"}`,
			"line break":         head + `"auth_kind":"header","header_name":"X-Key","header_value":"a\nb"}`,
			"control character":  head + `"auth_kind":"header","header_name":"X-Key","header_value":"a\u0001b"}`,
			"value for none":     head + `"auth_kind":"none","header_value":"v"}`,
			"value for oauth":    head + `"header_value":"v"}`,
			"header name, oauth": head + `"header_name":"X-Key"}`,
		} {
			if rec := rig.do(http.MethodPost, base, body); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s at %s: %d %s, want 422", name, base, rec.Code, rec.Body)
			}
		}
		// Too long.
		long := head + `"auth_kind":"header","header_name":"X-Key","header_value":"` + strings.Repeat("x", maxSecretValue+1) + `"}`
		if rec := rig.do(http.MethodPost, base, long); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("long value at %s: %d, want 422", base, rec.Code)
		}
	}
	if len(rig.store.rows) != 0 || len(rig.store.headers) != 0 {
		t.Errorf("a refused create left %d rows and %d credentials", len(rig.store.rows), len(rig.store.headers))
	}
}

// With no credentials key the write is refused, not stored in the clear.
func TestTieredHeaderNeedsTheCredentialsKey(t *testing.T) {
	rig := newTieredRig(t)
	rig.api.box = nil
	for _, base := range []string{rig.orgPath(rig.orgA, ""), AdminMCPServersPath} {
		if rec := rig.do(http.MethodPost, base, hdrBody("")); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("create at %s without a key: %d %s, want 503", base, rec.Code, rec.Body)
		}
	}
	if len(rig.store.rows) != 0 || len(rig.store.headers) != 0 {
		t.Error("a create without a key left a row")
	}
	// A server that is not a header server needs no key.
	if rec := rig.do(http.MethodPost, AdminMCPServersPath, tierBody); rec.Code != http.StatusCreated {
		t.Errorf("an oauth create without a key: %d", rec.Code)
	}
	id := rig.onlyRow().ID
	if rec := rig.do(http.MethodPatch, AdminMCPServersPath+"/"+uuidString(id), `{"auth_kind":"header","header_name":"X-Key","header_value":"v"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("patch to header without a key: %d, want 503", rec.Code)
	}
	if rig.onlyRow().AuthKind != "oauth" {
		t.Error("a refused patch changed the server")
	}
}

func TestTieredHeaderPatch(t *testing.T) {
	for _, tc := range newTieredRig(t).tiers() {
		t.Run(tc.tier, func(t *testing.T) {
			rig := newTieredRig(t)
			base := rig.tiers()[map[string]int{MCPTierOrganization: 0, MCPTierInstall: 1}[tc.tier]].base
			if rec := rig.do(http.MethodPost, base, tierBody); rec.Code != http.StatusCreated {
				t.Fatalf("create %d", rec.Code)
			}
			id := rig.onlyRow().ID
			path := base + "/" + uuidString(id)
			patch := func(body string, want int) {
				t.Helper()
				if rec := rig.do(http.MethodPatch, path, body); rec.Code != want {
					t.Fatalf("patch %s: %d %s, want %d", body, rec.Code, rec.Body, want)
				}
			}
			// Becoming a header server needs the header and a value.
			patch(`{"auth_kind":"header"}`, 422)
			patch(`{"auth_kind":"header","header_name":"X-Key"}`, 422)
			patch(`{"auth_kind":"header","header_value":"v1"}`, 422)
			patch(`{"auth_kind":"header","header_name":"X-Key","header_value":"v1"}`, 200)
			if rig.open(id) != "v1" || rig.onlyRow().HeaderName.String != "X-Key" || rig.onlyRow().Status != MCPStatusConnected {
				t.Errorf("row = %+v", rig.onlyRow())
			}
			// A value alone rotates it; a header name alone keeps it.
			patch(`{"header_value":"v2"}`, 200)
			if rig.open(id) != "v2" {
				t.Error("the value did not rotate")
			}
			before := string(rig.store.headers[id])
			patch(`{"header_name":"X-Other"}`, 200)
			if string(rig.store.headers[id]) != before || rig.onlyRow().HeaderName.String != "X-Other" {
				t.Error("a header rename changed the credential")
			}
			patch(`{"enabled":false}`, 200)
			if string(rig.store.headers[id]) != before {
				t.Error("an unrelated patch changed the credential")
			}
			// A new url without a new value is refused (a credential is never
			// sent to an address it was not set for); with one, it replaces it.
			patch(`{"url":"https://mcp.example.org/mcp"}`, 422)
			if rig.onlyRow().Url != "https://api.example.com/mcp" || string(rig.store.headers[id]) != before {
				t.Error("a refused re-point changed the server")
			}
			patch(`{"url":"https://mcp.example.org/mcp","header_value":"v3"}`, 200)
			if rig.open(id) != "v3" || rig.onlyRow().Url != "https://mcp.example.org/mcp" {
				t.Error("the re-point did not carry the new value")
			}
			// A bad value is refused and changes nothing.
			patch(`{"header_value":"a\nb"}`, 422)
			if rig.open(id) != "v3" {
				t.Error("a refused value changed the credential")
			}
			// Leaving header drops the credential and the header name.
			patch(`{"auth_kind":"none"}`, 200)
			if rig.store.headers[id] != nil || rig.onlyRow().HeaderName.Valid {
				t.Errorf("leaving header kept the credential or the name: %+v", rig.onlyRow())
			}
			patch(`{"header_value":"v4"}`, 422)
			if rig.store.headers[id] != nil {
				t.Error("a value was stored for a non-header server")
			}
			// Back to header with a value works again.
			patch(`{"auth_kind":"header","header_name":"X-Key","header_value":"v5"}`, 200)
			if rig.open(id) != "v5" {
				t.Error("the credential was not stored again")
			}
		})
	}
}

// Deleting the server drops its credential.
func TestTieredHeaderDeleteDropsTheCredential(t *testing.T) {
	for _, base := range []func(*tieredRig) string{func(r *tieredRig) string { return r.orgPath(r.orgA, "") }, func(*tieredRig) string { return AdminMCPServersPath }} {
		rig := newTieredRig(t)
		b := base(rig)
		if rec := rig.do(http.MethodPost, b, hdrBody("")); rec.Code != http.StatusCreated {
			t.Fatalf("create %d %s", rec.Code, rec.Body)
		}
		id := rig.onlyRow().ID
		if rec := rig.do(http.MethodDelete, b+"/"+uuidString(id), ""); rec.Code >= 300 {
			t.Fatalf("delete %d", rec.Code)
		}
		if rig.store.headers[id] != nil || len(rig.store.rows) != 0 {
			t.Error("a deleted server left its credential")
		}
	}
}

// Writing a credential needs the tier's own permission: Create to register a
// header server, Patch to set or rotate its value.
func TestTieredHeaderWritesNeedTheTiersPermission(t *testing.T) {
	rig := newTieredRig(t)
	type tier struct {
		base                    string
		read, create, patch, di Permission
	}
	for _, tr := range []tier{
		{rig.orgPath(rig.orgA, ""), orgMCPRead, orgMCPCreate, orgMCPPatch, orgMCPDelete},
		{AdminMCPServersPath, instMCPRead, instMCPCreate, instMCPPatch, instMCPDelete},
	} {
		rig.store.rows, rig.store.headers = nil, map[pgtype.UUID][]byte{}
		// Create, as the owner of an oauth server to rotate later.
		if rec := rig.do(http.MethodPost, tr.base, tierBody); rec.Code != http.StatusCreated {
			t.Fatalf("seed %d", rec.Code)
		}
		id := uuidString(rig.onlyRow().ID)
		grant := func(ps ...Permission) { rig.authz.setScoped(rig.grants(uuidString(rig.orgA), ps...)) }

		grant(tr.read, tr.patch, tr.di) // no Create
		if rec := rig.do(http.MethodPost, tr.base, hdrBody("")); rec.Code != http.StatusForbidden {
			t.Errorf("create without Create: %d", rec.Code)
		}
		grant(tr.read, tr.create, tr.di) // no Patch
		if rec := rig.do(http.MethodPatch, tr.base+"/"+id, `{"auth_kind":"header","header_name":"X-Key","header_value":"v"}`); rec.Code != http.StatusForbidden {
			t.Errorf("patch without Patch: %d", rec.Code)
		}
		grant(tr.read) // Read only
		if rec := rig.do(http.MethodPatch, tr.base+"/"+id, `{"auth_kind":"header","header_name":"X-Key","header_value":"v"}`); rec.Code != http.StatusForbidden {
			t.Errorf("patch with Read only: %d", rec.Code)
		}
		if len(rig.store.headers) != 0 || rig.onlyRow().AuthKind != "oauth" {
			t.Error("a refused write stored a credential")
		}
		grant(tr.patch) // Patch alone suffices to set one
		if rec := rig.do(http.MethodPatch, tr.base+"/"+id, `{"auth_kind":"header","header_name":"X-Key","header_value":"v"}`); rec.Code != http.StatusOK {
			t.Errorf("patch with Patch: %d %s", rec.Code, rec.Body)
		}
		rig.grantAll()
	}
	// A project member's own permission never reaches the tier's registry.
	rig.authz.setScoped(rig.grants(uuidString(rig.orgB), orgMCPRead, orgMCPCreate, orgMCPPatch))
	if rec := rig.do(http.MethodPost, rig.orgPath(rig.orgA, ""), hdrBody("")); rec.Code != http.StatusForbidden {
		t.Errorf("another organization's grant: %d", rec.Code)
	}
}

// ---- the proxy ----

type fakeTierHeaderQueries struct {
	rows map[pgtype.UUID][]byte
	err  error
}

func (f fakeTierHeaderQueries) GetMCPServerHeaderSecret(_ context.Context, id pgtype.UUID) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	ct, ok := f.rows[id]
	if !ok {
		return nil, pgx.ErrNoRows
	}
	return ct, nil
}

// The proxy opens an organization or install server's own sealed credential,
// per call, and never the session's project's secret of the same name.
func TestMCPStoreReadsTheTierHeaderCredential(t *testing.T) {
	rig := newTieredRig(t)
	s, q := tieredStore(t)
	rows := map[pgtype.UUID][]byte{}
	for _, name := range []string{"a", "b", "c"} {
		r := q.rows[name]
		r.AuthKind = "header"
		r.HeaderName = pgtype.Text{String: "X-Key", Valid: true}
		r.HeaderSecretName = pgtype.Text{String: "K", Valid: true}
		if name != "a" {
			r.HeaderSecretName = pgtype.Text{}
			ct, err := sealMCPTierHeader(rig.box, r.ID, "tier-"+name)
			if err != nil {
				t.Fatal(err)
			}
			rows[r.ID] = ct
		}
		q.rows[name] = r
	}
	s.WithTierHeaderSecrets(NewMCPTierHeaderSecrets(fakeTierHeaderQueries{rows: rows}, rig.box))
	ctx := context.Background()
	for _, name := range []string{"b", "c"} {
		cfg, _, _ := s.MCPServer(ctx, testProject, name)
		h, err := cfg.Credentials.Headers(ctx, false)
		if err != nil || h.Get("X-Key") != "tier-"+name {
			t.Errorf("%s: %v, %v", name, h, err)
		}
	}
	// The project tier is unchanged: its project secret, whatever the tier store holds.
	a, _, _ := s.MCPServer(ctx, testProject, "a")
	if h, err := a.Credentials.Headers(ctx, false); err != nil || h.Get("X-Key") != "v" {
		t.Errorf("project server: %v, %v", h, err)
	}
	// A ciphertext moved to another server does not open (ErrNeedsAuth, as an
	// unopenable project secret is), and a missing one is credential missing.
	b, c := q.rows["b"].ID, q.rows["c"].ID
	rows[b], rows[c] = rows[c], rows[b]
	cfg, _, _ := s.MCPServer(ctx, testProject, "b")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrNeedsAuth) {
		t.Errorf("a moved ciphertext: %v, want needs auth", err)
	}
	delete(rows, b)
	cfg, _, _ = s.MCPServer(ctx, testProject, "b")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialMissing) {
		t.Errorf("no row: %v, want credential missing", err)
	}
	// A broken store or a missing key is not the value being absent, and the
	// error says nothing of the value.
	fetch := func() MCPServerConfig {
		cfg, _, _ := s.MCPServer(ctx, testProject, "c")
		return cfg
	}
	s.WithTierHeaderSecrets(NewMCPTierHeaderSecrets(fakeTierHeaderQueries{err: errors.New("db down")}, rig.box))
	cfg = fetch()
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrNeedsAuth) {
		t.Errorf("a store error: %v", err)
	}
	s.WithTierHeaderSecrets(NewMCPTierHeaderSecrets(fakeTierHeaderQueries{rows: map[pgtype.UUID][]byte{c: {1}}}, nil))
	cfg = fetch()
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrNeedsAuth) {
		t.Errorf("no key: %v", err)
	}
	// A line break in a stored value is refused, as for a project secret.
	ct, _ := sealMCPTierHeader(rig.box, c, "a\r\nX-Evil: 1")
	s.WithTierHeaderSecrets(NewMCPTierHeaderSecrets(fakeTierHeaderQueries{rows: map[pgtype.UUID][]byte{c: ct}}, rig.box))
	cfg = fetch()
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialInvalid) {
		t.Errorf("a line break: %v", err)
	}
	// Nothing wired: missing, never a read of the project's secret.
	var none *MCPTierHeaderSecrets
	if _, ok, err := none.Open(ctx, c); ok || err != nil {
		t.Errorf("a nil store: %v, %v", ok, err)
	}
}

// A sealed header server names its header and no project secret: the tiers'
// bodies have no header_secret_name, so this guard is reached only by a
// caller building the fields itself.
func TestSealedHeaderShapeRefusesAProjectSecretName(t *testing.T) {
	f := mcpFields{url: "https://api.example.com/mcp", transport: "http", authKind: "header", headerName: "X-Key", oauthCallback: MCPCallbackWeb, sealed: true}
	if err := f.validateShape(); err != nil {
		t.Fatalf("a sealed header server: %v", err)
	}
	f.headerSecret = "K"
	if err := f.validateShape(); err == nil || !strings.Contains(err.Error(), "header_secret_name") {
		t.Errorf("a sealed header server naming a project secret: %v", err)
	}
	f.headerSecret, f.headerName = "", ""
	if err := f.validateShape(); err == nil {
		t.Error("a sealed header server with no header name")
	}
}
