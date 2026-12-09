package volumes

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// Extra project volumes (IMM-3026, epic IMM-3023). A project manager adds
// named volumes beyond the files and sessions claims; each is a claim named
// project-<id>-vol-<name> in the API's namespace, labelled
// huddle-go/project: <id> and huddle-go/volume-kind: extra. Nothing here is
// specific to one storage class: the class and access mode come from the
// caller, who takes the class from StorageClasses.
//
// Unlinking a volume keeps its claim and data (no RemoveExtra); only
// RemoveExtras, on project delete, deletes them. Re-adding a name reattaches
// the existing claim. There is no resize in v1: a claim whose size, class or
// access mode differs from the request is ErrClaimMismatch.

// VolumeKindLabel and its value mark a claim as an extra volume.
const (
	VolumeKindLabel = "huddle-go/volume-kind"
	VolumeKindExtra = "extra"
)

// MaxVolumeNameLen keeps project-<36>-vol-<name> within the 63 characters of
// a claim name: 8 + 36 + 5 + 14 = 63.
const MaxVolumeNameLen = 14

// DefaultExtraAccessMode is an extra volume's access mode when none is
// given, so several session pods of one project can mount it at once.
const DefaultExtraAccessMode = corev1.ReadWriteMany

// ErrVolumeName refuses a volume name that is not a DNS label of at most
// MaxVolumeNameLen characters.
var ErrVolumeName = errors.New("volumes: volume name is not a DNS label of 1 to 14 characters")

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidVolumeName reports whether name is a lowercase DNS label of 1 to
// MaxVolumeNameLen characters.
func ValidVolumeName(name string) bool {
	return len(name) >= 1 && len(name) <= MaxVolumeNameLen && dnsLabel.MatchString(name)
}

// ExtraClaim names the claim of project projectID's volume name.
func ExtraClaim(projectID, name string) string {
	return "project-" + projectID + "-vol-" + name
}

// ExtraVolume is one extra volume to provision. Size is a Kubernetes
// quantity and is required. An empty Class would ask the cluster for its
// default class, but in practice an explicit allowed class is required: the
// admission policies refuse a claim with no storage class, so a caller must
// resolve "default" to the concrete name of the class flagged Default in
// StorageClasses. An empty AccessMode is DefaultExtraAccessMode.
type ExtraVolume struct {
	Name       string
	Size       string
	Class      string
	AccessMode string
}

// StorageClass is a cluster StorageClass offered for extra volumes.
type StorageClass struct {
	Name                 string
	Provisioner          string
	AllowVolumeExpansion bool
	Default              bool
	// ReclaimPolicy is Delete or Retain, BindingMode Immediate or
	// WaitForFirstConsumer; empty when the cluster leaves them unset.
	ReclaimPolicy string
	BindingMode   string
}

func storageClassOf(sc *storagev1.StorageClass) StorageClass {
	out := StorageClass{
		Name:                 sc.Name,
		Provisioner:          sc.Provisioner,
		AllowVolumeExpansion: sc.AllowVolumeExpansion != nil && *sc.AllowVolumeExpansion,
		Default:              sc.Annotations[defaultClassAnnotation] == "true" || sc.Annotations[defaultClassBetaAnnotation] == "true",
	}
	if sc.ReclaimPolicy != nil {
		out.ReclaimPolicy = string(*sc.ReclaimPolicy)
	}
	if sc.VolumeBindingMode != nil {
		out.BindingMode = string(*sc.VolumeBindingMode)
	}
	return out
}

// defaultClassAnnotation marks the cluster's default StorageClass.
const (
	defaultClassAnnotation     = "storageclass.kubernetes.io/is-default-class"
	defaultClassBetaAnnotation = "storageclass.beta.kubernetes.io/is-default-class"
)

// ExtraProvisioner provisions a project's extra volumes and lists the
// classes they may use.
type ExtraProvisioner interface {
	ProvisionExtra(ctx context.Context, projectID string, vols []ExtraVolume) error
	EnsureExtra(ctx context.Context, projectID string, vols []ExtraVolume) (created, differing []string, err error)
	RemoveExtras(ctx context.Context, projectID string) error
	StorageClasses(ctx context.Context) ([]StorageClass, error)
}

