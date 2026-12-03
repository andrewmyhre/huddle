// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// session is the session id the tests launch for (IMM-2129).
const session = "7d0f3c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"

// TestPodCarriesItsSession: a launch with a session id labels its pod with
// it, and one without carries no session label at all.
func TestPodCarriesItsSession(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.SessionID = session
	if got := d.Pod(launch, s, dial()).Labels[SessionLabel]; got != session {
		t.Errorf("pod %s = %q, want %q", SessionLabel, got, session)
	}
	if _, ok := d.Pod(launch, spec(), dial()).Labels[SessionLabel]; ok {
		t.Errorf("a launch with no session id has a %s label", SessionLabel)
	}
}

// harnessPod is a harness pod of session in phase, as some process (this
// one, an old API, a failed delete) left it.
func harnessPod(name, sessionID string, phase corev1.PodPhase, harness bool) *corev1.Pod {
	labels := map[string]string{PartOfLabel: PartOfValue, ComponentLabel: ComponentValue, ProjectLabel: project, SessionLabel: sessionID}
	if !harness {
		delete(labels, ComponentLabel)
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Status:     corev1.PodStatus{Phase: phase},
	}
}

// TestLiveHarnessesCountsTheSessionsUnterminatedPods: every harness pod of
// the session that has not succeeded or failed counts, a Terminating one
// included, whoever created it; terminated pods, other sessions' pods and
// pods that are not harnesses do not.
func TestLiveHarnessesCountsTheSessionsUnterminatedPods(t *testing.T) {
	terminating := harnessPod("harness-terminating", session, corev1.PodRunning, true)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	terminating.Finalizers = []string{"test/hold"}
	d, _, _ := newDriver(t,
		harnessPod("harness-running", session, corev1.PodRunning, true),
		harnessPod("harness-pending", session, corev1.PodPending, true),
		harnessPod("harness-unknown", session, corev1.PodUnknown, true),
		terminating,
		harnessPod("harness-succeeded", session, corev1.PodSucceeded, true),
		harnessPod("harness-failed", session, corev1.PodFailed, true),
		harnessPod("harness-other", "8e1f4d5f-2b3c-4d4e-9fa0-1b2c3d4e5f60", corev1.PodRunning, true),
		harnessPod("not-a-harness", session, corev1.PodRunning, false),
	)
	names, err := d.LiveHarnesses(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	if got, want := strings.Join(names, ","), "harness-pending,harness-running,harness-terminating,harness-unknown"; got != want {
		t.Errorf("live harnesses = %s, want %s", got, want)
	}
	if _, err := d.LiveHarnesses(context.Background(), "x,y=z"); err == nil {
		t.Error("a session id that is not a uuid was accepted into the label selector")
	}
}

// TestLiveHarnessSessionsGroupsEverySessionsPods (IMM-2449): one listing
// names every session's unterminated harness pods, by session, with the
// same rule as LiveHarnesses; terminated pods, pods with no session label
// and pods that are not harnesses are left out.
func TestLiveHarnessSessionsGroupsEverySessionsPods(t *testing.T) {
	other := "8e1f4d5f-2b3c-4d4e-9fa0-1b2c3d4e5f60"
	unlabelled := harnessPod("harness-no-session", session, corev1.PodRunning, true)
	delete(unlabelled.Labels, SessionLabel)
	d, _, _ := newDriver(t,
		harnessPod("harness-running", session, corev1.PodRunning, true),
		harnessPod("harness-pending", session, corev1.PodPending, true),
		harnessPod("harness-succeeded", session, corev1.PodSucceeded, true),
		harnessPod("harness-other", other, corev1.PodRunning, true),
		harnessPod("harness-other-failed", other, corev1.PodFailed, true),
		harnessPod("not-a-harness", session, corev1.PodRunning, false),
		unlabelled,
	)
	live, err := d.LiveHarnessSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for id, names := range live {
		sort.Strings(names)
		got[id] = strings.Join(names, ",")
	}
	want := map[string]string{session: "harness-pending,harness-running", other: "harness-other"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("live harness sessions = %v, want %v", got, want)
	}
}

// TestLiveHarnessesFollowsALaunch: a launch for the session counts while
// its pod is there and stops counting once Stop has removed it.
func TestLiveHarnessesFollowsALaunch(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.SessionID = session
	h, err := d.Start(context.Background(), launch, s, dial())
	if err != nil {
		t.Fatal(err)
	}
	if names, err := d.LiveHarnesses(context.Background(), session); err != nil || len(names) != 1 || names[0] != ObjectName(launch) {
		t.Errorf("live harnesses while launched = %v, %v; want [%s]", names, err, ObjectName(launch))
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if names, err := d.LiveHarnesses(context.Background(), session); err != nil || len(names) != 0 {
		t.Errorf("live harnesses after Stop = %v, %v; want none", names, err)
	}
}

// TestStoppedHarnessIsDeletedAgain (IMM-2129): a Stop whose pod delete
// failed returns the error, and with no second Stop the watch deletes the
// pod again until it is gone, so a failed delete cannot leave an orphan
// harness running on the session's sessions claim.
func TestStoppedHarnessIsDeletedAgain(t *testing.T) {
	d, cs, _ := newDriver(t)
	h, err := d.Start(context.Background(), launch, spec(), dial())
	if err != nil {
		t.Fatal(err)
	}
	var fail sync.Once
	cs.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		failed := false
		fail.Do(func() { failed = true })
		if failed {
			return true, nil, apierrors.NewServiceUnavailable("down")
		}
		return false, nil, nil
	})
	if err := h.Stop(context.Background()); !apierrors.IsServiceUnavailable(err) {
		t.Fatalf("Stop = %v, want the delete error", err)
	}
	select {
	case err := <-h.Exited():
		if !errors.Is(err, ErrStopped) {
			t.Errorf("exit = %v, want ErrStopped", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stopped harness's pod was never deleted again")
	}
	if pod, sec, np := get(t, cs); pod != nil || sec != nil || np != nil {
		t.Errorf("after the retried delete: pod %v secret %v policy %v", pod != nil, sec != nil, np != nil)
	}
}

// TestSubscriptionPodMountsItsAuthVolume: a session on a subscription mounts
// claude-auth-<id> read-write at the auth path, labels the pod
// huddle-go/subscription=<id> (the label admission keys the mount on), and
// sets CLAUDE_SECURESTORAGE_CONFIG_DIR itself as an explicit env. It runs as
// the same uid and fsGroup the login pod does, so it can read and refresh the
// credential the login wrote. A launch with no subscription has none of it.
func TestSubscriptionPodMountsItsAuthVolume(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.SessionID = session
	s.SubscriptionID = subscription
	pod := d.Pod(launch, s, dial())
	if got := pod.Labels[LoginLabel]; got != subscription {
		t.Errorf("pod %s = %q, want %q", LoginLabel, got, subscription)
	}
	var claim string
	for _, v := range pod.Spec.Volumes {
		if v.Name == "auth" && v.PersistentVolumeClaim != nil {
			claim = v.PersistentVolumeClaim.ClaimName
		}
	}
	if claim != "claude-auth-"+subscription {
		t.Errorf("auth claim = %q, want claude-auth-%s", claim, subscription)
	}
	c := pod.Spec.Containers[0]
	var mounted, readOnly bool
	for _, m := range c.VolumeMounts {
		if m.Name == "auth" {
			mounted, readOnly = m.MountPath == runtime.AuthMountPath, m.ReadOnly
		}
	}
	if !mounted || readOnly {
		t.Errorf("auth mount at the auth path = %v, read-only = %v; the CLI must be able to refresh the token", mounted, readOnly)
	}
	var dir string
	for _, e := range c.Env {
		if e.Name == "CLAUDE_SECURESTORAGE_CONFIG_DIR" {
			dir = e.Value
		}
	}
	if dir != runtime.AuthMountPath {
		t.Errorf("CLAUDE_SECURESTORAGE_CONFIG_DIR = %q, want %q", dir, runtime.AuthMountPath)
	}
	login := d.Pod(launch, runtime.Spec{
		Image: s.Image, ProjectID: project, LaunchKind: runtime.LaunchKindClaudeLogin,
		Login: &runtime.LoginSpec{SubscriptionID: subscription, AuthClaim: "claude-auth-" + subscription, Action: runtime.LoginActionLogin},
	}, dial())
	ps, ls := pod.Spec.SecurityContext, login.Spec.SecurityContext
	if *ps.RunAsUser != *ls.RunAsUser || *ps.RunAsGroup != *ls.RunAsGroup || *ps.FSGroup != *ls.FSGroup {
		t.Errorf("session pod uid/gid/fsGroup %d/%d/%d differ from the login pod's %d/%d/%d",
			*ps.RunAsUser, *ps.RunAsGroup, *ps.FSGroup, *ls.RunAsUser, *ls.RunAsGroup, *ls.FSGroup)
	}

	plain := d.Pod(launch, spec(), dial())
	if _, ok := plain.Labels[LoginLabel]; ok {
		t.Error("a launch with no subscription carries the subscription label")
	}
	for _, v := range plain.Spec.Volumes {
		if v.Name == "auth" {
			t.Error("a launch with no subscription mounts an auth volume")
		}
	}
	for _, e := range plain.Spec.Containers[0].Env {
		if e.Name == "CLAUDE_SECURESTORAGE_CONFIG_DIR" {
			t.Error("a launch with no subscription sets the credential store")
		}
	}
}

// TestSubscriptionSecretHoldsNoKey: whatever env a subscription launch is
// given, its Secret holds none of the variables that would take precedence
// over the login, nor the reserved credential store; an ordinary variable is
// kept. validate refuses such an env outright, so the Secret rule is a second
// line.
func TestSubscriptionSecretHoldsNoKey(t *testing.T) {
	d, _, _ := newDriver(t)
	s := spec()
	s.SubscriptionID = subscription
	s.Env = map[string]string{
		"ANTHROPIC_API_KEY": "k", "ANTHROPIC_BASE_URL": "u", "ANTHROPIC_AUTH_TOKEN": "a", "CLAUDE_CODE_OAUTH_TOKEN": "t",
		"CLAUDE_CODE_USE_BEDROCK": "1", "CLAUDE_SECURESTORAGE_CONFIG_DIR": "/elsewhere", "HUDDLE_MODEL": "sonnet", "HUDDLE_PROVIDER": "subscription",
	}
	sec := d.Secret(launch, s, dial())
	for k := range sec.Data {
		if runtime.SubscriptionEnvWithheld(k) || k == "CLAUDE_SECURESTORAGE_CONFIG_DIR" {
			t.Errorf("a subscription launch's Secret holds %s", k)
		}
	}
	if string(sec.Data["HUDDLE_MODEL"]) != "sonnet" || string(sec.Data["HUDDLE_PROVIDER"]) != "subscription" || len(sec.Data["HUDDLE_HUB_TOKEN"]) == 0 {
		t.Errorf("Secret keys = %v, want HUDDLE_MODEL, HUDDLE_PROVIDER and the hub token", secretKeys(sec))
	}
	// A plain launch keeps what it was given (only a subscription withholds).
	p := spec()
	p.Env = map[string]string{"ANTHROPIC_API_KEY": "k"}
	if string(d.Secret(launch, p, dial()).Data["ANTHROPIC_API_KEY"]) != "k" {
		t.Error("a launch with no subscription lost its API key")
	}
}

func secretKeys(s *corev1.Secret) []string {
	var out []string
	for k := range s.Data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestSubscriptionLaunchIsValidated: a subscription id that is not a uuid, and
// an env that carries an API key or an OAuth token, are refused before
// anything is created (no fallback to a key, ever).
func TestSubscriptionLaunchIsValidated(t *testing.T) {
	d, _, _ := newDriver(t)
	for name, mut := range map[string]func(*runtime.Spec){
		"not a uuid":       func(s *runtime.Spec) { s.SubscriptionID = "../auth" },
		"an API key":       func(s *runtime.Spec) { s.Env = map[string]string{"ANTHROPIC_API_KEY": "k"} },
		"a base URL":       func(s *runtime.Spec) { s.Env = map[string]string{"ANTHROPIC_BASE_URL": "u"} },
		"an OAuth token":   func(s *runtime.Spec) { s.Env = map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"} },
		"a Bedrock switch": func(s *runtime.Spec) { s.Env = map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"} },
		"an upper-case id": func(s *runtime.Spec) { s.SubscriptionID = strings.ToUpper(subscription) },
	} {
		t.Run(name, func(t *testing.T) {
			s := spec()
			s.SubscriptionID = subscription
			mut(&s)
			if err := d.validate(launch, s); err == nil {
				t.Error("the launch was accepted")
			}
		})
	}
	s := spec()
	s.SubscriptionID = subscription
	s.Env = map[string]string{"HUDDLE_MODEL": "sonnet"}
	if err := d.validate(launch, s); err != nil {
		t.Errorf("a valid subscription launch was refused: %v", err)
	}
}
