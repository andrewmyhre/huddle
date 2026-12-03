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
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Kubernetes tab's route (IMM-2964): the subject, the API server rule and
// the grants, through the router with the allow-list's read permission.

type kubernetesRig struct {
	*egressRig
	h   http.Handler
	api *ProjectKubeAccessAPI
}

// downProjects is a project store that fails.
type downProjects struct{}

func (downProjects) GetProject(context.Context, pgtype.UUID) (sqlc.Project, error) {
	return sqlc.Project{}, errors.New("store down")
}

func newKubernetesRig(t *testing.T, ns string, endpoint bool, grants func(context.Context, string, string) ([]KubeGrant, error)) *kubernetesRig {
	t.Helper()
	rig := newEgressRig(t)
	api := NewProjectKubeAccessAPI(ns, endpoint).WithGrants(rig.store, grants)
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	if err := Register(r, op(http.MethodGet, ProjectKubernetesPath, InProject(egressRead)), api.GetKubernetes); err != nil {
		t.Fatal(err)
	}
	return &kubernetesRig{egressRig: rig, h: mustBuild(t, r, log), api: api}
}

func (k *kubernetesRig) get(t *testing.T, project string) (int, ProjectKubernetes, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, strings.Replace(ProjectKubernetesPath, "{"+ProjectIDParam+"}", project, 1), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	k.h.ServeHTTP(rec, req)
	var out ProjectKubernetes
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
	}
	return rec.Code, out, rec.Body.String()
}

func argoRB(ns, name string, labels, ann map[string]string, subs ...rbacv1.Subject) *rbacv1.RoleBinding {
	b := rb(ns, name, "ClusterRole", "view", subs...)
	b.Labels, b.Annotations = labels, ann
	return b
}

// TestProjectKubernetesGrantsAndArgo: through the real reader over the fake
// clientset, the route lists this project's bindings (RoleBinding and
// ClusterRoleBinding, direct and through a group) with the role and binding
// parts and the ArgoCD flag from the label or the annotation, and leaves out
// another project's binding. Kills: matching on any account, swapping role
// kind and name, dropping either ArgoCD marker or treating an empty label as
// one, flagging ClusterRoleBindings wrongly.
func TestProjectKubernetesGrantsAndArgo(t *testing.T) {
	t.Parallel()
	var reader *KubeBindingReader
	k := newKubernetesRig(t, "agents", true, func(ctx context.Context, ns, name string) ([]KubeGrant, error) {
		return reader.Grants(ctx, ns, name)
	})
	me := sa("agents", "proj-"+k.project)
	cs := fake.NewClientset(
		argoRB("media", "by-label", map[string]string{"argocd.argoproj.io/instance": "media"}, nil, me),
		argoRB("apps", "by-annotation", nil, map[string]string{"argocd.argoproj.io/tracking-id": "apps:rbac.authorization.k8s.io/RoleBinding:apps/x"}, me),
		argoRB("lab", "by-hand", map[string]string{"argocd.argoproj.io/instance": ""}, nil, me),
		argoRB("lab", "via-group", nil, nil, grp("system:serviceaccounts:agents")),
		argoRB("lab", "someone-else", nil, nil, sa("agents", "proj-other")),
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "all-view"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "view"}, Subjects: []rbacv1.Subject{me}},
	)
	reader = NewKubeBindingReader(cs)

	code, got, body := k.get(t, k.project)
	if code != http.StatusOK || got.RolesUnknown {
		t.Fatalf("got %d %s", code, body)
	}
	want := []KubeGrant{
		{ClusterWide: true, RoleKind: "ClusterRole", RoleName: "view", BindingKind: "ClusterRoleBinding", Binding: "all-view"},
		{Namespace: "apps", RoleKind: "ClusterRole", RoleName: "view", BindingKind: "RoleBinding", Binding: "by-annotation", ArgoCD: true},
		{Namespace: "lab", RoleKind: "ClusterRole", RoleName: "view", BindingKind: "RoleBinding", Binding: "by-hand"},
		{Namespace: "lab", RoleKind: "ClusterRole", RoleName: "view", BindingKind: "RoleBinding", Binding: "via-group", ViaGroup: "system:serviceaccounts:agents"},
		{Namespace: "media", RoleKind: "ClusterRole", RoleName: "view", BindingKind: "RoleBinding", Binding: "by-label", ArgoCD: true},
	}
	if len(got.Grants) != len(want) {
		t.Fatalf("grants = %+v, want %+v", got.Grants, want)
	}
	for i := range want {
		if got.Grants[i] != want[i] {
			t.Errorf("grant %d = %+v, want %+v", i, got.Grants[i], want[i])
		}
	}
	if got.Subject != "system:serviceaccount:agents:proj-"+k.project || got.ServiceAccount != "proj-"+k.project || got.Namespace != "agents" || !got.APIServer {
		t.Errorf("subject fields: %+v", got)
	}
}

