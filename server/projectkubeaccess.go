package server

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's Kubernetes API access (IMM-2763, ADR 0002 section 12). Every
// session of every project runs as the ServiceAccount proj-<project id> in the
// agents namespace, with a one-hour projected token, and its launch's
// NetworkPolicy allows the kube-apiserver on its one configured endpoint. There
// is no switch: the account holds no permission until the owner binds a role
// to it, so granting access is a RoleBinding and nothing in Huddle. This file
// is the read-only answer that names the subject to bind, and the interface the
// project delete uses to remove the account.

// KubeAccessAccounts removes a project's ServiceAccount (kube.Driver), which
// invalidates the tokens already issued. It is idempotent, and project is the
// canonical lowercase uuid.
type KubeAccessAccounts interface {
	RemoveServiceAccount(ctx context.Context, project string) error
}

// ProjectKubeAccessAPI serves a project's Kubernetes API subject.
type ProjectKubeAccessAPI struct {
	namespace string
	endpoint  bool
	// projects and grants serve the Kubernetes tab (IMM-2964): the project
	// lookup that gives a 404, and the read of the bindings. Either may be
	// nil: no lookup, and "could not be read".
	projects kubeProjectStore
	grants   func(ctx context.Context, namespace, serviceAccount string) ([]KubeGrant, error)
}

// kubeProjectStore is the one project read the Kubernetes tab needs.
type kubeProjectStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
}

// WithGrants has the Kubernetes tab's route (GET .../kubernetes) read the
// bindings through grants (KubeBindingReader.Grants) and check the project
// exists in projects (IMM-2964).
func (a *ProjectKubeAccessAPI) WithGrants(projects kubeProjectStore, grants func(ctx context.Context, namespace, serviceAccount string) ([]KubeGrant, error)) *ProjectKubeAccessAPI {
	a.projects, a.grants = projects, grants
	return a
}

// NewProjectKubeAccessAPI is the API. namespace is the agents namespace the
// ServiceAccounts live in, empty when the runtime is not Kubernetes; endpoint
// is whether the operator configured the API server endpoint.
func NewProjectKubeAccessAPI(namespace string, endpoint bool) *ProjectKubeAccessAPI {
	return &ProjectKubeAccessAPI{namespace: namespace, endpoint: endpoint}
}

// ProjectKubeAccess names the RBAC subject of a project's sessions.
type ProjectKubeAccess struct {
	Subject        string `json:"subject" doc:"The RBAC subject name to bind roles to. Empty when the runtime is not Kubernetes. Huddle binds nothing: until the owner binds a role, the account can do only what the cluster gives every authenticated service account: discovery, self-reviews, trust bundles and the sealed-secrets controller's service proxy."`
	Namespace      string `json:"namespace" doc:"The ServiceAccount's namespace (the agents namespace). Empty when the runtime is not Kubernetes."`
	ServiceAccount string `json:"service_account" doc:"The ServiceAccount's name, proj-<project id>."`
	APIServer      bool   `json:"api_server_configured" doc:"Whether the operator configured the API server endpoint, so launches carry the per-launch NetworkPolicy rule to it. This is not the access switch: under Cilium the static CiliumNetworkPolicy harness-apiserver-egress (deploy/*/agents-apiserver-cnp.yaml) also allows it, so when false sessions may still reach the API server."`
}

// ProjectKubeAccessInput names a project.
type ProjectKubeAccessInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ProjectKubeAccessOutput is the response of the route.
type ProjectKubeAccessOutput struct {
	Body ProjectKubeAccess
}

// Get is GET /api/v1/projects/{projectID}/kube-access.
func (a *ProjectKubeAccessAPI) Get(_ context.Context, in *ProjectKubeAccessInput) (*ProjectKubeAccessOutput, error) {
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	b := ProjectKubeAccess{ServiceAccount: "proj-" + uuidString(id), APIServer: a.endpoint}
	if a.namespace != "" {
		b.Namespace = a.namespace
		b.Subject = "system:serviceaccount:" + a.namespace + ":" + b.ServiceAccount
	}
	return &ProjectKubeAccessOutput{Body: b}, nil
}

// ProjectKubernetes is the Kubernetes tab's answer (IMM-2964): the project's
// subject, whether launches carry the API server rule, and the bindings that
// give it roles. Huddle detects and explains; it writes no binding. Nothing
// from a Secret is read or returned.
type ProjectKubernetes struct {
	Subject        string      `json:"subject" doc:"The RBAC subject name, system:serviceaccount:<namespace>:<name>. Empty when the runtime is not Kubernetes."`
	Namespace      string      `json:"namespace" doc:"The ServiceAccount's namespace (the agents namespace). Empty when the runtime is not Kubernetes."`
	ServiceAccount string      `json:"service_account" doc:"The ServiceAccount's name, proj-<project id>. A RoleBinding subject names it as kind ServiceAccount with this name and namespace."`
	APIServer      bool        `json:"api_server_configured" doc:"Whether the operator configured the API server endpoint, so launches carry the per-launch NetworkPolicy rule to it. Under Cilium the static policy harness-apiserver-egress may allow it anyway."`
	Grants         []KubeGrant `json:"grants" nullable:"false" doc:"The RoleBindings and ClusterRoleBindings that give the account a role, directly or through a ServiceAccount group. Empty when none, and when roles_unknown."`
	RolesUnknown   bool        `json:"roles_unknown" doc:"True when the bindings could not be read, so grants says nothing about what the account holds."`
}

// ProjectKubernetesOutput is the response of the Kubernetes route.
type ProjectKubernetesOutput struct {
	Body ProjectKubernetes
}

// GetKubernetes is GET /api/v1/projects/{projectID}/kubernetes.
func (a *ProjectKubeAccessAPI) GetKubernetes(ctx context.Context, in *ProjectKubeAccessInput) (*ProjectKubernetesOutput, error) {
	id, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if a.projects != nil {
		if _, err := a.projects.GetProject(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return nil, errNoSuchProject()
		} else if err != nil {
			return nil, huma.Error500InternalServerError("the project could not be read")
		}
	}
	b := ProjectKubernetes{ServiceAccount: "proj-" + uuidString(id), APIServer: a.endpoint, Grants: []KubeGrant{}}
	if a.namespace == "" {
		return &ProjectKubernetesOutput{Body: b}, nil
	}
	b.Namespace = a.namespace
	b.Subject = "system:serviceaccount:" + a.namespace + ":" + b.ServiceAccount
	if a.grants == nil {
		b.RolesUnknown = true
	} else if gs, err := a.grants(ctx, a.namespace, b.ServiceAccount); err != nil {
		b.RolesUnknown = true
	} else if gs != nil {
		b.Grants = gs
	}
	return &ProjectKubernetesOutput{Body: b}, nil
}

func errKubeAccount() error {
	return huma.Error503ServiceUnavailable("the project's Kubernetes ServiceAccount could not be removed; try again")
}
