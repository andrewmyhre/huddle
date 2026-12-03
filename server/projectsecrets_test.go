package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The project secrets API (IMM-2461) over an in-memory store, through a
// router with the permissions cmd/huddle-go registers the routes with
// (cmd/huddle-go/projectsecrets_test.go pins them). The Postgres half
// (the SQL, the lock, the cascade) is projectsecrets_db_test.go, which runs
// only where HUDDLE_TEST_DATABASE_URL is set (CI).

// secretValue is the value the tests set. It looks like nothing in
// particular, and the name it is set under (TV_URL) matches none of the
// harness's credential name patterns, so only value-based redaction can
// catch it.
const secretValue = "http://tv.media.svc:8989/k/7f3a9c41e2"

var (
	secretsCreate = Permission{Resource: Secrets, Verb: Create}
	secretsDelete = Permission{Resource: Secrets, Verb: Delete}
)

type memSecretRow struct {
	id                   pgtype.UUID
	project              pgtype.UUID
	name                 string
	ciphertext           []byte
	createdBy, updatedBy string
	createdAt, updatedAt time.Time
}

// memSecretStore is projectSecretStore in memory. A transaction works on a
// copy that replaces the state only when fn returns nil, as a rollback
// would leave it.
type memSecretStore struct {
	mu       sync.Mutex
	projects map[pgtype.UUID]sqlc.Project
	rows     []memSecretRow
	audit    []sqlc.ProjectAuditEvent
	// failAudit makes InsertProjectAuditEvent fail.
	failAudit bool
	// failValues makes ListProjectSecretValues fail.
	failValues bool
}

