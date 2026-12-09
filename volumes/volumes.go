// Package volumes provisions and removes the two Kubernetes
// PersistentVolumeClaims each project owns: project-<id>-files for the
// project's files and project-<id>-sessions for its agent sessions. The
// claims live in the API's own namespace and are labelled
// app.kubernetes.io/part-of: huddle-go and huddle-go/project: <id>.
//
// Only the typed core/v1 client is used; the server sees the Provisioner
// interface, so its tests use a fake and never need a cluster.
package volumes

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// Provisioner creates and removes a project's claims. Both calls are
// idempotent: a claim that already exists counts as provisioned, and one
// that is already gone counts as removed.
type Provisioner interface {
	Provision(ctx context.Context, projectID string) error
	Remove(ctx context.Context, projectID string) error
}

// Labels every claim carries. ProjectLabel's value is the project id.
const (
	PartOfLabel  = "app.kubernetes.io/part-of"
	PartOfValue  = "huddle-go"
	ProjectLabel = "huddle-go/project"
)

// Default sizes, used when a Volume's Size is empty.
const (
	DefaultFilesSize    = "5Gi"
	DefaultSessionsSize = "1Gi"
)

// DefaultFilesStorageClass is the class of a project's files claim when
// none is configured. The files claim is ReadWriteMany so the files broker
// and every agent pod of the project can share it, and nfs is the cluster's
// RWX class (csi-driver-nfs).
const DefaultFilesStorageClass = "nfs"

// DefaultSessionsStorageClass is the class of a project's sessions claim and
// of a session's repository workspace when none is configured (IMM-3134).
// longhorn is a network class: its volumes are not pinned to one node, as the
// node-local fast class (local-path) pins them. Its reclaim policy is Delete.
const DefaultSessionsStorageClass = "longhorn"

// DefaultFilesAccessMode and DefaultSessionsAccessMode are the files and
// sessions claims' access modes when none is configured. Both are
// ReadWriteMany: every pod of a project mounts them, on any node.
const (
	DefaultFilesAccessMode    = corev1.ReadWriteMany
	DefaultSessionsAccessMode = corev1.ReadWriteMany
)

// ErrClaimMismatch is wrapped by Provision when a files claim already exists
// with an access mode or storage class other than the configured ones.
// Both are immutable on a claim, so Provision does not change it: an
// operator deletes it once and the next Provision creates it again.
var ErrClaimMismatch = errors.New("volumes: existing files claim does not match the configuration")

// Volume is the storage of one kind of claim. An empty StorageClass means
// the cluster's default class for the sessions claim and
// DefaultFilesStorageClass for the files claim; an empty Size means the
// kind's default. AccessMode is the files claim's access mode,
// "ReadWriteMany" or "ReadWriteOnce" (empty is ReadWriteMany); the sessions
// claim has no access mode setting, so its AccessMode must be empty.
type Volume struct {
	StorageClass string
	Size         string
	AccessMode   string
}

// Config is the storage of both claims.
type Config struct {
	Files    Volume
	Sessions Volume
	// ClaudeAuth is the storage of a Claude subscription's auth volume
	// (claudeauth.go). Its zero value is DefaultClaudeAuthStorageClass
	// (longhorn) and ReadWriteMany; see claudeauth.go for why.
	ClaudeAuth Volume
	// Namespace is where InCluster puts the claims; empty is the pod's own
	// namespace. A harness pod can only mount claims in its own namespace,
	// so this is the namespace the Kubernetes runtime driver launches in
	// (HUDDLE_AGENTS_NAMESPACE). New ignores it and takes its namespace
	// argument.
	Namespace string
	// ExtraStorageClasses is the allow-list of classes offered for extra
	// project volumes (StorageClasses). Empty offers none.
	ExtraStorageClasses []string
}

// FilesClaim and SessionsClaim name a project's claims. With a 36-character
// uuid they are 50 and 53 characters, inside the 63 of a DNS label.
func FilesClaim(projectID string) string    { return "project-" + projectID + "-files" }
func SessionsClaim(projectID string) string { return "project-" + projectID + "-sessions" }

// canonicalUUID is the lowercase hyphenated form the API names projects by.
// Anything else would make a claim name or label value nobody looks up.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ErrProjectID refuses an id that is not a canonical lowercase uuid.
var ErrProjectID = errors.New("volumes: project id is not a canonical lowercase uuid")

// claim is one claim to provision.
type claim struct {
	name         string
	accessMode   corev1.PersistentVolumeAccessMode
	storageClass string
	size         resource.Quantity
}

