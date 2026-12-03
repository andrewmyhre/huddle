package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
)

// The floor grants (IMM-2914) over the in-memory egress rig: routes with the
// permissions cmd/huddle-go registers them with (cmd/huddle-go pins them),
// where only the global Admin holds InstallEgressGrants.

func grantPerm(v Verb) Permission { return Permission{Resource: InstallEgressGrants, Verb: v} }

// fakeFloor is EgressFloorSource answering what a test sets.
type fakeFloor struct {
	mu   sync.Mutex
	list []egress.FloorNamespace
	err  error
}

func (f *fakeFloor) FloorNamespaces() ([]egress.FloorNamespace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.list, f.err
}

// asAdmin holds the project's own egress permissions (an Organization Admin's)
// and, as the global Admin does, InstallEgressGrants.
func (rig *egressRig) asAdmin() {
	m := grantsIn(rig.project, egressRead, egressCreate, egressDelete)
	for k := range grantsIn(db.Global, grantPerm(Read), grantPerm(Create), grantPerm(Delete)) {
		m[k] = true
	}
	rig.authz.set(m)
}

func grantsPath(project string) string {
	return strings.Replace(AdminProjectEgressGrantsPath, "{targetProjectID}", project, 1)
}

func (rig *egressRig) grantBody(ns, svc string, port int32) string {
	m := map[string]any{"namespace": ns}
	if svc != "" {
		m["service"] = svc
	}
	if port != 0 {
		m["port"] = port
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (rig *egressRig) postGrant(t *testing.T, ns, svc string, port int32) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPost, grantsPath(rig.project), rig.grantBody(ns, svc, port))
}

func (rig *egressRig) grantRows() []sqlc.ProjectEgress {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []sqlc.ProjectEgress
	for _, r := range rig.store.rows {
		if r.FloorGrant {
			out = append(out, r)
		}
	}
	return out
}

func (rig *egressRig) instanceAuditLines() []string {
	rig.store.mu.Lock()
	defer rig.store.mu.Unlock()
	var out []string
	for _, e := range rig.store.instanceAudit {
		out = append(out, e.Kind+" "+e.Action+" "+e.Subject+" "+e.Actor)
	}
	return out
}

