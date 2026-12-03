package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/andrewmyhre/huddle/server"
)

// TestProjectKubeAccessRoutesPermissions: the one Kubernetes API route
// (IMM-2763) is a GET with ProjectEgress Read in the project (every member),
// and there is no route to switch anything: access is a RoleBinding.
func TestProjectKubeAccessRoutesPermissions(t *testing.T) {
	router, err := newRouter(deps{sessions: sessionsOf{}, authorizer: grantsOnly{}, projectKubeAccess: server.NewProjectKubeAccessAPI("", false)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		got[r.OperationID] = r
	}
	in := func(v server.Verb) server.Permission {
		return server.InProject(server.Permission{Resource: server.ProjectEgress, Verb: v})
	}
	n := 0
	for _, r := range router.Routes() {
		if r.Path == "/api/v1/projects/{projectID}/kube-access" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d routes at the kube-access path, want only the read", n)
	}
	for _, w := range []struct {
		method, id string
		perm       server.Permission
	}{
		{http.MethodGet, "get-project-kube-access", in(server.Read)},
	} {
		r, ok := got[w.id]
		if !ok {
			t.Errorf("route %s is not registered", w.id)
			continue
		}
		if r.Method != w.method || r.Path != "/api/v1/projects/{projectID}/kube-access" || r.Permission != w.perm {
			t.Errorf("route %s = %+v, want %s /api/v1/projects/{projectID}/kube-access %v", w.id, r, w.method, w.perm)
		}
	}
	// The Kubernetes tab's read (IMM-2964): a GET, every member, and no route
	// beside it that writes a binding.
	k, ok := got["get-project-kubernetes"]
	if !ok || k.Method != http.MethodGet || k.Path != "/api/v1/projects/{projectID}/kubernetes" || k.Permission != in(server.Read) {
		t.Errorf("get-project-kubernetes = %+v (registered %v), want GET with ProjectEgress Read", k, ok)
	}
	for _, r := range router.Routes() {
		if strings.HasSuffix(r.Path, "/kubernetes") && r.Method != http.MethodGet {
			t.Errorf("%s %s: the Kubernetes tab has no write route", r.Method, r.Path)
		}
	}
}

// TestBuildWiresKubeAccessIntoTheKubernetesRuntime (IMM-2763): under the
// Kubernetes runtime the route names the agents namespace's subject, and
// deleting a project deletes its ServiceAccount (the one the driver made) and
// no other. build runs over a fresh schema of the test Postgres.
func TestBuildWiresKubeAccessIntoTheKubernetesRuntime(t *testing.T) {
	dsn := freshSchemaDSN(t)
	cs := fake.NewClientset()
	old := inCluster
	inCluster = func() (kubernetes.Interface, string, error) { return cs, "huddle-go-dev", nil }
	t.Cleanup(func() { inCluster = old })

	const admin = "100000000000000000001"
	w := declared(t, map[string]string{
		"HUDDLE_CREDENTIALS_KEY":                     validKey,
		"HUDDLE_RUNTIME_DRIVER":                      "kubernetes",
		"HUDDLE_AGENTS_NAMESPACE":                    "huddle-go-agents",
		"HUDDLE_RUNTIME_KUBERNETES_IMAGE_REPO":       "192.168.77.10:30500/huddle-go-harness-claude",
		"HUDDLE_RUNTIME_KUBERNETES_HUB_POD_LABELS":   "app.kubernetes.io/name=huddle-go-api",
		"HUDDLE_RUNTIME_KUBERNETES_HUB_PORT":         "9090",
		"HUDDLE_HUB_ADVERTISE_ADDR":                  "huddle-go-api.huddle-go-dev.svc.cluster.local:9090",
		"HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS": "192.168.77.10/32:6443",
	})
	w.adminSub = admin
	w.build(coreDeps(t, dsn, admin))
	if w.buildErr != nil {
		t.Fatal(w.buildErr)
	}
	d := w.d
	if got := d.sessionAPI.KubeNamespace(); got != "huddle-go-agents" {
		t.Errorf("the session API names the Kubernetes namespace %q, want huddle-go-agents (session.md needs it)", got)
	}
	if !d.sessionAPI.KubeBindingsWired() {
		t.Error("the session API has no role-binding reader, so session.md would never list the roles (IMM-2963)")
	}
	d.sessions = sessionsOf{sessionID(1): admin}
	router, err := newRouter(d)
	if err != nil {
		t.Fatal(err)
	}
	h, err := router.Build(nil)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: server.SessionCookie, Value: sessionID(1)})
		h.ServeHTTP(w, req)
		return w
	}
	if org := do(http.MethodPost, server.OrganizationsPath, `{"slug":"acme","name":"Acme"}`); org.Code != http.StatusCreated {
		t.Fatalf("POST /orgs = %d %s", org.Code, org.Body)
	}
	mk := func(slug string) string {
		c := do(http.MethodPost, server.OrganizationsPath+"/acme/projects", `{"slug":"`+slug+`","name":"`+slug+`"}`)
		if c.Code != http.StatusCreated {
			t.Fatalf("POST = %d %s", c.Code, c.Body)
		}
		return between(c.Body.String(), `"id":"`, `"`)
	}
	id, other := mk("a"), mk("b")
	got := do(http.MethodGet, server.ProjectsPath+"/"+id+"/kube-access", "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"subject":"system:serviceaccount:huddle-go-agents:proj-`+id+`"`) ||
		!strings.Contains(got.Body.String(), `"api_server_configured":true`) {
		t.Fatalf("GET kube-access = %d %s", got.Code, got.Body)
	}
	// The Kubernetes tab's route (IMM-2964) reads the same bindings the
	// session.md reader does, and checks the project exists.
	rbac := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "media-view", Namespace: "media", Labels: map[string]string{"argocd.argoproj.io/instance": "media"}},
		RoleRef:    rbacv1.RoleRef{Kind: "ClusterRole", Name: "view"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "proj-" + id, Namespace: "huddle-go-agents"}},
	}
	if _, err := cs.RbacV1().RoleBindings("media").Create(context.Background(), rbac, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	k8s := do(http.MethodGet, server.ProjectsPath+"/"+id+"/kubernetes", "")
	for _, want := range []string{`"namespace":"media"`, `"binding":"media-view"`, `"argocd_managed":true`, `"role_name":"view"`, `"roles_unknown":false`} {
		if k8s.Code != http.StatusOK || !strings.Contains(k8s.Body.String(), want) {
			t.Errorf("GET kubernetes = %d lacks %s: %s", k8s.Code, want, k8s.Body)
		}
	}
	if k8s := do(http.MethodGet, server.ProjectsPath+"/"+other+"/kubernetes", ""); !strings.Contains(k8s.Body.String(), `"grants":[]`) {
		t.Errorf("another project's tab shows the first project's binding: %s", k8s.Body)
	}
	if k8s := do(http.MethodGet, server.ProjectsPath+"/11111111-1111-4111-8111-111111111111/kubernetes", ""); k8s.Code != http.StatusNotFound && k8s.Code != http.StatusForbidden {
		t.Errorf("GET kubernetes of an unknown project = %d, want 404 or 403", k8s.Code)
	}
	for _, p := range []string{id, other} {
		sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "proj-" + p, Namespace: "huddle-go-agents"}}
		if _, err := cs.CoreV1().ServiceAccounts("huddle-go-agents").Create(context.Background(), sa, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	names := func() []string {
		l, err := cs.CoreV1().ServiceAccounts("huddle-go-agents").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, sa := range l.Items {
			out = append(out, sa.Name)
		}
		return out
	}
	if del := do(http.MethodDelete, server.ProjectsPath+"/"+id, ""); del.Code != http.StatusNoContent {
		t.Fatalf("DELETE project = %d %s", del.Code, del.Body)
	}
	if got := names(); len(got) != 1 || got[0] != "proj-"+other {
		t.Errorf("service accounts after the project delete = %v, want only proj-%s", got, other)
	}
}