// Kube is the Provisioner over a Kubernetes API.
type Kube struct {
	client     kubernetes.Interface
	namespace  string
	files      claim
	sessions   claim
	claudeAuth claim
	// extraClasses is Config.ExtraStorageClasses as a set.
	extraClasses map[string]bool
	// warn reports a volume read the storage view could not make (IMM-3153).
	warn func(volume string, err error)
	// builtin, when set, says what a NEW sessions claim and a NEW session
	// repository workspace are made with (IMM-3151). Nil keeps the claims'
	// configuration from Config.
	builtin BuiltinResolver
}

// Builtin is the settings of the built-in volumes the Volumes integration
// owns (IMM-3151, ADR 0004 section B): the sessions claim (class, access mode,
// size) and a session's repository workspace (class, size).
type Builtin struct {
	Sessions Volume
	Repos    SessionRepos
}

// BuiltinResolver returns the current built-in settings. It is called at every
// launch that makes a claim, so a saved change applies from the next NEW claim
// with no restart; an existing claim is reused as it is. false means "no
// settings", and the Config the Kube was built with applies.
type BuiltinResolver func() (Builtin, bool)

// SetBuiltin sets where the sessions and repository workspace settings are read
// from. Call it before the Kube is used.
func (k *Kube) SetBuiltin(r BuiltinResolver) { k.builtin = r }

// New returns a Provisioner creating claims in namespace through client. It
// fails on an empty namespace or a size that is not a Kubernetes quantity,
// so a bad setting stops startup rather than every project create.
func New(client kubernetes.Interface, namespace string, cfg Config) (*Kube, error) {
	if namespace == "" {
		return nil, errors.New("volumes: no namespace")
	}
	files, err := parseVolume("files", cfg.Files, DefaultFilesSize, DefaultFilesStorageClass)
	if err != nil {
		return nil, err
	}
	sessions, err := parseVolume("sessions", cfg.Sessions, DefaultSessionsSize, DefaultSessionsStorageClass)
	if err != nil {
		return nil, err
	}
	claudeAuth, err := parseVolume("claude-auth", cfg.ClaudeAuth, DefaultClaudeAuthSize, DefaultClaudeAuthStorageClass)
	if err != nil {
		return nil, err
	}
	extra := map[string]bool{}
	for _, c := range cfg.ExtraStorageClasses {
		if c = strings.TrimSpace(c); c != "" {
			extra[c] = true
		}
	}
	return &Kube{client: client, namespace: namespace, files: files, sessions: sessions, claudeAuth: claudeAuth, extraClasses: extra}, nil
}

// parseAccessMode maps the configured name to its access mode; empty is the
// default. Any other name is an error, so a typo stops startup.
func parseAccessMode(name string) (corev1.PersistentVolumeAccessMode, error) {
	switch strings.TrimSpace(name) {
	case "", string(corev1.ReadWriteMany):
		return corev1.ReadWriteMany, nil
	case string(corev1.ReadWriteOnce):
		return corev1.ReadWriteOnce, nil
	default:
		return "", fmt.Errorf("volumes: access mode %q is not ReadWriteMany or ReadWriteOnce", name)
	}
}

func parseVolume(kind string, v Volume, defSize, defClass string) (claim, error) {
	size := strings.TrimSpace(v.Size)
	if size == "" {
		size = defSize
	}
	q, err := resource.ParseQuantity(size)
	if err != nil {
		return claim{}, fmt.Errorf("volumes: %s size %q: %w", kind, size, err)
	}
	if q.Sign() <= 0 {
		return claim{}, fmt.Errorf("volumes: %s size %q is not positive", kind, size)
	}
	class := strings.TrimSpace(v.StorageClass)
	if class == "" {
		class = defClass
	}
	mode := corev1.ReadWriteOnce
	if kind == "files" {
		if mode, err = parseAccessMode(v.AccessMode); err != nil {
			return claim{}, err
		}
	}
	// A subscription's auth volume and a project's sessions volume are
	// ReadWriteMany unless configured: any node can mount them. Sessions of
	// one project (a driver, its coder, its reviewer) mount the sessions
	// claim together, and a ReadWriteOnce volume would hold them to one node
	// (IMM-3134).
	if kind == "claude-auth" || kind == "sessions" {
		if mode, err = parseAccessMode(v.AccessMode); err != nil {
			return claim{}, err
		}
	}
	return claim{accessMode: mode, storageClass: class, size: q}, nil
}

// namespaceFile is where Kubernetes mounts the pod's own namespace.
const namespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// InCluster returns a Provisioner using the pod's ServiceAccount, in
// cfg.Namespace or, when that is empty, the pod's own namespace. Outside a
// cluster it fails, naming why.
func InCluster(cfg Config) (*Kube, error) {
	rc, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("volumes: in-cluster config: %w", err)
	}
	ns := strings.TrimSpace(cfg.Namespace)
	if ns == "" {
		if ns, err = OwnNamespace(); err != nil {
			return nil, err
		}
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("volumes: client: %w", err)
	}
	return New(client, ns, cfg)
}

