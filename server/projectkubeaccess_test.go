package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// A project's Kubernetes API subject (IMM-2763): a read-only route through the
// router with the allow-list's read permission.

// fakeAccounts records the ServiceAccount deletes.
type fakeAccounts struct {
	mu      sync.Mutex
	removed []string
	failDel error
}

func (f *fakeAccounts) RemoveServiceAccount(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, p)
	return f.failDel
}

func kubeSubjectRig(t *testing.T, ns string, endpoint bool) (*egressRig, func() (int, ProjectKubeAccess)) {
	t.Helper()
	rig := newEgressRig(t)
	api := NewProjectKubeAccessAPI(ns, endpoint)
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	if err := Register(r, op(http.MethodGet, ProjectKubeAccessPath, InProject(egressRead)), api.Get); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, log)
	return rig, func() (int, ProjectKubeAccess) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, strings.Replace(ProjectKubeAccessPath, "{"+ProjectIDParam+"}", rig.project, 1), nil)
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
		h.ServeHTTP(rec, req)
		var out ProjectKubeAccess
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("%v: %s", err, rec.Body)
			}
		}
		return rec.Code, out
	}
}

// TestProjectKubeAccessNamesTheSubject: the answer names the account and the
// RBAC subject to bind, from the agents namespace and the project id.
func TestProjectKubeAccessNamesTheSubject(t *testing.T) {
	t.Parallel()
	rig, get := kubeSubjectRig(t, "huddle-go-agents", true)
	code, got := get()
	want := ProjectKubeAccess{
		Subject:        "system:serviceaccount:huddle-go-agents:proj-" + rig.project,
		Namespace:      "huddle-go-agents",
		ServiceAccount: "proj-" + rig.project,
		APIServer:      true,
	}
	if code != http.StatusOK || got != want {
		t.Fatalf("got %d %+v, want %+v", code, got, want)
	}
}

// TestProjectKubeAccessWithoutRuntime: under the local runtime there is no
// namespace and so no subject, and the unset endpoint is reported.
func TestProjectKubeAccessWithoutRuntime(t *testing.T) {
	t.Parallel()
	rig, get := kubeSubjectRig(t, "", false)
	code, got := get()
	if code != http.StatusOK || got.Subject != "" || got.Namespace != "" || got.APIServer || got.ServiceAccount != "proj-"+rig.project {
		t.Fatalf("got %d %+v", code, got)
	}
}

// TestProjectKubeAccessNeedsRead: a caller without ProjectEgress Read is refused.
func TestProjectKubeAccessNeedsRead(t *testing.T) {
	t.Parallel()
	rig, get := kubeSubjectRig(t, "huddle-go-agents", true)
	rig.grant(egressCreate, egressDelete)
	if code, _ := get(); code != http.StatusForbidden {
		t.Errorf("read without Read = %d, want 403", code)
	}
	rig.grant(egressRead)
	if code, _ := get(); code != http.StatusOK {
		t.Errorf("read with Read = %d, want 200", code)
	}
}

// TestSessionContextNamesTheProjectServiceAccount (IMM-2763 with IMM-2766):
// under the Kubernetes runtime a launch's session.md names the subject its pod
// runs as, from the agents namespace and the project's id; without a
// namespace (the local runtime) the file says no Kubernetes access.
func TestSessionContextNamesTheProjectServiceAccount(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithKubeNamespace("huddle-go-agents")
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := rig.launcher.all()[0].spec.Env[SessionContextEnv]
	want := "Kubernetes access: you run in a pod as system:serviceaccount:huddle-go-agents:proj-" + rig.project + "."
	if !strings.Contains(got, want) {
		t.Errorf("session.md lacks %q:\n%s", want, got)
	}
	// A resume names it again.
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	if s := rig.launcher.all(); len(s) != 2 || !strings.Contains(s[1].spec.Env[SessionContextEnv], want) {
		t.Errorf("the resumed launch's session.md lacks %q", want)
	}
}

func TestSessionContextWithoutAKubernetesRuntime(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	got := rig.launcher.all()[0].spec.Env[SessionContextEnv]
	if got == "" || strings.Contains(got, "system:serviceaccount") {
		t.Errorf("session.md = %q, want one with no ServiceAccount subject", got)
	}
}
