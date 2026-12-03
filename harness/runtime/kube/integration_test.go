// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

//go:build kubeintegration

// Integration tests against a real cluster. They are behind the
// kubeintegration build tag because CI has no cluster credentials. The
// exact command and every setting are in docs/harness-runtime-kubernetes.md
// ("Tests"). In short:
//
//	HUDDLE_TEST_KUBECONFIG          kubeconfig; its own identity does the
//	                                verification reads (required)
//	HUDDLE_TEST_KUBE_NAMESPACE      namespace (default huddle-go-test)
//	HUDDLE_TEST_KUBE_IMPERSONATE    user the driver's client impersonates,
//	                                e.g. system:serviceaccount:huddle-go-dev:huddle-go-api
//	HUDDLE_TEST_HARNESS_IMAGE       image repo:tag (default busybox:1.37)
//	HUDDLE_TEST_KUBE_HUB_NAMESPACE  hub peer namespace (default the namespace)
//	HUDDLE_TEST_KUBE_HUB_LABELS     hub peer pod labels, k=v,k=v (default app=none)
//	HUDDLE_TEST_KUBE_HUB_PORT       hub peer TCP port (default 1)
//
// Like the repo's Postgres and Redis tests, a run that asks for them and
// finds HUDDLE_TEST_KUBECONFIG unset fails rather than skips. Every object
// a test makes carries the driver's labels and is removed by the test,
// which checks with the kubeconfig's own (unimpersonated) identity that it
// is gone.
package kube

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