// TestProjectKubernetesUnknownAndNone: a failed read says roles_unknown and
// lists nothing; no reader at all says the same; an empty read is "none" with
// roles_unknown false, and the grants are [] rather than null. Kills: an error
// reported as none, none reported as unknown, a null grants array.
func TestProjectKubernetesUnknownAndNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		read    func(context.Context, string, string) ([]KubeGrant, error)
		unknown bool
	}{
		"read fails": {func(context.Context, string, string) ([]KubeGrant, error) { return nil, errors.New("forbidden") }, true},
		"no reader":  {nil, true},
		"none":       {func(context.Context, string, string) ([]KubeGrant, error) { return nil, nil }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newKubernetesRig(t, "agents", false, tc.read)
			code, got, body := k.get(t, k.project)
			if code != http.StatusOK || got.RolesUnknown != tc.unknown || len(got.Grants) != 0 || got.APIServer {
				t.Fatalf("got %d %s", code, body)
			}
			if !strings.Contains(body, `"grants":[]`) {
				t.Errorf("grants must be an empty array: %s", body)
			}
		})
	}
}

// TestProjectKubernetesWithoutRuntime: under the local runtime there is no
// namespace, no subject and no read of bindings. Kills: reading bindings with
// an empty namespace.
func TestProjectKubernetesWithoutRuntime(t *testing.T) {
	t.Parallel()
	called := false
	k := newKubernetesRig(t, "", false, func(context.Context, string, string) ([]KubeGrant, error) { called = true; return nil, nil })
	code, got, _ := k.get(t, k.project)
	if code != http.StatusOK || got.Subject != "" || got.Namespace != "" || got.RolesUnknown || called || got.ServiceAccount != "proj-"+k.project {
		t.Fatalf("got %d %+v called=%v", code, got, called)
	}
}

// TestProjectKubernetesPermissionsAndIsolation: a member without
// ProjectEgress Read is refused, a caller granted only in another project is
// refused and sees nothing of this one, and a project that does not exist
// answers 404 to a caller who may read it. Kills: no project check, a read
// scoped to the wrong project.
func TestProjectKubernetesPermissionsAndIsolation(t *testing.T) {
	t.Parallel()
	reads := 0
	k := newKubernetesRig(t, "agents", true, func(context.Context, string, string) ([]KubeGrant, error) { reads++; return nil, nil })
	k.grant(egressCreate, egressDelete)
	if code, _, _ := k.get(t, k.project); code != http.StatusForbidden {
		t.Errorf("without Read = %d, want 403", code)
	}
	k.authz.set(grantsIn(k.other, egressRead))
	if code, _, _ := k.get(t, k.project); code != http.StatusForbidden {
		t.Errorf("Read in another project = %d, want 403", code)
	}
	if reads != 0 {
		t.Errorf("a refused caller caused %d reads of the bindings", reads)
	}
	missing := "11111111-1111-4111-8111-111111111111"
	k.authz.set(grantsIn(missing, egressRead))
	if code, _, _ := k.get(t, missing); code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", code)
	}
	k.grant(egressRead)
	if code, _, _ := k.get(t, k.project); code != http.StatusOK {
		t.Errorf("with Read = %d, want 200", code)
	}
	if code, _, _ := k.get(t, "not-a-uuid"); code == http.StatusOK {
		t.Errorf("a malformed id answered 200")
	}
}

// TestProjectKubernetesStoreDown: a failing project lookup is a 500, not a
// 404 and not an empty answer.
func TestProjectKubernetesStoreDown(t *testing.T) {
	t.Parallel()
	k := newKubernetesRig(t, "agents", true, nil)
	k.api.projects = downProjects{}
	if code, _, _ := k.get(t, k.project); code != http.StatusInternalServerError {
		t.Errorf("store down = %d, want 500", code)
	}
}