var _ ExtraProvisioner = (*Kube)(nil)

// ProvisionExtra creates each volume's claim. It does not check the class
// against the allow-list: the caller must check it against StorageClasses.
// It validates every volume
// before creating any. An existing claim is success only if its size, class
// and access mode equal the request; otherwise the error wraps
// ErrClaimMismatch naming the volume, and the claim is left as it is.
func (k *Kube) ProvisionExtra(ctx context.Context, projectID string, vols []ExtraVolume) error {
	claims, err := extraClaims(projectID, vols)
	if err != nil {
		return err
	}
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	for _, c := range claims {
		pvc := k.object(projectID, c)
		pvc.Labels[VolumeKindLabel] = VolumeKindExtra
		_, err := pvcs.Create(ctx, pvc, metav1.CreateOptions{})
		if err == nil {
			continue
		}
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create claim %s: %w", c.name, err)
		}
		if err := k.checkExtra(ctx, projectID, c); err != nil {
			return err
		}
	}
	return nil
}

func extraClaims(projectID string, vols []ExtraVolume) ([]claim, error) {
	if !canonicalUUID.MatchString(projectID) {
		return nil, ErrProjectID
	}
	claims := make([]claim, 0, len(vols))
	seen := map[string]bool{}
	for _, v := range vols {
		if !ValidVolumeName(v.Name) {
			return nil, fmt.Errorf("%w: %q", ErrVolumeName, v.Name)
		}
		if seen[v.Name] {
			return nil, fmt.Errorf("volumes: volume %q is listed twice", v.Name)
		}
		seen[v.Name] = true
		size := strings.TrimSpace(v.Size)
		q, err := resource.ParseQuantity(size)
		if err != nil {
			return nil, fmt.Errorf("volumes: volume %q size %q: %w", v.Name, size, err)
		}
		if q.Sign() <= 0 {
			return nil, fmt.Errorf("volumes: volume %q size %q is not positive", v.Name, size)
		}
		mode, err := parseAccessMode(v.AccessMode)
		if err != nil {
			return nil, fmt.Errorf("volume %q: %w", v.Name, err)
		}
		claims = append(claims, claim{name: ExtraClaim(projectID, v.Name), accessMode: mode, storageClass: strings.TrimSpace(v.Class), size: q})
	}
	return claims, nil
}

// EnsureExtra is the launch-time half of ProvisionExtra (IMM-3030): it creates
// a claim only when it is absent and otherwise leaves it alone, so a claim
// that exists is mounted whatever its settings, and a change to the class
// allow-list or a global access mode cannot stop every launch of a project.
// created names the claims it made; differing names the existing ones whose
// size, class or access mode no longer equal the request (ProvisionExtra
// would refuse them), for the caller to log.
func (k *Kube) EnsureExtra(ctx context.Context, projectID string, vols []ExtraVolume) (created, differing []string, err error) {
	claims, err := extraClaims(projectID, vols)
	if err != nil {
		return nil, nil, err
	}
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	for _, c := range claims {
		pvc := k.object(projectID, c)
		pvc.Labels[VolumeKindLabel] = VolumeKindExtra
		_, err := pvcs.Create(ctx, pvc, metav1.CreateOptions{})
		if err == nil {
			created = append(created, c.name)
			continue
		}
		if !apierrors.IsAlreadyExists(err) {
			return created, differing, fmt.Errorf("create claim %s: %w", c.name, err)
		}
		if err := k.checkExtra(ctx, projectID, c); errors.Is(err, ErrClaimMismatch) {
			differing = append(differing, c.name)
		} else if err != nil {
			return created, differing, err
		}
	}
	return created, differing, nil
}