func (m *memSecretStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (m *memSecretStore) ListProjectSecretNames(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectSecretNamesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListProjectSecretNamesRow
	for _, r := range m.rows {
		if r.project == project {
			out = append(out, sqlc.ListProjectSecretNamesRow{ID: r.id, Name: r.name, CreatedBy: r.createdBy, UpdatedBy: r.updatedBy,
				CreatedAt: pgtype.Timestamptz{Time: r.createdAt, Valid: true}, UpdatedAt: pgtype.Timestamptz{Time: r.updatedAt, Valid: true}})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memSecretStore) ListProjectSecretValues(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectSecretValuesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failValues {
		return nil, errors.New("store down")
	}
	var out []sqlc.ListProjectSecretValuesRow
	for _, r := range m.rows {
		if r.project == project {
			out = append(out, sqlc.ListProjectSecretValuesRow{ID: r.id, Name: r.name, ValueCiphertext: r.ciphertext})
		}
	}
	return out, nil
}

func (m *memSecretStore) ListProjectAuditEvents(_ context.Context, arg sqlc.ListProjectAuditEventsParams) ([]sqlc.ProjectAuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProjectAuditEvent
	for i := len(m.audit) - 1; i >= 0 && len(out) < int(arg.RowLimit); i-- {
		if e := m.audit[i]; e.ProjectID == arg.ProjectID && e.Kind == arg.Kind {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *memSecretStore) inTx(_ context.Context, fn func(projectSecretTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memSecretTx{m: m, rows: append([]memSecretRow(nil), m.rows...), audit: append([]sqlc.ProjectAuditEvent(nil), m.audit...)}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit = tx.rows, tx.audit
	return nil
}

type memSecretTx struct {
	m     *memSecretStore
	rows  []memSecretRow
	audit []sqlc.ProjectAuditEvent
}

func (t *memSecretTx) LockProjectForSecrets(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	p, ok := t.m.projects[id]
	if !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return p.OrganizationID, nil
}

func (t *memSecretTx) GetProjectSecretID(_ context.Context, arg sqlc.GetProjectSecretIDParams) (pgtype.UUID, error) {
	for _, r := range t.rows {
		if r.project == arg.ProjectID && r.name == arg.Name {
			return r.id, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (t *memSecretTx) CountProjectSecrets(_ context.Context, project pgtype.UUID) (int64, error) {
	var n int64
	for _, r := range t.rows {
		if r.project == project {
			n++
		}
	}
	return n, nil
}

func (t *memSecretTx) InsertProjectSecret(_ context.Context, arg sqlc.InsertProjectSecretParams) error {
	now := time.Now()
	t.rows = append(t.rows, memSecretRow{id: arg.ID, project: arg.ProjectID, name: arg.Name, ciphertext: arg.ValueCiphertext,
		createdBy: arg.CreatedBy, updatedBy: arg.CreatedBy, createdAt: now, updatedAt: now})
	return nil
}

func (t *memSecretTx) ReplaceProjectSecret(_ context.Context, arg sqlc.ReplaceProjectSecretParams) (int64, error) {
	for i := range t.rows {
		if t.rows[i].id == arg.ID && t.rows[i].project == arg.ProjectID {
			t.rows[i].ciphertext, t.rows[i].updatedBy, t.rows[i].updatedAt = arg.ValueCiphertext, arg.UpdatedBy, time.Now()
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memSecretTx) DeleteProjectSecret(_ context.Context, arg sqlc.DeleteProjectSecretParams) (int64, error) {
	for i, r := range t.rows {
		if r.project == arg.ProjectID && r.name == arg.Name {
			t.rows = append(t.rows[:i:i], t.rows[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memSecretTx) InsertProjectAuditEvent(_ context.Context, arg sqlc.InsertProjectAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ID: arg.ID, ProjectID: arg.ProjectID, Actor: arg.Actor, Kind: arg.Kind,
		Action: arg.Action, Subject: arg.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

// everything is every byte the store holds, for the plaintext checks.
func (m *memSecretStore) everything() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, r := range m.rows {
		fmt.Fprintf(&b, "%s %s %s %s\n", r.name, r.ciphertext, r.createdBy, r.updatedBy)
	}
	for _, e := range m.audit {
		fmt.Fprintf(&b, "%s %s %s %s\n", e.Actor, e.Kind, e.Action, e.Subject)
	}
	return b.String()
}

type secretRig struct {
	store   *memSecretStore
	api     *ProjectSecretAPI
	authz   *domainGrants
	h       http.Handler
	logs    *lockedLog
	project string
	other   string
	bodies  []string
}

func testBox(t *testing.T) *secretbox.Box {
	t.Helper()
	key := make([]byte, secretbox.KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newSecretRig(t *testing.T) *secretRig {
	t.Helper()
	rig := &secretRig{store: &memSecretStore{projects: map[pgtype.UUID]sqlc.Project{}}, authz: &domainGrants{}, logs: &lockedLog{}}
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*string{&rig.project, &rig.other} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.store.projects[id] = sqlc.Project{ID: id, OrganizationID: org}
		*p = uuidString(id)
	}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = &ProjectSecretAPI{store: rig.store, box: testBox(t), authz: rig.authz, log: log}
	rig.grant(secretsCreate, secretsPatch, secretsDelete, projectsRead)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectSecretsPath, InProject(projectsRead)), rig.api.List),
		Register(r, op(http.MethodPut, ProjectSecretPath, InProject(secretsCreate)), rig.api.Set),
		Register(r, op(http.MethodDelete, ProjectSecretPath, InProject(secretsDelete)), rig.api.Delete),
		Register(r, op(http.MethodGet, ProjectAuditEventsPath, InProject(projectsRead)), rig.api.AuditEvents),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	t.Cleanup(func() {
		all := strings.Join(rig.bodies, "\n") + rig.logs.String() + rig.store.everything()
		if strings.Contains(all, secretValue) {
			t.Error("a secret value was served, logged or stored in plain text")
		}
	})
	return rig
}

// grant sets the caller's permissions in rig.project to exactly perms.
func (rig *secretRig) grant(perms ...Permission) { rig.authz.set(grantsIn(rig.project, perms...)) }

func (rig *secretRig) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

func secretPath(project, name string) string {
	return strings.NewReplacer("{"+ProjectIDParam+"}", project, "{name}", name).Replace(ProjectSecretPath)
}

func secretsPath(tmpl, project string) string {
	return strings.Replace(tmpl, "{"+ProjectIDParam+"}", project, 1)
}

func valueBody(v string) string {
	b, _ := json.Marshal(map[string]string{"value": v})
	return string(b)
}

func (rig *secretRig) set(t *testing.T, name, value string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, http.MethodPut, secretPath(rig.project, name), valueBody(value))
}

func (rig *secretRig) names(t *testing.T) []ProjectSecret {
	t.Helper()
	rec := rig.do(t, http.MethodGet, secretsPath(ProjectSecretsPath, rig.project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectSecretsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Secrets
}

func (rig *secretRig) audit(t *testing.T) []string {
	t.Helper()
	rec := rig.do(t, http.MethodGet, secretsPath(ProjectAuditEventsPath, rig.project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("audit = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectAuditEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range out.Body.Events {
		got = append(got, e.Actor+" "+e.Kind+" "+e.Action+" "+e.Subject)
	}
	return got
}

func (rig *secretRig) launchEnv(t *testing.T, project string) map[string]string {
	t.Helper()
	var id pgtype.UUID
	if err := id.Scan(project); err != nil {
		t.Fatal(err)
	}
	env, err := rig.api.LaunchEnv(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// TestProjectSecretsAreWriteOnly: set, replace, list, audit and delete,
// and no answer, log line, audit row or stored byte carries the value
// (the rig's cleanup checks all of them). Only LaunchEnv opens it.
func TestProjectSecretsAreWriteOnly(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	rec := rig.set(t, "TV_URL", secretValue)
	if rec.Code != http.StatusOK {
		t.Fatalf("set = %d: %s", rec.Code, rec.Body)
	}
	var set SetProjectSecretOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &set.Body); err != nil {
		t.Fatal(err)
	}
	if !set.Body.Created || set.Body.Secret.Name != "TV_URL" || !set.Body.Secret.ValueSet || set.Body.Secret.CreatedBy != testSub {
		t.Errorf("set answered %+v", set.Body)
	}
	if strings.Contains(rec.Body.String(), `"value"`) {
		t.Errorf("set answer has a value field: %s", rec.Body)
	}
	if got := rig.launchEnv(t, rig.project); got["TV_URL"] != secretValue || len(got) != 1 {
		t.Errorf("launch env = %v, want TV_URL only", keysOf(got))
	}
	rec = rig.set(t, "TV_URL", secretValue+"-2")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"created":false`) {
		t.Fatalf("replace = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.launchEnv(t, rig.project)["TV_URL"]; got != secretValue+"-2" {
		t.Error("replace did not change the launch value")
	}
	if s := rig.names(t); len(s) != 1 || s[0].Name != "TV_URL" || !s[0].ValueSet {
		t.Errorf("list = %+v", s)
	}
	if rec := rig.do(t, http.MethodDelete, secretPath(rig.project, "TV_URL"), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if s := rig.names(t); len(s) != 0 {
		t.Errorf("list after delete = %+v", s)
	}
	want := []string{testSub + " secret delete TV_URL", testSub + " secret replace TV_URL", testSub + " secret set TV_URL"}
	if got := rig.audit(t); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("audit = %q, want %q", got, want)
	}
	for _, line := range []string{"project secret set", "project secret replaced", "project secret deleted"} {
		if !strings.Contains(rig.logs.String(), line) {
			t.Errorf("no %q log line", line)
		}
	}
}

// TestProjectSecretKeepsLineBreaks (IMM-2611): a multi-line value, such as a
// PEM key, is stored and delivered to the launch byte for byte. The server
// keeps LF, CRLF, leading and trailing whitespace as they were sent, and the
// value never reaches a log line.
func TestProjectSecretKeepsLineBreaks(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	const body = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7"
	pem := "-----BEGIN PRIVATE KEY-----\n" + body + "\nabc+/xyz==\n-----END PRIVATE KEY-----\n"
	cases := map[string]string{
		"GITHUB_APP_PRIVATE_KEY": pem,
		"PEM_CRLF":               strings.ReplaceAll(pem, "\n", "\r\n"),
		"PEM_NO_FINAL_NEWLINE":   strings.TrimSuffix(pem, "\n"),
		"PEM_SPACED_ENDS":        "  " + pem + "\n\n",
	}
	for name, value := range cases {
		if rec := rig.set(t, name, value); rec.Code != http.StatusOK {
			t.Fatalf("set %s = %d: %s", name, rec.Code, rec.Body)
		}
	}
	got := rig.launchEnv(t, rig.project)
	for name, want := range cases {
		if got[name] != want {
			t.Errorf("launch env %s = %q, want %q", name, got[name], want)
		}
	}
	if strings.Contains(rig.logs.String(), body) {
		t.Error("a logged line carries the key body")
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestProjectSecretRefusalsCarryNoValue: every refused name and value is
// 422, nothing is stored, and the answer never quotes the value (the
// cleanup), including a value too long for the API.
func TestProjectSecretRefusalsCarryNoValue(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	for name, c := range map[string]struct{ name, value string }{
		"lower case":     {"tv_url", secretValue},
		"digit first":    {"1TV", secretValue},
		"dash":           {"TV-URL", secretValue},
		"65 characters":  {strings.Repeat("A", 65), secretValue},
		"HUDDLE_ prefix": {"HUDDLE_SECRET_NAMES", secretValue},
		"HUDDLE_ hub":    {"HUDDLE_HUB_TOKEN", secretValue},
		"ANTHROPIC_":     {"ANTHROPIC_API_KEY", secretValue},
		"CLAUDE_":        {"CLAUDE_CONFIG_DIR", secretValue},
		"LD_":            {"LD_PRELOAD", secretValue},
		"HOME":           {"HOME", secretValue},
		"PATH":           {"PATH", secretValue},
		"NODE_OPTIONS":   {"NODE_OPTIONS", secretValue},
		"NODE_PATH":      {"NODE_PATH", secretValue},
		"empty value":    {"TV_URL", ""},
		"long value":     {"TV_URL", secretValue + strings.Repeat("x", maxSecretValue)},
		"NUL in value":   {"TV_URL", secretValue + "\x00"},
	} {
		rec := rig.set(t, c.name, c.value)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: set = %d: %s", name, rec.Code, rec.Body)
		}
	}
	// The longest value allowed is stored.
	if rec := rig.set(t, "LONGEST", strings.Repeat("y", maxSecretValue)); rec.Code != http.StatusOK {
		t.Errorf("an 8192-byte value = %d: %s", rec.Code, rec.Body)
	}
	if s := rig.names(t); len(s) != 1 || s[0].Name != "LONGEST" {
		t.Errorf("stored after the refusals: %+v", s)
	}
	// Not reachable over JSON (the decoder replaces bad bytes), so the
	// rule itself.
	if err := validateSecretValue("ok\xffvalue"); err == nil {
		t.Error("a value that is not UTF-8 passed")
	}
	// A name that is fine passes, starting with an underscore too.
	for _, n := range []string{"TV_URL", "_X", "A", "X" + strings.Repeat("9", 63), "MY_HUDDLE_KEY"} {
		if err := validateSecretName(n); err != nil {
			t.Errorf("%s refused: %v", n, err)
		}
	}
}

// TestProjectSecretLimit: a project holds at most 50; at 50 a replace is
// still allowed and a 51st is 422, and other projects do not count.
func TestProjectSecretLimit(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	for i := 0; i < maxProjectSecrets; i++ {
		if rec := rig.set(t, fmt.Sprintf("S%02d", i), secretValue); rec.Code != http.StatusOK {
			t.Fatalf("secret %d = %d: %s", i, rec.Code, rec.Body)
		}
	}
	if rec := rig.set(t, "S00", secretValue+"x"); rec.Code != http.StatusOK {
		t.Errorf("replace at the limit = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.set(t, "ONE_TOO_MANY", secretValue); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a 51st secret = %d: %s", rec.Code, rec.Body)
	}
	rig.authz.set(grantsIn(rig.other, secretsCreate))
	if rec := rig.do(t, http.MethodPut, secretPath(rig.other, "S00"), valueBody(secretValue)); rec.Code != http.StatusOK {
		t.Errorf("another project's first secret = %d: %s", rec.Code, rec.Body)
	}
}

// TestProjectSecretPermissions: each route's own permission, and the
// replace's extra Secrets: Patch, which leaves the stored value and the
// audit as they were when it is missing.
func TestProjectSecretPermissions(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	if rec := rig.set(t, "TV_URL", secretValue); rec.Code != http.StatusOK {
		t.Fatalf("set = %d: %s", rec.Code, rec.Body)
	}
	// Create only: a new name is fine, a replace is 403.
	rig.grant(secretsCreate, projectsRead)
	if rec := rig.set(t, "MOVIES_URL", secretValue); rec.Code != http.StatusOK {
		t.Errorf("create with Secrets: Create = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.set(t, "TV_URL", "replaced-without-patch"); rec.Code != http.StatusForbidden {
		t.Errorf("replace without Secrets: Patch = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.launchEnv(t, rig.project)["TV_URL"]; got != secretValue {
		t.Error("a refused replace changed the value")
	}
	if got := rig.audit(t); len(got) != 2 {
		t.Errorf("audit after a refused replace = %q, want the two sets", got)
	}
	// Nothing: every route is refused by the guard.
	rig.grant()
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"list":   rig.do(t, http.MethodGet, secretsPath(ProjectSecretsPath, rig.project), ""),
		"audit":  rig.do(t, http.MethodGet, secretsPath(ProjectAuditEventsPath, rig.project), ""),
		"set":    rig.set(t, "NEW_NAME", secretValue),
		"delete": rig.do(t, http.MethodDelete, secretPath(rig.project, "TV_URL"), ""),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with no permission = %d: %s", name, rec.Code, rec.Body)
		}
	}
	// Projects: Read alone lists names and the audit, and changes nothing.
	rig.grant(projectsRead)
	if s := rig.names(t); len(s) != 2 {
		t.Errorf("list with Projects: Read = %+v", s)
	}
	if rec := rig.do(t, http.MethodDelete, secretPath(rig.project, "TV_URL"), ""); rec.Code != http.StatusForbidden {
		t.Errorf("delete with Projects: Read = %d", rec.Code)
	}
	// Permission in another project does not reach this one.
	rig.authz.set(grantsIn(rig.other, secretsCreate, secretsPatch, secretsDelete, projectsRead))
	if rec := rig.set(t, "TV_URL", "other-project-grant"); rec.Code != http.StatusForbidden {
		t.Errorf("set with another project's grant = %d", rec.Code)
	}
	// A caller with no session (a project token) is refused by the handler
	// even if a route's permission ever let one through.
	if _, err := rig.api.Set(context.Background(), &SetProjectSecretInput{ProjectID: rig.project, Name: "X_URL"}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Set without a session = %v", err)
	}
	if _, err := rig.api.Delete(context.Background(), &ProjectSecretInput{ProjectID: rig.project, Name: "TV_URL"}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Delete without a session = %v", err)
	}
}

// TestProjectSecretNotFound: an unknown project and an unknown name are
// 404, and a delete never reaches another project's secret of that name.
func TestProjectSecretNotFound(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	rig.authz.set(grantsIn(rig.other, secretsCreate, secretsPatch))
	if rec := rig.do(t, http.MethodPut, secretPath(rig.other, "TV_URL"), valueBody(secretValue)); rec.Code != http.StatusOK {
		t.Fatalf("set in other = %d: %s", rec.Code, rec.Body)
	}
	rig.grant(secretsCreate, secretsDelete, projectsRead)
	if rec := rig.do(t, http.MethodDelete, secretPath(rig.project, "TV_URL"), ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete of a name only another project has = %d", rec.Code)
	}
	if got := rig.launchEnv(t, rig.other)["TV_URL"]; got != secretValue {
		t.Error("the other project's secret was touched")
	}
	missing, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.authz.set(grantsIn(uuidString(missing), secretsCreate, projectsRead))
	if rec := rig.do(t, http.MethodPut, secretPath(uuidString(missing), "TV_URL"), valueBody(secretValue)); rec.Code != http.StatusNotFound {
		t.Errorf("set in a project that does not exist = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodGet, secretsPath(ProjectSecretsPath, uuidString(missing)), ""); rec.Code != http.StatusNotFound {
		t.Errorf("list of a project that does not exist = %d", rec.Code)
	}
}

// TestProjectSecretAuditIsTheSameTransaction: when the audit row cannot
// be written the change is not kept either.
func TestProjectSecretAuditIsTheSameTransaction(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	if rec := rig.set(t, "TV_URL", secretValue); rec.Code != http.StatusOK {
		t.Fatalf("set = %d", rec.Code)
	}
	rig.store.failAudit = true
	if rec := rig.set(t, "MOVIES_URL", secretValue); rec.Code != http.StatusInternalServerError {
		t.Errorf("set with the audit failing = %d", rec.Code)
	}
	if rec := rig.set(t, "TV_URL", "replaced-but-not-audited"); rec.Code != http.StatusInternalServerError {
		t.Errorf("replace with the audit failing = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodDelete, secretPath(rig.project, "TV_URL"), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("delete with the audit failing = %d", rec.Code)
	}
	rig.store.failAudit = false
	env := rig.launchEnv(t, rig.project)
	if len(env) != 1 || env["TV_URL"] != secretValue {
		t.Errorf("after the failed writes the launch env is %v, want TV_URL with its first value", keysOf(env))
	}
}

// TestProjectSecretBoundToItsRow: the ciphertext is bound to its row's id,
// so a value copied onto another row does not open there (and the launch
// is refused rather than started without it), and the stored bytes are not
// the plain value.
func TestProjectSecretBoundToItsRow(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	for _, n := range []string{"TV_URL", "MOVIES_URL"} {
		if rec := rig.set(t, n, secretValue+n); rec.Code != http.StatusOK {
			t.Fatalf("set %s = %d", n, rec.Code)
		}
	}
	rig.store.mu.Lock()
	if bytes.Contains(rig.store.rows[0].ciphertext, []byte(secretValue)) {
		t.Error("the stored ciphertext holds the plain value")
	}
	rig.store.rows[1].ciphertext = rig.store.rows[0].ciphertext
	rig.store.mu.Unlock()
	var id pgtype.UUID
	if err := id.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	_, err := rig.api.LaunchEnv(context.Background(), id)
	var bad errSecretUnopenable
	if !errors.As(err, &bad) || bad.name != rig.store.rows[1].name {
		t.Fatalf("launch env with a moved ciphertext = %v, want errSecretUnopenable for %s", err, rig.store.rows[1].name)
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Error("the error quotes the value")
	}
	// Another key does not open it either.
	other := &ProjectSecretAPI{store: rig.store, box: testBox(t)}
	rig.store.mu.Lock()
	rig.store.rows = rig.store.rows[:1]
	rig.store.mu.Unlock()
	if _, err := other.LaunchEnv(context.Background(), id); !errors.As(err, &bad) {
		t.Errorf("launch env under another key = %v", err)
	}
}

// TestProjectSecretReplaceFailsClosed: with no authorizer the replace's own
// Secrets: Patch check says no.
func TestProjectSecretReplaceFailsClosed(t *testing.T) {
	t.Parallel()
	rig := newSecretRig(t)
	if rec := rig.set(t, "TV_URL", secretValue); rec.Code != http.StatusOK {
		t.Fatalf("set = %d", rec.Code)
	}
	rig.api.authz = nil
	if rec := rig.set(t, "TV_URL", "replaced-with-no-authorizer"); rec.Code != http.StatusForbidden {
		t.Errorf("replace with no authorizer = %d", rec.Code)
	}
	if rec := rig.set(t, "MOVIES_URL", secretValue); rec.Code != http.StatusOK {
		t.Errorf("a new name with no authorizer = %d (only the replace needs it)", rec.Code)
	}
}

// TestProjectSecretReservedNames: each name that would change how the
// harness runs, its TLS checks, its proxy or its shells is refused, the
// upper-case ones by the reserved rule itself rather than the pattern, and
// the lower-case proxy names by the pattern before it.
func TestProjectSecretReservedNames(t *testing.T) {
	t.Parallel()
	for _, n := range []string{
		"HOME", "PATH", "NODE_OPTIONS", "NODE_PATH",
		"NODE_TLS_REJECT_UNAUTHORIZED", "NODE_EXTRA_CA_CERTS", "NODE_DEBUG",
		"SSL_CERT_FILE", "SSL_CERT_DIR",
		"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY",
		"BASH_ENV", "ENV",
	} {
		err := validateSecretName(n)
		if err == nil || !strings.Contains(err.Error(), "is reserved") {
			t.Errorf("%s: %v, want the reserved refusal", n, err)
		}
	}
	for _, n := range []string{"https_proxy", "http_proxy", "all_proxy", "no_proxy"} {
		if !reservedSecretNames[n] {
			t.Errorf("%s is not in the reserved set", n)
		}
		if validateSecretName(n) == nil {
			t.Errorf("%s passed", n)
		}
	}
	// A near miss is fine.
	for _, n := range []string{"ENVIRONMENT", "MY_HTTPS_PROXY_HOST", "SSL_CERT"} {
		if err := validateSecretName(n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
}

// TestProjectSecretBoundToItsProjectAndName: the sealed value is bound to
// its project and its name as well as its row id, so a row moved to
// another project or renamed does not open.
func TestProjectSecretBoundToItsProjectAndName(t *testing.T) {
	t.Parallel()
	for _, move := range []string{"project", "name"} {
		t.Run(move, func(t *testing.T) {
			rig := newSecretRig(t)
			if rec := rig.set(t, "TV_URL", secretValue); rec.Code != http.StatusOK {
				t.Fatalf("set = %d", rec.Code)
			}
			var id pgtype.UUID
			if err := id.Scan(rig.project); err != nil {
				t.Fatal(err)
			}
			if env, err := rig.api.LaunchEnv(context.Background(), id); err != nil || env["TV_URL"] != secretValue {
				t.Fatalf("before the move: %v", err)
			}
			launch := id
			rig.store.mu.Lock()
			switch move {
			case "project":
				other := id
				other.Bytes[15] ^= 1
				rig.store.rows[0].project = other
				launch = other
			case "name":
				rig.store.rows[0].name = "MOVIES_URL"
			}
			rig.store.mu.Unlock()
			_, err := rig.api.LaunchEnv(context.Background(), launch)
			var bad errSecretUnopenable
			if !errors.As(err, &bad) {
				t.Errorf("launch env after moving the row's %s = %v, want errSecretUnopenable", move, err)
			}
		})
	}
	// The encoding is versioned and holds all three parts.
	var a, b pgtype.UUID
	a.Bytes[0], b.Bytes[0] = 1, 2
	aad := secretAAD(a, b, "N")
	if !bytes.HasPrefix(aad, []byte(secretAADVersion)) || len(aad) != len(secretAADVersion)+33 {
		t.Errorf("aad = %q", aad)
	}
}