// TestFloorGrantsAddListDelete: the Admin grants a floor namespace and a
// Service, they show in the project's own list marked floor, each change is
// one row in the project's audit and one in the instance's, the project's
// sessions are told, and removing a grant leaves the rest.
func TestFloorGrantsAddListDelete(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	var ids []string
	for _, c := range []struct {
		ns, svc string
		port    int32
		kind    string
	}{
		{"kube-system", "kube-dns", 53, "service"},
		{"huddle", "", 0, "namespace"},
	} {
		rec := rig.postGrant(t, c.ns, c.svc, c.port)
		if rec.Code != http.StatusCreated {
			t.Fatalf("grant %+v = %d: %s", c, rec.Code, rec.Body)
		}
		var out AddProjectEgressOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		e := out.Body.Entry
		if !e.Floor || e.Kind != c.kind || e.Namespace != c.ns || e.Service != c.svc || e.Port != c.port || e.CreatedBy != testSub {
			t.Errorf("granted %+v, want floor %+v by %s", e, c, testSub)
		}
		ids = append(ids, e.ID)
	}
	// Discovery was asked about the grants as grants.
	rig.targets.mu.Lock()
	checked := append([]egress.Entry(nil), rig.targets.checked...)
	rig.targets.mu.Unlock()
	wantChecked := []egress.Entry{{Namespace: "kube-system", Service: "kube-dns", Port: 53, Floor: true}, {Namespace: "huddle", Floor: true}}
	if !reflect.DeepEqual(checked, wantChecked) {
		t.Errorf("discovery checked %+v, want %+v", checked, wantChecked)
	}
	// The project's own list shows them, marked.
	var floorSeen int
	for _, e := range rig.list(t) {
		if e.Floor {
			floorSeen++
		}
	}
	if floorSeen != 2 {
		t.Errorf("the project's list shows %d floor entries, want 2", floorSeen)
	}
	// An ordinary entry is not among the grants.
	if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != http.StatusCreated {
		t.Fatalf("add media = %d: %s", rec.Code, rec.Body)
	}
	rec := rig.do(t, http.MethodGet, grantsPath(rig.project), "")
	var listed ListEgressGrantsOutput
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &listed.Body) != nil || len(listed.Body.Entries) != 2 {
		t.Fatalf("grants list = %d: %s", rec.Code, rec.Body)
	}
	for _, e := range listed.Body.Entries {
		if !e.Floor {
			t.Errorf("the grants list holds an ordinary entry %+v", e)
		}
	}
	if got, want := rig.changed.Load(), int32(3); got != want {
		t.Errorf("running sessions told %d times after 3 changes, want %d", got, want)
	}
	// Both audits, one row each per grant.
	wantProject := []string{
		"egress enable floor service kube-system/kube-dns:53 " + testSub,
		"egress enable floor namespace huddle " + testSub,
		"egress enable namespace media " + testSub,
	}
	if got := rig.auditLines(); !reflect.DeepEqual(got, wantProject) {
		t.Errorf("project audit = %v\nwant %v", got, wantProject)
	}
	wantInstance := []string{
		"egress_grant create project " + rig.project + ": floor service kube-system/kube-dns:53 " + testSub,
		"egress_grant create project " + rig.project + ": floor namespace huddle " + testSub,
	}
	if got := rig.instanceAuditLines(); !reflect.DeepEqual(got, wantInstance) {
		t.Errorf("instance audit = %v\nwant %v", got, wantInstance)
	}
	// Remove one.
	if rec := rig.do(t, http.MethodDelete, grantsPath(rig.project)+"/"+ids[0], ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete grant = %d: %s", rec.Code, rec.Body)
	}
	if rows := rig.grantRows(); len(rows) != 1 || rows[0].Namespace != "huddle" {
		t.Errorf("grants left = %+v, want only huddle", rows)
	}
	if got := rig.instanceAuditLines(); len(got) != 3 || got[2] != "egress_grant delete project "+rig.project+": floor service kube-system/kube-dns:53 "+testSub {
		t.Errorf("instance audit after the delete = %v", got)
	}
	if got := rig.auditLines(); len(got) != 4 || got[3] != "egress disable floor service kube-system/kube-dns:53 "+testSub {
		t.Errorf("project audit after the delete = %v", got)
	}
	if got := rig.changed.Load(); got != 4 {
		t.Errorf("running sessions told %d times, want 4", got)
	}
}