// checkExtra compares an existing extra claim with the request: it must carry
// the project and volume-kind labels (else RemoveExtras would never delete
// it), and its access mode, size and, when one was requested, class must
// match. An empty requested class is not compared: the claim was created with
// no class and admission filled in the cluster default.
func (k *Kube) checkExtra(ctx context.Context, projectID string, want claim) error {
	existing, err := k.client.CoreV1().PersistentVolumeClaims(k.namespace).Get(ctx, want.name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read existing claim %s: %w", want.name, err)
	}
	if existing.Labels[ProjectLabel] != projectID || existing.Labels[VolumeKindLabel] != VolumeKindExtra {
		return fmt.Errorf("%w: claim %s is not labelled as an extra volume of project %s", ErrClaimMismatch, want.name, projectID)
	}
	modes := existing.Spec.AccessModes
	if len(modes) != 1 || modes[0] != want.accessMode {
		return fmt.Errorf("%w: claim %s has access modes %v, want [%s]", ErrClaimMismatch, want.name, modes, want.accessMode)
	}
	if want.storageClass != "" {
		class := ""
		if existing.Spec.StorageClassName != nil {
			class = *existing.Spec.StorageClassName
		}
		if class != want.storageClass {
			return fmt.Errorf("%w: claim %s has storage class %q, want %q", ErrClaimMismatch, want.name, class, want.storageClass)
		}
	}
	have := existing.Spec.Resources.Requests[corev1.ResourceStorage]
	if have.Cmp(want.size) != 0 {
		return fmt.Errorf("%w: claim %s has size %s, want %s; volumes cannot be resized",
			ErrClaimMismatch, want.name, have.String(), want.size.String())
	}
	return nil
}

// RemoveExtras deletes every extra claim of the project, selected by the
// project and volume-kind labels, so the files, sessions and claude-auth
// claims are never touched. None left is success. It also deletes the
// repository workspaces of the project's sessions (IMM-3041), which go with
// the project's row like its extra volumes do.
func (k *Kube) RemoveExtras(ctx context.Context, projectID string) error {
	if !canonicalUUID.MatchString(projectID) {
		return ErrProjectID
	}
	if err := k.removeProjectSessionRepos(ctx, projectID); err != nil {
		// Still delete the extra volumes: report both.
		return errors.Join(err, k.removeExtraClaims(ctx, projectID))
	}
	return k.removeExtraClaims(ctx, projectID)
}

func (k *Kube) removeExtraClaims(ctx context.Context, projectID string) error {
	sel := labels.SelectorFromSet(labels.Set{ProjectLabel: projectID, VolumeKindLabel: VolumeKindExtra})
	pvcs := k.client.CoreV1().PersistentVolumeClaims(k.namespace)
	list, err := pvcs.List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return fmt.Errorf("list extra claims: %w", err)
	}
	var errs []error
	prefix := ExtraClaim(projectID, "")
	for _, p := range list.Items {
		if !strings.HasPrefix(p.Name, prefix) {
			continue
		}
		err := pvcs.Delete(ctx, p.Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("delete claim %s: %w", p.Name, err))
		}
	}
	return errors.Join(errs...)
}

// StorageClasses lists the cluster's StorageClasses that the allow-list
// (Config.ExtraStorageClasses) names, sorted by name. An empty allow-list
// returns none.
func (k *Kube) StorageClasses(ctx context.Context) ([]StorageClass, error) {
	if len(k.extraClasses) == 0 {
		return nil, nil
	}
	// Get each allow-listed name rather than List: the API's role grants get
	// on storageclasses, not list.
	var out []StorageClass
	for name := range k.extraClasses {
		sc, err := k.client.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get storage class %s: %w", name, err)
		}
		out = append(out, storageClassOf(sc))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ClusterStorageClasses lists every StorageClass the cluster has, allow-listed
// or not, sorted by name (IMM-3146), so an admin can see what could be offered.
// It needs the list verb on storageclasses. Where the API's role only has get
// (a platform older than IMM-3146), it answers the allow-listed classes alone,
// which is what StorageClasses returns.
func (k *Kube) ClusterStorageClasses(ctx context.Context) ([]StorageClass, error) {
	list, err := k.client.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if apierrors.IsForbidden(err) {
		return k.StorageClasses(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("list storage classes: %w", err)
	}
	out := make([]StorageClass, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, storageClassOf(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