// cluster is one run's settings and its two clients: driver acts as the
// driver would (impersonating, when set), admin only verifies.
type cluster struct {
	driver kubernetes.Interface
	admin  kubernetes.Interface
	ns     string
	image  string
	repo   string
	hub    HubPeer
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	path := os.Getenv("HUDDLE_TEST_KUBECONFIG")
	if path == "" {
		t.Fatal("HUDDLE_TEST_KUBECONFIG is not set; see docs/harness-runtime-kubernetes.md")
	}
	rc, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	driver := kubernetes.Interface(admin)
	if as := strings.TrimSpace(os.Getenv("HUDDLE_TEST_KUBE_IMPERSONATE")); as != "" {
		irc := rest.CopyConfig(rc)
		irc.Impersonate = rest.ImpersonationConfig{UserName: as}
		if driver, err = kubernetes.NewForConfig(irc); err != nil {
			t.Fatal(err)
		}
	}
	ns := envOr("HUDDLE_TEST_KUBE_NAMESPACE", "huddle-go-test")
	image := envOr("HUDDLE_TEST_HARNESS_IMAGE", "busybox:1.37")
	repo := image
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		repo = image[:i]
	}
	labels, err := ParseLabels(envOr("HUDDLE_TEST_KUBE_HUB_LABELS", "app=none"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(envOr("HUDDLE_TEST_KUBE_HUB_PORT", "1"))
	if err != nil {
		t.Fatal(err)
	}
	return &cluster{
		driver: driver, admin: admin, ns: ns, image: image, repo: repo,
		hub: HubPeer{Namespace: envOr("HUDDLE_TEST_KUBE_HUB_NAMESPACE", ns), PodLabels: labels, Port: int32(port)},
	}
}

// busybox reports whether the image is the default stand-in, which exits 0
// at once. A real harness image exits non-zero, because there is no hub.
func (c *cluster) busybox() bool { return c.repo == "busybox" }

func (c *cluster) newDriver(t *testing.T, vols volumes.Provisioner, deadline time.Duration) *Driver {
	t.Helper()
	d, err := New(Options{
		Client: c.driver, Namespace: c.ns, ImageRepo: c.repo, Volumes: vols,
		Hub: c.hub, PollInterval: time.Second, StartDeadline: deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// volumes provisions through the driver's client and, at the end of the
// test, removes the project's claims and waits, as admin, for them to go.
func (c *cluster) volumes(t *testing.T, projectID string) *volumes.Kube {
	t.Helper()
	vols, err := volumes.New(c.driver, c.ns, volumes.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := vols.Remove(ctx, projectID); err != nil {
			t.Errorf("remove claims: %v", err)
		}
		for _, name := range []string{volumes.FilesClaim(projectID), volumes.SessionsClaim(projectID)} {
			c.waitGone(ctx, t, "claim "+name, func(ctx context.Context) error {
				_, err := c.admin.CoreV1().PersistentVolumeClaims(c.ns).Get(ctx, name, metav1.GetOptions{})
				return err
			})
		}
	})
	return vols
}

// waitGone polls get until it returns NotFound, failing the test at ctx's
// end.
func (c *cluster) waitGone(ctx context.Context, t *testing.T, what string, get func(context.Context) error) {
	t.Helper()
	for {
		err := get(ctx)
		if apierrors.IsNotFound(err) {
			return
		}
		select {
		case <-ctx.Done():
			t.Errorf("%s still there: %v", what, err)
			return
		case <-time.After(time.Second):
		}
	}
}

// assertGone checks, as admin, that a launch's pod, Secret and
// NetworkPolicy are gone (waiting out the pod's grace period).
func (c *cluster) assertGone(ctx context.Context, t *testing.T, name string) {
	t.Helper()
	c.waitGone(ctx, t, "pod "+name, func(ctx context.Context) error {
		_, err := c.admin.CoreV1().Pods(c.ns).Get(ctx, name, metav1.GetOptions{})
		return err
	})
	c.waitGone(ctx, t, "secret "+name, func(ctx context.Context) error {
		_, err := c.admin.CoreV1().Secrets(c.ns).Get(ctx, name, metav1.GetOptions{})
		return err
	})
	c.waitGone(ctx, t, "network policy "+name, func(ctx context.Context) error {
		_, err := c.admin.NetworkingV1().NetworkPolicies(c.ns).Get(ctx, name, metav1.GetOptions{})
		return err
	})
}

func launchID(prefix string) string {
	return prefix + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func testDial() runtime.DialInfo { return runtime.DialInfo{Addr: "127.0.0.1:1", Token: "t"} }

// TestClusterLaunchRunsToExit needs a pullable image. It launches it with
// the full security context and checks it runs to an exit (success for the
// busybox stand-in; non-zero for a harness image, which finds no hub) and
// that its pod, Secret and NetworkPolicy are then gone.
func TestClusterLaunchRunsToExit(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	const projectID = "00000000-0000-4000-8000-000000002061"
	d := c.newDriver(t, c.volumes(t, projectID), 3*time.Minute)
	h, err := d.Start(ctx, launchID("integration-run"), runtime.Spec{
		ProjectID: projectID, Image: c.image, Env: map[string]string{"X": "y"},
	}, testDial())
	if err != nil {
		t.Fatal(err)
	}
	name := h.(*Handle).Name()
	select {
	case err := <-h.Exited():
		switch {
		case errors.Is(err, ErrStartDeadline):
			t.Fatalf("exit = %v, want the container to run", err)
		case c.busybox() && err != nil:
			t.Fatalf("exit = %v, want success", err)
		case !c.busybox() && (err == nil || !strings.Contains(err.Error(), "harness pod failed")):
			t.Fatalf("exit = %v, want a non-zero exit (no hub to reach)", err)
		}
		t.Logf("exit: %v", err)
	case <-ctx.Done():
		_ = h.Stop(context.Background())
		t.Fatal("pod never finished")
	}
	c.assertGone(ctx, t, name)
}

// TestClusterStop launches and stops at once, and checks Exited is
// ErrStopped and the pod, Secret and NetworkPolicy are gone. It does not
// need the image to pull.
func TestClusterStop(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const projectID = "00000000-0000-4000-8000-000000002062"
	d := c.newDriver(t, c.volumes(t, projectID), 0)
	h, err := d.Start(ctx, launchID("integration-stop"), runtime.Spec{ProjectID: projectID, Image: c.image}, testDial())
	if err != nil {
		t.Fatal(err)
	}
	name := h.(*Handle).Name()
	if _, err := c.admin.CoreV1().Secrets(c.ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Errorf("secret after Start: %v", err)
	}
	if _, err := c.admin.NetworkingV1().NetworkPolicies(c.ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Errorf("network policy after Start: %v", err)
	}
	if err := h.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-h.Exited(); !errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want ErrStopped", err)
	}
	c.assertGone(ctx, t, name)
}

// TestClusterStartDeadlineImagePull launches a tag that does not exist and
// checks it is reported failed with the image-pull reason at the start
// deadline, and cleaned up. It does not need the image to exist.
func TestClusterStartDeadlineImagePull(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const projectID = "00000000-0000-4000-8000-000000002063"
	d := c.newDriver(t, c.volumes(t, projectID), 60*time.Second)
	h, err := d.Start(ctx, launchID("integration-deadline"), runtime.Spec{
		ProjectID: projectID, Image: c.repo + ":imm-2061-does-not-exist",
	}, testDial())
	if err != nil {
		t.Fatal(err)
	}
	name := h.(*Handle).Name()
	select {
	case err := <-h.Exited():
		if !errors.Is(err, ErrStartDeadline) {
			t.Fatalf("exit = %v, want ErrStartDeadline", err)
		}
		if msg := err.Error(); !strings.Contains(msg, "image pull: ") ||
			!(strings.Contains(msg, "ErrImagePull") || strings.Contains(msg, "ImagePullBackOff")) {
			t.Errorf("exit = %v, want the image-pull reason", err)
		}
		t.Logf("exit: %v", err)
	case <-ctx.Done():
		_ = h.Stop(context.Background())
		t.Fatal("start deadline never fired")
	}
	c.assertGone(ctx, t, name)
}

// TestClusterVolumesReprovision checks Provision is idempotent against the
// real API and admission (an existing claim is kept, not replaced), and
// that Start re-creates claims that went missing.
func TestClusterVolumesReprovision(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const projectID = "00000000-0000-4000-8000-000000002064"
	files, sessions := volumes.FilesClaim(projectID), volumes.SessionsClaim(projectID)
	vols := c.volumes(t, projectID)
	if err := vols.Provision(ctx, projectID); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	before, err := c.admin.CoreV1().PersistentVolumeClaims(c.ns).Get(ctx, files, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := vols.Provision(ctx, projectID); err != nil {
		t.Fatalf("second Provision: %v", err)
	}
	after, err := c.admin.CoreV1().PersistentVolumeClaims(c.ns).Get(ctx, files, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if before.UID != after.UID {
		t.Errorf("claim %s replaced: uid %s then %s", files, before.UID, after.UID)
	}
	if err := vols.Remove(ctx, projectID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{files, sessions} {
		c.waitGone(ctx, t, "claim "+name, func(ctx context.Context) error {
			_, err := c.admin.CoreV1().PersistentVolumeClaims(c.ns).Get(ctx, name, metav1.GetOptions{})
			return err
		})
	}
	h, err := c.newDriver(t, vols, 0).Start(ctx, launchID("integration-reprovision"), runtime.Spec{ProjectID: projectID, Image: c.image}, testDial())
	if err != nil {
		t.Fatal(err)
	}
	for _, claim := range []string{files, sessions} {
		if _, err := c.admin.CoreV1().PersistentVolumeClaims(c.ns).Get(ctx, claim, metav1.GetOptions{}); err != nil {
			t.Errorf("claim %s after Start: %v", claim, err)
		}
	}
	if err := h.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	c.assertGone(ctx, t, h.(*Handle).Name())
}

// TestClusterCleanup makes a leftover launch (pod, NetworkPolicy and
// Secret built by the driver and created with no handle watching them, as
// a crashed API would leave them) and checks Cleanup removes all three.
func TestClusterCleanup(t *testing.T) {
	c := newCluster(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const projectID = "00000000-0000-4000-8000-000000002065"
	d := c.newDriver(t, c.volumes(t, projectID), 0)
	id := launchID("integration-cleanup")
	spec := runtime.Spec{ProjectID: projectID, Image: c.image}
	name := ObjectName(id)
	t.Cleanup(func() { _ = d.deleteAll(context.Background(), name) })
	if _, err := c.driver.CoreV1().Pods(c.ns).Create(ctx, d.Pod(id, spec, testDial()), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.driver.NetworkingV1().NetworkPolicies(c.ns).Create(ctx, d.NetworkPolicy(id, spec), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.driver.CoreV1().Secrets(c.ns).Create(ctx, d.Secret(id, spec, testDial()), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.newDriver(t, nil, 0).Cleanup(ctx); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	c.assertGone(ctx, t, name)
}