// OwnNamespace is the namespace of the pod this process runs in, from its
// mounted ServiceAccount.
func OwnNamespace() (string, error) {
	ns, err := os.ReadFile(namespaceFile)
	if err != nil {
		return "", fmt.Errorf("volumes: read own namespace: %w", err)
	}
	return strings.TrimSpace(string(ns)), nil
}

// ValidProjectID reports whether id is a canonical lowercase uuid, the only
// form claim names are made from.
func ValidProjectID(id string) bool { return canonicalUUID.MatchString(id) }

func (k *Kube) claims(projectID string) []claim {
	files, sessions := k.files, k.sessions
	files.name, sessions.name = FilesClaim(projectID), SessionsClaim(projectID)
	return []claim{files, sessions}
}

// Provision creates both claims. An existing sessions claim of the same name
// is success. An existing files claim is success only if its access modes
// and storage class are the configured ones; otherwise Provision returns an
// error wrapping ErrClaimMismatch that names the claim, and leaves it as it
// is. Provision stops at the first failure and does not undo the claims it
// made: the caller removes them with Remove, which is idempotent.
func (k *Kube) Provision(ctx context.Context, projectID string) error {
	if !canonicalUUID.MatchString(projectID) {
		return ErrProjectID
	}
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	claims, err := k.provisionClaims(projectID)
	if err != nil {
		return err
	}
	for _, c := range claims {
		_, err := pvcs.Create(ctx, k.object(projectID, c), metav1.CreateOptions{})
		if err == nil {
			continue
		}
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create claim %s: %w", c.name, err)
		}
		if c.name != FilesClaim(projectID) {
			continue
		}
		if err := k.checkFiles(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// provisionClaims is claims with the sessions claim made as the built-in
// settings say now (IMM-3151). The settings only decide a claim that does not
// exist yet: an existing sessions claim is never compared.
func (k *Kube) provisionClaims(projectID string) ([]claim, error) {
	cs := k.claims(projectID)
	if k.builtin == nil {
		return cs, nil
	}
	b, ok := k.builtin()
	if !ok {
		return cs, nil
	}
	sessions, err := parseVolume("sessions", b.Sessions, DefaultSessionsSize, DefaultSessionsStorageClass)
	if err != nil {
		return nil, err
	}
	sessions.name = SessionsClaim(projectID)
	cs[1] = sessions
	return cs, nil
}

// checkFiles reads an existing files claim and compares its immutable
// fields with the configuration: the access modes must be exactly the
// files access mode, and the storage class must be the configured one.
func (k *Kube) checkFiles(ctx context.Context, want claim) error {
	existing, err := k.client.CoreV1().PersistentVolumeClaims(k.namespace).Get(ctx, want.name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read existing claim %s: %w", want.name, err)
	}
	modes := existing.Spec.AccessModes
	if len(modes) != 1 || modes[0] != want.accessMode {
		return fmt.Errorf("%w: claim %s has access modes %v, want [%s]; delete it once (huddle-go data is disposable) and retry",
			ErrClaimMismatch, want.name, modes, want.accessMode)
	}
	// A nil class reads as "", which never equals the configured class: the
	// files claim always has one (DefaultFilesStorageClass at the least).
	class := ""
	if existing.Spec.StorageClassName != nil {
		class = *existing.Spec.StorageClassName
	}
	if class != want.storageClass {
		return fmt.Errorf("%w: claim %s has storage class %q, want %q; delete it once (huddle-go data is disposable) and retry",
			ErrClaimMismatch, want.name, class, want.storageClass)
	}
	return nil
}

// Remove deletes both claims. A claim that is already gone is success. It
// tries both even if the first fails, and returns every failure. A claim
// still mounted by a pod is accepted for deletion and stays Terminating
// until the pod lets go (the pvc-protection finalizer); that is success.
func (k *Kube) Remove(ctx context.Context, projectID string) error {
	if !canonicalUUID.MatchString(projectID) {
		return ErrProjectID
	}
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	var errs []error
	for _, c := range k.claims(projectID) {
		err := pvcs.Delete(ctx, c.name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete claim %s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func (k *Kube) object(projectID string, c claim) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      c.name,
			Namespace: k.namespace,
			Labels:    map[string]string{PartOfLabel: PartOfValue, ProjectLabel: projectID},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{c.accessMode},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: c.size},
			},
		},
	}
	// Left nil, the cluster's default StorageClass applies; an empty
	// string would instead ask for no class at all.
	if c.storageClass != "" {
		sc := c.storageClass
		pvc.Spec.StorageClassName = &sc
	}
	return pvc
}