// TestFloorGrantsRefuseTheCore: the core is refused with its own code,
// before discovery or the store, whether or not discovery is on. Kills: the
// core test dropped from FloorWhy or AddGrant (a huddle-go or proj- namespace
// stored), a refusal after the discovery check.
func TestFloorGrantsRefuseTheCore(t *testing.T) {
	t.Parallel()
	for _, off := range []bool{false, true} {
		rig := newEgressRig(t)
		rig.asAdmin()
		if off {
			rig.api.targets = offSource{}
		}
		for _, ns := range []string{"huddle-go-dev", "huddle-go-prod", "huddle-go-agents", "huddle-go-prod-agents", "huddle-go-test", "huddle-go-new", "proj-media", "proj-x", "ingress-nginx", "cilium-secrets", "common-secrets"} {
			for _, body := range []string{rig.grantBody(ns, "", 0), rig.grantBody(ns, "x", 80)} {
				rec := rig.do(t, http.MethodPost, grantsPath(rig.project), body)
				if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"core"`) {
					t.Errorf("off %v, %s = %d: %s", off, body, rec.Code, rec.Body)
				}
			}
		}
		if rig.targets.checks() != 0 || rig.rowCount() != 0 || len(rig.auditLines()) != 0 || len(rig.instanceAuditLines()) != 0 {
			t.Errorf("a core grant reached discovery (%d), the store (%d rows) or an audit", rig.targets.checks(), rig.rowCount())
		}
	}
}

// TestFloorGrantsRefuseWhatIsNotFloor: a namespace outside the floor is not a
// grant (an ordinary entry is the way), and every namespace the owner calls
// grantable is accepted. Kills: not_floor dropped (media stored as a grant),
// the grantable list narrower than the floor less the core.
func TestFloorGrantsRefuseWhatIsNotFloor(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	rec := rig.postGrant(t, "media", "", 0)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"not_floor"`) {
		t.Errorf("a grant of media = %d: %s", rec.Code, rec.Body)
	}
	for _, ns := range []string{"kube-system", "kube-public", "kube-node-lease", "registry", "woodpecker", "argocd", "longhorn-system", "crossplane-system", "pai", "huddle", "huddle-1812", "huddle-test"} {
		if rec := rig.postGrant(t, ns, "", 0); rec.Code != http.StatusCreated {
			t.Errorf("a grant of %s = %d: %s", ns, rec.Code, rec.Body)
		}
	}
}

// TestFloorGrantsRefuseWhatDiscoverySays: a hidden, missing or unselectable
// target is refused with the reason, and discovery being off or reading is 503.
func TestFloorGrantsRefuseWhatDiscoverySays(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	rig.targets.reasons = map[egress.Entry]egress.Reason{
		{Namespace: "kube-system", Floor: true}: egress.ReasonHidden,
		{Namespace: "registry", Floor: true}:    egress.ReasonNotFound,
	}
	for ns, code := range map[string]string{"kube-system": "hidden", "registry": "not_found"} {
		rec := rig.postGrant(t, ns, "", 0)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"`+code+`"`) {
			t.Errorf("%s = %d: %s", ns, rec.Code, rec.Body)
		}
	}
	rig.targets.set(egress.Resolution{}, egress.ErrNotSynced)
	if rec := rig.postGrant(t, "pai", "", 0); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a grant while discovery reads = %d, want 503", rec.Code)
	}
	rig.targets.set(egress.Resolution{}, errors.New("boom"))
	if rec := rig.postGrant(t, "pai", "", 0); rec.Code != http.StatusInternalServerError {
		t.Errorf("a grant when discovery fails = %d, want 500", rec.Code)
	}
	rig.api.targets = offSource{}
	if rec := rig.postGrant(t, "pai", "", 0); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a grant while discovery is off = %d, want 503", rec.Code)
	}
	if rig.rowCount() != 0 || len(rig.instanceAuditLines()) != 0 {
		t.Errorf("a refused grant was stored: %d rows", rig.rowCount())
	}
}

// TestFloorGrantsOnlyTheGlobalAdmin: a caller with every project egress
// permission (an Organization Admin, an Owner, a Project Manager who somehow
// held them) but not InstallEgressGrants can neither grant, remove nor list a
// grant, nor list the floor, and cannot remove one through the project's own
// route either. Kills: the grant routes guarded by ProjectEgress, the project
// delete removing a grant, the project add accepting a floor namespace.
func TestFloorGrantsOnlyTheGlobalAdmin(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	rec := rig.postGrant(t, "kube-system", "", 0)
	if rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	var out AddProjectEgressOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	id := out.Body.Entry.ID
	before, beforeProject, beforeInstance := rig.rowCount(), len(rig.auditLines()), len(rig.instanceAuditLines())

	rig.grant(egressRead, egressCreate, egressDelete) // an Organization Admin: no InstallEgressGrants
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"grant":      rig.postGrant(t, "huddle", "", 0),
		"remove":     rig.do(t, http.MethodDelete, grantsPath(rig.project)+"/"+id, ""),
		"list":       rig.do(t, http.MethodGet, grantsPath(rig.project), ""),
		"floor list": rig.do(t, http.MethodGet, AdminEgressFloorPath, ""),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("an Organization Admin's %s = %d, want 403: %s", name, rec.Code, rec.Body)
		}
	}
	// The project's own routes neither add the floor nor remove a grant.
	if rec := rig.add(t, "namespace", "kube-system", "", 0); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"message":"floor"`) {
		t.Errorf("the project's add of the floor = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, id), ""); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "global Admin") {
		t.Errorf("the project's delete of a grant = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.rowCount(); got != before || len(rig.auditLines()) != beforeProject || len(rig.instanceAuditLines()) != beforeInstance {
		t.Errorf("a refused call changed the store: %d rows (was %d)", got, before)
	}
	if len(rig.grantRows()) != 1 {
		t.Errorf("the grant is gone: %+v", rig.grantRows())
	}
	// The project's delete still removes an ordinary entry.
	if rec := rig.add(t, "namespace", "media", "", 0); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	for _, e := range rig.list(t) {
		if !e.Floor {
			if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, e.ID), ""); rec.Code != http.StatusNoContent {
				t.Errorf("delete of an ordinary entry = %d: %s", rec.Code, rec.Body)
			}
		}
	}
}

// TestFloorGrantsRefuseTokens: the handlers refuse a token even if a guard
// let one through, and a call with no session. Kills: grantActor reading the
// session before the token.
func TestFloorGrantsRefuseTokens(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	// A signed-in user's session is on the context as well, so only the token
	// check can refuse.
	ctx := noteRequestToken(noteRequestSession(context.Background(), &Session{UserID: testSub}), &Token{ID: "t", Scope: db.TokenScopeProject, Name: "t", Role: db.CustomTokenRole})
	var body AddEgressGrantInput
	body.ProjectID, body.Body.Namespace = rig.project, "kube-system"
	if _, err := rig.api.AddGrant(ctx, &body); !isStatus(err, http.StatusForbidden) {
		t.Errorf("a token's grant: %v", err)
	}
	if _, err := rig.api.DeleteGrant(ctx, &EgressGrantInput{ProjectID: rig.project, EntryID: "0f1e2d3c-0000-4000-8000-000000000000"}); !isStatus(err, http.StatusForbidden) {
		t.Errorf("a token's remove: %v", err)
	}
	if _, err := rig.api.ListGrants(ctx, &EgressGrantsInput{ProjectID: rig.project}); !isStatus(err, http.StatusForbidden) {
		t.Errorf("a token's list: %v", err)
	}
	if _, err := rig.api.FloorList(ctx, nil); !isStatus(err, http.StatusForbidden) {
		t.Errorf("a token's floor list: %v", err)
	}
	// No session either.
	if _, err := rig.api.AddGrant(context.Background(), &body); !isStatus(err, http.StatusForbidden) {
		t.Errorf("an anonymous grant: %v", err)
	}
	if rig.rowCount() != 0 {
		t.Errorf("a refused call stored %d rows", rig.rowCount())
	}
}

// TestFloorGrantsShapesDuplicatesAndAudit: malformed fields are 422, a
// repeat is 409, another project's id is 404, the 65th entry is refused, a
// failing audit write stores nothing, and the remove finds only grants.
func TestFloorGrantsShapesDuplicatesAndAudit(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	for name, body := range map[string]string{
		"a namespace with a port":    `{"namespace":"kube-system","port":53}`,
		"a bad namespace":            `{"namespace":"Kube_System"}`,
		"a bad service":              `{"namespace":"kube-system","service":"Kube_DNS"}`,
		"a port out of range":        `{"namespace":"kube-system","service":"kube-dns","port":70000}`,
		"no namespace":               `{"service":"kube-dns"}`,
		"a cluster in a grant field": `{"namespace":"","service":"kube-dns"}`,
	} {
		if rec := rig.do(t, http.MethodPost, grantsPath(rig.project), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if rec := rig.postGrant(t, "kube-system", "", 0); rec.Code != http.StatusCreated {
		t.Fatal(rec.Body)
	}
	if rec := rig.postGrant(t, "kube-system", "", 0); rec.Code != http.StatusConflict {
		t.Errorf("a repeated grant = %d, want 409", rec.Code)
	}
	// The same target as an ordinary row and as a grant never collide: a
	// grant of a Service in the floor is its own row.
	if rec := rig.postGrant(t, "kube-system", "kube-dns", 0); rec.Code != http.StatusCreated {
		t.Errorf("a Service grant beside a namespace grant = %d", rec.Code)
	}
	other, _ := newUUID()
	if rec := rig.do(t, http.MethodPost, grantsPath(uuidString(other)), rig.grantBody("kube-system", "", 0)); rec.Code != http.StatusNotFound {
		t.Errorf("a grant for no project = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodGet, grantsPath(uuidString(other)), ""); rec.Code != http.StatusNotFound {
		t.Errorf("a list for no project = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodGet, grantsPath("not-a-uuid"), ""); rec.Code == http.StatusOK {
		t.Errorf("a list for a malformed project = %d", rec.Code)
	}
	// The remove finds only a project's own grants.
	rig.add(t, "namespace", "media", "", 0)
	var mediaID string
	for _, e := range rig.list(t) {
		if e.Namespace == "media" {
			mediaID = e.ID
		}
	}
	if rec := rig.do(t, http.MethodDelete, grantsPath(rig.project)+"/"+mediaID, ""); rec.Code != http.StatusNotFound {
		t.Errorf("the grant route removing an ordinary entry = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, grantsPath(rig.other)+"/"+mediaID, ""); rec.Code != http.StatusNotFound {
		t.Errorf("another project's remove = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, grantsPath(rig.project)+"/not-a-uuid", ""); rec.Code == http.StatusNoContent {
		t.Errorf("a malformed id removed something: %d", rec.Code)
	}
	// The audits.
	n, ni := rig.rowCount(), len(rig.instanceAuditLines())
	rig.store.failInstanceAudit = true
	if rec := rig.postGrant(t, "pai", "", 0); rec.Code != http.StatusInternalServerError {
		t.Errorf("a grant with a failing instance audit = %d, want 500", rec.Code)
	}
	rig.store.failInstanceAudit = false
	rig.store.failAudit = true
	if rec := rig.postGrant(t, "pai", "", 0); rec.Code != http.StatusInternalServerError {
		t.Errorf("a grant with a failing project audit = %d, want 500", rec.Code)
	}
	rig.store.failAudit = false
	if rig.rowCount() != n || len(rig.instanceAuditLines()) != ni {
		t.Errorf("a failed audit left rows: %d (was %d), %d instance audit rows (was %d)", rig.rowCount(), n, len(rig.instanceAuditLines()), ni)
	}
	// The entry cap counts grants.
	for i := rig.rowCount(); i < maxProjectEgress; i++ {
		id, _ := newUUID()
		pid, _ := parseProjectID(rig.project)
		rig.store.rows = append(rig.store.rows, sqlc.ProjectEgress{ID: id, ProjectID: pid, Kind: egressKindNamespace, Namespace: "ns" + string(rune('a'+i%26)) + string(rune('a'+i/26)), CreatedBy: testSub})
	}
	if rec := rig.postGrant(t, "registry", "", 0); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a grant past the cap = %d, want 422", rec.Code)
	}
}

// TestEgressFloorList: the Admin's picker marks the core and never lists its
// Services, warns on the grantable, and answers 503 while discovery is off.
// Kills: trusting the source's Core flag alone (a core namespace offered as
// grantable), no warning, the core's Services passed through.
func TestEgressFloorList(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	svc := egress.Service{Namespace: "kube-system", Name: "kube-dns", Type: "ClusterIP",
		Ports: []egress.Port{{Name: "dns-tcp", Port: 53, Protocol: "TCP", TargetPort: 53}}}
	rig.floor.list = []egress.FloorNamespace{
		{Name: "huddle", Services: nil},
		{Name: "kube-system", Services: []egress.Service{svc}},
		{Name: "huddle-go-dev", Core: true},
		// A source that forgot to mark the core must not make it grantable.
		{Name: "proj-media", Core: false, Services: []egress.Service{svc}},
	}
	rec := rig.do(t, http.MethodGet, AdminEgressFloorPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("floor list = %d: %s", rec.Code, rec.Body)
	}
	var out ListEgressFloorOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	by := map[string]FloorNamespaceView{}
	for _, n := range out.Body.Namespaces {
		by[n.Name] = n
	}
	for _, n := range []string{"huddle-go-dev", "proj-media"} {
		if v := by[n]; !v.Core || v.Grantable || v.Warning != "" || len(v.Services) != 0 {
			t.Errorf("%s = %+v, want core, not grantable, no warning, no Services", n, v)
		}
	}
	for _, n := range []string{"huddle", "kube-system"} {
		if v := by[n]; v.Core || !v.Grantable || v.Warning == "" {
			t.Errorf("%s = %+v, want grantable with a warning", n, v)
		}
	}
	if v := by["kube-system"]; len(v.Services) != 1 || v.Services[0].Name != "kube-dns" || !v.Services[0].Ports[0].Selectable {
		t.Errorf("kube-system's Services = %+v", v.Services)
	}
	for _, c := range []struct {
		err  error
		want int
	}{{errEgressDiscoveryOff, 503}, {egress.ErrNotSynced, 503}, {errors.New("boom"), 500}} {
		rig.floor.err = c.err
		if rec := rig.do(t, http.MethodGet, AdminEgressFloorPath, ""); rec.Code != c.want {
			t.Errorf("floor list with %v = %d, want %d", c.err, rec.Code, c.want)
		}
	}
	rig.api.floorSource = nil
	if rec := rig.do(t, http.MethodGet, AdminEgressFloorPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("floor list with no source = %d, want 503", rec.Code)
	}
}

// TestLaunchResolvesFloorGrants: a stored grant reaches discovery as a Floor
// entry, so the launch builds it as a grant and not as the floor it would
// otherwise be refused as. Kills: egressEntryOf dropping Floor.
func TestLaunchResolvesFloorGrants(t *testing.T) {
	t.Parallel()
	a, store, targets, project := launchRig(t, egress.Entry{Namespace: "media"})
	id, _ := newUUID()
	store.rows = append(store.rows, sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: egressKindNamespace, Namespace: "kube-system", FloorGrant: true, CreatedBy: testSub})
	targets.set(egress.Resolution{Rules: []egress.Rule{{Namespace: "kube-system", Whole: true, Floor: true}}}, nil)
	l, err := a.LaunchEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	targets.mu.Lock()
	resolved := targets.resolved
	targets.mu.Unlock()
	want := [][]egress.Entry{{{Namespace: "kube-system", Floor: true}, {Namespace: "media"}}}
	if !reflect.DeepEqual(resolved, want) && !reflect.DeepEqual(resolved, [][]egress.Entry{{{Namespace: "media"}, {Namespace: "kube-system", Floor: true}}}) {
		t.Errorf("resolved %+v, want %+v", resolved, want)
	}
	if len(l.Rules) != 1 || l.Rules[0].Namespace != "kube-system" || !l.Rules[0].Whole || !l.Rules[0].Floor {
		t.Errorf("rules = %+v, want the whole-namespace rule for kube-system, flagged as a floor grant for the driver", l.Rules)
	}
}

// IMM-2930: GET /admin/projects, the Admin's project picker.

// TestAdminProjectsListIsAdminOnly: an Organization Admin holds the project's
// own egress permissions and not InstallEgressGrants, so the route is 403 and
// names no project.
func TestAdminProjectsListIsAdminOnly(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.grant(egressRead, egressCreate, egressDelete)
	rec := rig.do(t, http.MethodGet, AdminProjectsPath, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("an Organization Admin's project list = %d, want 403: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), rig.project) {
		t.Errorf("the refusal names a project: %s", rec.Body)
	}
	rig.asAdmin()
	if rec := rig.do(t, http.MethodGet, AdminProjectsPath, ""); rec.Code != http.StatusOK {
		t.Errorf("the Admin's project list = %d, want 200: %s", rec.Code, rec.Body)
	}
}

// TestAdminProjectsListSorted: every project of every organization, by
// organization name then project name, with both names and both ids.
func TestAdminProjectsListSorted(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	orgZ, _ := newUUID()
	orgA, _ := newUUID()
	rig.store.projects = map[pgtype.UUID]sqlc.Project{}
	rig.store.orgNames = map[pgtype.UUID]string{orgZ: "Zeta", orgA: "Alpha"}
	want := []AdminProjectView{}
	for _, c := range []struct {
		org  pgtype.UUID
		name string
	}{{orgA, "alpha-one"}, {orgA, "beta"}, {orgA, "Zed"}, {orgZ, "aardvark"}, {orgZ, "zebra"}} {
		id, _ := newUUID()
		rig.store.projects[id] = sqlc.Project{ID: id, Name: c.name, OrganizationID: c.org}
		want = append(want, AdminProjectView{ID: uuidString(id), Name: c.name, OrganizationID: uuidString(c.org), OrganizationName: rig.store.orgNames[c.org]})
	}
	// Byte order, as the handler sorts: "Zed" before "alpha-one".
	want = []AdminProjectView{want[2], want[0], want[1], want[3], want[4]}
	for range 5 { // map order is random, so a handler that does not sort fails on some pass
		rec := rig.do(t, http.MethodGet, AdminProjectsPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("project list = %d: %s", rec.Code, rec.Body)
		}
		var got struct {
			Projects []AdminProjectView `json:"projects"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Projects, want) {
			t.Fatalf("projects = %+v, want %+v", got.Projects, want)
		}
	}
}

// TestAdminProjectsListEmptyAndFailure: no projects is an empty array (never
// null), and a store failure is a 500 that leaks nothing.
func TestAdminProjectsListEmptyAndFailure(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	rig.store.projects = map[pgtype.UUID]sqlc.Project{}
	if rec := rig.do(t, http.MethodGet, AdminProjectsPath, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"projects":[]`) {
		t.Errorf("empty list = %d %s, want 200 with an empty array", rec.Code, rec.Body)
	}
	rig.store.failProjects = true
	rec := rig.do(t, http.MethodGet, AdminProjectsPath, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("failing store = %d %s, want a 500 that does not repeat the cause", rec.Code, rec.Body)
	}
}

// TestAdminProjectsListSameNamedOrganizations: organization names are not
// unique (every personal organization is "Personal"), so a project of one must
// not interleave with a project of another that shares its name.
func TestAdminProjectsListSameNamedOrganizations(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.asAdmin()
	orgLow := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	orgHigh := pgtype.UUID{Bytes: [16]byte{2}, Valid: true}
	rig.store.orgNames = map[pgtype.UUID]string{orgLow: "Personal", orgHigh: "Personal"}
	rig.store.projects = map[pgtype.UUID]sqlc.Project{}
	for i, c := range []struct {
		org  pgtype.UUID
		name string
	}{{orgLow, "a"}, {orgHigh, "b"}, {orgLow, "c"}, {orgHigh, "d"}} {
		id := pgtype.UUID{Bytes: [16]byte{0xf0, byte(i)}, Valid: true}
		rig.store.projects[id] = sqlc.Project{ID: id, Name: c.name, OrganizationID: c.org}
	}
	for range 5 {
		rec := rig.do(t, http.MethodGet, AdminProjectsPath, "")
		var got struct {
			Projects []AdminProjectView `json:"projects"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		names, orgs := "", []string{}
		for _, p := range got.Projects {
			names += p.Name
			if len(orgs) == 0 || orgs[len(orgs)-1] != p.OrganizationID {
				orgs = append(orgs, p.OrganizationID)
			}
		}
		if names != "acbd" || len(orgs) != 2 {
			t.Fatalf("projects = %s in %d runs of organizations, want acbd in 2: same-named organizations interleaved", names, len(orgs))
		}
	}
}
