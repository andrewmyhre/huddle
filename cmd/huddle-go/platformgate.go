package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
	"github.com/andrewmyhre/huddle/server"
)

// IMM-3120: the app must not run ahead of the platform it needs. The
// huddle-platform chart renders ConfigMap platformConfigMap in the app
// namespace with data.version set to the chart's version; the app chart passes
// the version it needs as platformMinVersionEnv. At startup serve compares the
// two and refuses to start when the platform is older or its ConfigMap is
// missing, so a rolling update keeps the old pods serving.
const (
	platformMinVersionEnv = "HUDDLE_PLATFORM_MIN_VERSION"
	platformConfigMap     = "huddle-go-platform"
	platformLookupTimeout = 90 * time.Second
)

// A transient API error (not NotFound, Forbidden or Unauthorized) is retried
// with a doubling delay for up to platformRetryWindow, so a restart while the
// API server blinks does not fail the rollout. Variables so a test needs no
// real wait.
var (
	platformRetryWindow = 60 * time.Second
	platformRetryFirst  = time.Second
	platformSleep       = func(ctx context.Context, d time.Duration) {
		select {
		case <-ctx.Done():
		case <-time.After(d):
		}
	}
)

// Versions are plain MAJOR.MINOR.PATCH (CI publishes <major>.<minor>.<pipeline>):
// no "v" prefix, no pre-release and no build metadata. Anything else is refused
// as malformed rather than guessed at.
//
// parsePlatformVersion reads a strict MAJOR.MINOR.PATCH version.
func parsePlatformVersion(s string) ([3]int, error) {
	var v [3]int
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("%q is not a MAJOR.MINOR.PATCH version", s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p != strconv.Itoa(n) {
			return v, fmt.Errorf("%q is not a MAJOR.MINOR.PATCH version", s)
		}
		v[i] = n
	}
	return v, nil
}

func platformFix(ns string) string {
	return fmt.Sprintf("apply the newer platform: helm upgrade huddle-platform <chart> -n %s, or sync the huddle-platform Application in Argo", ns)
}

// checkPlatformVersion returns an error when the platform in ns is older than
// min, has no version ConfigMap, or a version cannot be read. An empty min
// skips the check (local development, tests, docker compose).
func checkPlatformVersion(ctx context.Context, client kubernetes.Interface, ns, min string) error {
	if strings.TrimSpace(min) == "" {
		return nil
	}
	want, err := parsePlatformVersion(min)
	if err != nil {
		return fmt.Errorf("%s: %w", platformMinVersionEnv, err)
	}
	cm, err := getPlatformConfigMap(ctx, client, ns)
	if err != nil {
		return fmt.Errorf("the app needs huddle-platform %s or newer but ConfigMap %s/%s could not be read (%v): %s", min, ns, platformConfigMap, err, platformFix(ns))
	}
	have, err := parsePlatformVersion(cm.Data["version"])
	if err != nil {
		return fmt.Errorf("ConfigMap %s/%s data.version: %w", ns, platformConfigMap, err)
	}
	for i := range want {
		if have[i] > want[i] {
			return nil
		}
		if have[i] < want[i] {
			return fmt.Errorf("the app needs huddle-platform %s or newer but the cluster has %s: %s", min, cm.Data["version"], platformFix(ns))
		}
	}
	return nil
}

// getPlatformConfigMap gets the ConfigMap, retrying only transient errors.
func getPlatformConfigMap(ctx context.Context, client kubernetes.Interface, ns string) (*corev1.ConfigMap, error) {
	delay, waited := platformRetryFirst, time.Duration(0)
	for {
		cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, platformConfigMap, metav1.GetOptions{})
		if err == nil {
			return cm, nil
		}
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) || waited+delay > platformRetryWindow || ctx.Err() != nil {
			return nil, err
		}
		platformSleep(ctx, delay)
		waited += delay
		delay *= 2
	}
}

// refusePlatformTooOld is serve's startup gate: it reads the env var, and only
// when set builds the in-cluster client and checks.
func refusePlatformTooOld(ctx context.Context) error {
	min := os.Getenv(platformMinVersionEnv)
	if strings.TrimSpace(min) == "" {
		return nil
	}
	client, own, err := inCluster()
	if err != nil {
		return fmt.Errorf("%s is set but the in-cluster client is unavailable: %w", platformMinVersionEnv, err)
	}
	ctx, cancel := context.WithTimeout(ctx, platformLookupTimeout)
	defer cancel()
	return checkPlatformVersion(ctx, client, own, min)
}

// platformAdmittedClassesKey is the huddle-go-platform ConfigMap key that lists
// the storage classes the platform's claim policies admit (the platform cap:
// sessions, repository workspaces and extra volumes), comma separated
// (IMM-3152). platformVolumeClassesKey is its IMM-3146 name, still published
// for one release and read when the new key is absent. A platform older than
// both lacks them.
const (
	platformAdmittedClassesKey = "admittedStorageClasses"
	platformVolumeClassesKey   = "projectVolumeClasses"
)

// platformAdmissionTTL is how long a read of the ConfigMap is reused, so a
// picker that lists classes does not read it once per class.
const platformAdmissionTTL = 30 * time.Second

// platformAdmission reads the admitted project volume classes from the
// platform ConfigMap. It satisfies the volumes kind's Admission.
type platformAdmission struct {
	client kubernetes.Interface
	ns     string
	now    func() time.Time

	mu      sync.Mutex
	at      time.Time
	classes []string
	known   bool
}

func newPlatformAdmission(client kubernetes.Interface, ns string) *platformAdmission {
	return &platformAdmission{client: client, ns: ns, now: time.Now}
}

// AdmittedClasses returns the published list. A missing ConfigMap, a missing
// key or a read the api may not make is an older platform: known is false and
// the caller takes only longhorn as admitted. Any other error is returned.
func (p *platformAdmission) AdmittedClasses(ctx context.Context) ([]string, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.at.IsZero() && p.now().Sub(p.at) < platformAdmissionTTL {
		return p.classes, p.known, nil
	}
	cm, err := p.client.CoreV1().ConfigMaps(p.ns).Get(ctx, platformConfigMap, metav1.GetOptions{})
	var classes []string
	known := false
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
	case err != nil:
		return nil, false, err
	default:
		raw, ok := cm.Data[platformAdmittedClassesKey]
		if !ok {
			raw, ok = cm.Data[platformVolumeClassesKey]
		}
		if ok {
			known = true
			for _, c := range strings.Split(raw, ",") {
				if c = strings.TrimSpace(c); c != "" {
					classes = append(classes, c)
				}
			}
		}
	}
	if !known {
		classes = []string{intvolumes.LegacyAdmitted}
	}
	p.at, p.classes, p.known = p.now(), classes, known
	return classes, known, nil
}

// volumeClassCatalog adapts the volumes kind to the admin route.
type volumeClassCatalog struct{ k *intvolumes.Integration }

func (c volumeClassCatalog) StorageClasses(ctx context.Context) ([]server.AdminStorageClass, error) {
	got, err := c.k.ClusterClasses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]server.AdminStorageClass, 0, len(got))
	for _, g := range got {
		out = append(out, server.AdminStorageClass{Name: g.Name, Provisioner: g.Provisioner, ReclaimPolicy: g.ReclaimPolicy,
			BindingMode: g.BindingMode, Default: g.Default, Admitted: g.Admitted, Reason: g.Reason})
	}
	return out, nil
}
