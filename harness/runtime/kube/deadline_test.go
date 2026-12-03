// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func newDriverWith(t *testing.T, mut func(*Options)) (*Driver, *fake.Clientset) {
	t.Helper()
	cs := fake.NewClientset()
	o := Options{
		Client: cs, Namespace: ns, ImageRepo: repo, Volumes: &recProvisioner{}, Hub: hub(),
		Providers:    []Endpoint{{CIDR: "160.79.104.0/23", Port: 443}},
		PollInterval: 5 * time.Millisecond,
	}
	mut(&o)
	d, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return d, cs
}

func setPodStatus(t *testing.T, cs *fake.Clientset, st corev1.PodStatus) {
	t.Helper()
	ctx := context.Background()
	pod, err := cs.CoreV1().Pods(ns).Get(ctx, ObjectName(launch), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod.Status = st
	if _, err := cs.CoreV1().Pods(ns).UpdateStatus(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// TestStartDeadline: a pod still short of Running at the start deadline is
// reported failed with the reason, and its pod, Secret and NetworkPolicy
// are deleted.
func TestStartDeadline(t *testing.T) {
	waiting := func(reason, msg string) corev1.PodStatus {
		return corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: ContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}},
		}}}
	}
	unscheduled := func(msg string) corev1.PodStatus {
		return corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: msg,
		}}}
	}
	for _, tc := range []struct {
		name   string
		status corev1.PodStatus
		want   []string
	}{
		{"image pull", waiting("ImagePullBackOff", `Back-off pulling image "x"`), []string{"image pull: ImagePullBackOff", "Back-off pulling image"}},
		{"err image pull", waiting("ErrImagePull", "manifest unknown"), []string{"image pull: ErrImagePull: manifest unknown"}},
		{"unschedulable", unscheduled("0/3 nodes are available: 3 Insufficient cpu."), []string{"unschedulable: Unschedulable: 0/3 nodes", "Insufficient cpu"}},
		{"unbound claim", unscheduled("0/3 nodes are available: pod has unbound immediate PersistentVolumeClaims."), []string{"unbound claim: Unschedulable", "unbound immediate PersistentVolumeClaims"}},
		{"missing claim", unscheduled(`persistentvolumeclaim "project-x-files" not found`), []string{"unbound claim:", "not found"}},
		{"missing secret", waiting("CreateContainerConfigError", `secret "harness-x" not found`), []string{"container waiting: CreateContainerConfigError"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, cs := newDriverWith(t, func(o *Options) { o.StartDeadline = 100 * time.Millisecond })
			h, err := d.Start(context.Background(), launch, spec(), dial())
			if err != nil {
				t.Fatal(err)
			}
			setPodStatus(t, cs, tc.status)
			err = wait(t, h)
			if !errors.Is(err, ErrStartDeadline) {
				t.Fatalf("exit = %v, want ErrStartDeadline", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("exit %q does not say %q", err, w)
				}
			}
			if pod, sec, np := get(t, cs); pod != nil || sec != nil || np != nil {
				t.Errorf("after the deadline: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
			}
		})
	}
}

// TestStartDeadlineSparesARunningPod: once Running, a pod outlives the
// start deadline. The sleep is the observation window: the claim is that no
// exit arrives, which a bounded poll cannot show.
func TestStartDeadlineSparesARunningPod(t *testing.T) {
	d, cs := newDriverWith(t, func(o *Options) { o.StartDeadline = 50 * time.Millisecond })
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	setPodStatus(t, cs, corev1.PodStatus{Phase: corev1.PodRunning})
	time.Sleep(250 * time.Millisecond)
	select {
	case err := <-h.Exited():
		t.Fatalf("a Running pod exited at the start deadline: %v", err)
	default:
	}
	if pod, sec, _ := get(t, cs); pod == nil || sec == nil {
		t.Fatal("a Running pod's objects were deleted")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := wait(t, h); !errors.Is(err, ErrStopped) {
		t.Errorf("exit = %v, want ErrStopped", err)
	}
}

func TestStartDeadlineDefault(t *testing.T) {
	d, _ := newDriverWith(t, func(*Options) {})
	if d.deadline != 2*time.Minute || d.timeout != DefaultCallTimeout {
		t.Errorf("deadline %s, call timeout %s; want 2m and %s", d.deadline, d.timeout, DefaultCallTimeout)
	}
}

const notFound = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`

// TestStatusLoopCallsTimeOut: the status loop's Get has a timeout, so an
// API server that accepts a request and never answers cannot wedge the
// watch. The server hangs every pod GET until the client gives up; with a
// timeout the loop keeps issuing new GETs, without one it sits on the first.
func TestStatusLoopCallsTimeOut(t *testing.T) {
	var gets atomic.Int32
	var hang atomic.Bool
	hang.Store(true)
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gets.Add(1)
			if hang.Load() {
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(notFound))
	}))
	t.Cleanup(func() { once.Do(func() { close(release) }); srv.Close() })
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(Options{
		Client: client, Namespace: ns, ImageRepo: repo, Hub: hub(),
		PollInterval: 5 * time.Millisecond, CallTimeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &Handle{d: d, name: ObjectName(launch), exited: make(chan error, 1), done: make(chan struct{}), stopCh: make(chan struct{})}
	go h.watch()

	deadline := time.Now().Add(3 * time.Second)
	for gets.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := gets.Load(); n < 3 {
		once.Do(func() { close(release) })
		t.Fatalf("status loop made %d GETs in 3s against a hung server, want at least 3: a call has no timeout", n)
	}
	hang.Store(false)
	if err := wait(t, h); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Errorf("exit = %v, want the pod-deleted exit once the server answers", err)
	}
}
