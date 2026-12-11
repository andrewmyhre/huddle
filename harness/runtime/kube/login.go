// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"go.uber.org/zap"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/uuid"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/volumes"
)

// The claude-login launch kind (IMM-2961, spike IMM-2962): the harness image
// in its login mode runs Claude Code's own `claude auth login --claudeai` (or
// `auth logout`) with the subscription's auth volume as the CLI's secure
// storage. It differs from a session's pod in these ways, and in no other:
//
//   - its objects are named after the subscription, not the launch
//     (LoginObjectName), so a second login of the same subscription cannot be
//     created while one exists: the pod create fails AlreadyExists, which
//     Start reports as runtime.ErrLoginBusy. That holds across API processes
//     and across a pod still terminating.
//   - it mounts the subscription's claim (claude-auth-<subscription id>) at
//     runtime.AuthMountPath and nothing of any project: no files or sessions
//     claim, no project ServiceAccount and no API token. Its huddle-go/project
//     label is the subscription id, as a scratch launch's is its own uuid,
//     because admission requires a uuid there; no project has that id.
//   - CLAUDE_CONFIG_DIR and HOME are an emptyDir, thrown away with the pod,
//     so nothing but the credential the CLI writes to its secure storage
//     outlives it (the CLI's .claude.json, with the account's email, stays
//     in the throwaway directory).
//   - its env is fixed: the hub dial-back, the mode, the action, the two
//     directories, CLAUDE_SECURESTORAGE_CONFIG_DIR and BROWSER=/bin/false. A
//     login spec with any Env is refused, so no ANTHROPIC_* variable and no
//     CLAUDE_CODE_OAUTH_TOKEN can reach it.
//   - activeDeadlineSeconds caps it at runtime.LoginTimeout; the kubelet
//     then fails it and the handle deletes it, as for any pod that ends.
//   - its egress is DNS, the hub and the internet rule (InternetRules): the
//     CLI exchanges the code at platform.claude.com and reads the profile at
//     api.anthropic.com, which have no fixed addresses to allow one by one.

// LoginLabel is a claude-login pod's subscription id.
const LoginLabel = "huddle-go/subscription"

// Fixed paths of a claude-login pod.
const (
	// LoginScratchDir is the throwaway emptyDir: CLAUDE_CONFIG_DIR is
	// LoginConfigDir and HOME is LoginHomeDir, both inside it.
	LoginScratchDir = "/login"
	LoginConfigDir  = "/login/config"
	LoginHomeDir    = "/login/home"
	// LoginScratchSize bounds the throwaway emptyDir.
	LoginScratchSize = "64Mi"
	// LoginModeEnv and LoginActionEnv select the harness's login mode and
	// whether it signs in or out.
	LoginModeEnv   = "HUDDLE_HARNESS_MODE"
	LoginModeValue = "login"
	LoginActionEnv = "HUDDLE_LOGIN_ACTION"
)

// authClaim is the one claim a login pod may mount: claude-auth-<uuid>.
var authClaim = regexp.MustCompile(`^claude-auth-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$`)

// LoginObjectName is the name of a subscription's login pod, Secret and
// NetworkPolicy: one per subscription, so a second cannot exist at once.
// It has the shape of ObjectName (harness- and 20 hex digits), which
// admission requires.
func LoginObjectName(subscriptionID string) string {
	return ObjectName("claude-login/" + subscriptionID)
}

// validateLogin checks a claude-login launch before anything is created.
func (d *Driver) validateLogin(launchID string, spec runtime.Spec) error {
	if spec.LaunchKind != runtime.LaunchKindClaudeLogin {
		return fmt.Errorf("kube: unknown launch kind %q", spec.LaunchKind)
	}
	if launchID == "" {
		return errors.New("kube: empty launch id")
	}
	l := spec.Login
	if l == nil || !volumes.ValidProjectID(l.SubscriptionID) {
		return errors.New("kube: a login launch needs a subscription id that is a canonical lowercase uuid")
	}
	if m := authClaim.FindStringSubmatch(l.AuthClaim); m == nil || m[1] != l.SubscriptionID {
		return fmt.Errorf("kube: auth claim %q is not claude-auth-<the subscription id>", l.AuthClaim)
	}
	if l.Action != runtime.LoginActionLogin && l.Action != runtime.LoginActionLogout {
		return fmt.Errorf("kube: login action %q is not login or logout", l.Action)
	}
	if !d.imageAllowed(spec.Image) {
		return fmt.Errorf("kube: image %q is not in %s", spec.Image, d.repo)
	}
	if len(spec.Env) > 0 {
		return errors.New("kube: a login launch takes no env")
	}
	if len(spec.ProviderEgress) > 0 || len(spec.ServiceEgress) > 0 {
		return errors.New("kube: a login launch takes no provider or service egress")
	}
	return nil
}

// startLogin starts a claude-login launch: the pod first, then its
// NetworkPolicy and Secret, as Start does for a session, deleting what it
// made on a failure. A pod of the same subscription that still exists makes
// the create fail AlreadyExists. If that pod is a live login this process
// started, or is already being deleted, it is left alone and the answer is
// runtime.ErrLoginBusy. Otherwise it is an orphan (a crashed API's, one
// that ended, or one past LoginTimeout), which would lock the subscription
// out for good: it is deleted and the create retried once (reclaimLogin).
func (d *Driver) startLogin(ctx context.Context, launchID string, spec runtime.Spec, dial runtime.DialInfo) (runtime.Handle, error) {
	if err := d.validateLogin(launchID, spec); err != nil {
		return nil, err
	}
	name := LoginObjectName(spec.Login.SubscriptionID)
	// The pod carries a uid of its own making, which the API server
	// replaces on create; the created pod's uid is what the handle owns.
	want := d.Pod(launchID, spec, dial)
	want.UID = uuid.NewUUID()
	pod, err := d.client.CoreV1().Pods(d.ns).Create(ctx, want, metav1.CreateOptions{})
	if err != nil && apierrors.IsAlreadyExists(err) {
		if !d.reclaimLogin(ctx, name) {
			return nil, fmt.Errorf("kube: create pod %s: %w", name, runtime.ErrLoginBusy)
		}
		want.UID = uuid.NewUUID()
		pod, err = d.client.CoreV1().Pods(d.ns).Create(ctx, want, metav1.CreateOptions{})
	}
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("kube: create pod %s: %w", name, runtime.ErrLoginBusy)
		}
		if ctx.Err() != nil {
			d.deleteAll(context.WithoutCancel(ctx), name)
		}
		return nil, fmt.Errorf("kube: create pod %s: %w", name, err)
	}
	owner := ownerRef(pod)
	np := d.NetworkPolicy(launchID, spec)
	np.OwnerReferences = []metav1.OwnerReference{owner}
	// Once this login's pod exists, a NetworkPolicy or Secret of its name
	// can only be a previous pod's that garbage collection (or that pod's
	// own cleanup) has not removed yet: replace it.
	if err := retryLeftover(ctx, func(c context.Context) error {
		_, err := d.client.NetworkingV1().NetworkPolicies(d.ns).Create(c, np, metav1.CreateOptions{})
		return err
	}, func(c context.Context) error {
		return d.client.NetworkingV1().NetworkPolicies(d.ns).Delete(c, name, metav1.DeleteOptions{})
	}); err != nil {
		d.deleteOwned(context.WithoutCancel(ctx), name, pod.UID)
		return nil, fmt.Errorf("kube: create network policy %s: %w", name, err)
	}
	sec := d.Secret(launchID, spec, dial)
	sec.OwnerReferences = []metav1.OwnerReference{owner}
	if err := retryLeftover(ctx, func(c context.Context) error {
		_, err := d.client.CoreV1().Secrets(d.ns).Create(c, sec, metav1.CreateOptions{})
		return err
	}, func(c context.Context) error {
		return d.client.CoreV1().Secrets(d.ns).Delete(c, name, metav1.DeleteOptions{})
	}); err != nil {
		d.deleteOwned(context.WithoutCancel(ctx), name, pod.UID)
		return nil, fmt.Errorf("kube: create secret %s: %w", name, err)
	}
	h := d.handleOwning(ctx, launchID, name, pod.UID)
	d.logins.Store(name, launchID)
	go func() {
		<-h.done
		d.logins.CompareAndDelete(name, launchID)
	}()
	return h, nil
}

// retryLeftover runs create, and on AlreadyExists deletes the leftover and
// runs it once more.
func retryLeftover(ctx context.Context, create, del func(context.Context) error) error {
	err := create(ctx)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	if derr := del(ctx); derr != nil && !apierrors.IsNotFound(derr) {
		return err
	}
	return create(ctx)
}

// reclaimLogin decides about the login pod name that a create found, and
// deletes it if it is an orphan; it reports whether the create may be
// retried. A pod is an orphan when it has ended (Succeeded or Failed), when
// it was created more than LoginTimeout ago (its deadline should have ended
// it), or when it is not a live login of this process. The API runs one
// replica and refuses a second login of a subscription itself, so a pod
// this process did not start, or started and has seen end, has no relay
// left. A pod already being deleted is busy, not an orphan: it goes on its
// own. After the delete it waits, bounded by the driver's timeout, for the
// pod to be gone, since a delete is graceful.
func (d *Driver) reclaimLogin(ctx context.Context, name string) bool {
	c, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	pod, err := d.client.CoreV1().Pods(d.ns).Get(c, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true
	}
	if err != nil || pod.DeletionTimestamp != nil {
		return false
	}
	launch := pod.Annotations[LaunchIDAnnotation]
	live, ok := d.logins.Load(name)
	ended := pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
	stale := !pod.CreationTimestamp.IsZero() && time.Since(pod.CreationTimestamp.Time) > runtime.LoginTimeout
	if !ended && !stale && ok && live == launch {
		return false
	}
	d.log.Info("kube: reclaiming an orphaned login pod", zap.String("pod", name), zap.String("phase", string(pod.Status.Phase)),
		zap.Bool("stale", stale), zap.Bool("this_process", ok && live == launch))
	d.logins.CompareAndDelete(name, launch)
	// Only the pod read above and what it owns: a leftover Secret or
	// NetworkPolicy of an older pod is replaced by startLogin itself.
	if err := d.deleteOwned(ctx, name, pod.UID); err != nil {
		d.log.Warn("kube: reclaim login pod failed", zap.String("pod", name), zap.Error(err))
		return false
	}
	for {
		if _, err := d.client.CoreV1().Pods(d.ns).Get(c, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return true
		}
		select {
		case <-c.Done():
			return false
		case <-time.After(d.poll):
		}
	}
}

// loginMeta is a login object's metadata: named and launch-labelled after
// the subscription, project-labelled with it (see the package comment of
// this file), and with LoginLabel.
func (d *Driver) loginMeta(launchID string, spec runtime.Spec) metav1.ObjectMeta {
	sub := spec.Login.SubscriptionID
	name := LoginObjectName(sub)
	m := metav1.ObjectMeta{
		Name:      name,
		Namespace: d.ns,
		Labels: map[string]string{
			PartOfLabel:    PartOfValue,
			ComponentLabel: ComponentValue,
			LaunchLabel:    strings.TrimPrefix(name, "harness-"),
			ProjectLabel:   sub,
			LoginLabel:     sub,
		},
		Annotations: map[string]string{LaunchIDAnnotation: launchID},
	}
	return m
}

// loginPod builds a claude-login launch's pod.
func (d *Driver) loginPod(launchID string, spec runtime.Spec, dial runtime.DialInfo) *corev1.Pod {
	meta := d.loginMeta(launchID, spec)
	// The pod alone is typed (IMM-3203): a login is not an agent, so a
	// type=agent selector never reaches an in-flight sign-in, nor the
	// login's Secret or NetworkPolicy.
	meta.Labels[TypeLabel] = TypeLogin
	d.markEnv(meta.Labels)
	tmp := resource.MustParse(TmpSize)
	scratch := resource.MustParse(LoginScratchSize)
	deadline := int64(runtime.LoginTimeout.Seconds())
	return &corev1.Pod{
		ObjectMeta: meta,
		Spec: corev1.PodSpec{
			Affinity:                      d.affinity.DeepCopy(),
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  ptr(false),
			EnableServiceLinks:            ptr(false),
			TerminationGracePeriodSeconds: ptr(gracePeriod),
			ActiveDeadlineSeconds:         &deadline,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:        ptr(true),
				RunAsUser:           ptr(UID),
				RunAsGroup:          ptr(UID),
				FSGroup:             ptr(UID),
				FSGroupChangePolicy: ptr(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            ContainerName,
				Image:           spec.Image,
				ImagePullPolicy: corev1.PullIfNotPresent,
				WorkingDir:      LoginHomeDir,
				EnvFrom:         []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: meta.Name}}}},
				Env: []corev1.EnvVar{
					{Name: "HUDDLE_HUB_ADDR", Value: dial.Addr},
					{Name: "HUDDLE_LAUNCH_ID", Value: launchID},
					{Name: LoginModeEnv, Value: LoginModeValue},
					{Name: LoginActionEnv, Value: spec.Login.Action},
					{Name: "CLAUDE_CONFIG_DIR", Value: LoginConfigDir},
					{Name: "HOME", Value: LoginHomeDir},
					{Name: "CLAUDE_SECURESTORAGE_CONFIG_DIR", Value: runtime.AuthMountPath},
					{Name: "BROWSER", Value: "/bin/false"},
				},
				Resources: d.resourcesWith(runtime.Resources{}, false), // not the agent memory floor (IMM-3205)
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot:             ptr(true),
					RunAsUser:                ptr(UID),
					RunAsGroup:               ptr(UID),
					Privileged:               ptr(false),
					AllowPrivilegeEscalation: ptr(false),
					ReadOnlyRootFilesystem:   ptr(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "auth", MountPath: runtime.AuthMountPath},
					{Name: "login", MountPath: LoginScratchDir},
					{Name: "tmp", MountPath: TmpDir},
				},
			}},
			Volumes: []corev1.Volume{
				{Name: "auth", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: spec.Login.AuthClaim}}},
				{Name: "login", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &scratch}}},
				{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: &tmp}}},
			},
		},
	}
}

// loginNetworkPolicy builds a claude-login launch's policy: no ingress, and
// egress to cluster DNS, the hub and the internet rule only.
func (d *Driver) loginNetworkPolicy(launchID string, spec runtime.Spec) *networkingv1.NetworkPolicy {
	tcp, udp := corev1.ProtocolTCP, corev1.ProtocolUDP
	port := func(p corev1.Protocol, n int32) networkingv1.NetworkPolicyPort {
		return networkingv1.NetworkPolicyPort{Protocol: &p, Port: ptr(intstr.FromInt32(n))}
	}
	meta := d.loginMeta(launchID, spec)
	egress := []networkingv1.NetworkPolicyEgressRule{
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "kube-system"}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
			}},
			Ports: []networkingv1.NetworkPolicyPort{port(udp, 53), port(tcp, 53)},
		},
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": d.hub.Namespace}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: copyMap(d.hub.PodLabels)},
			}},
			Ports: []networkingv1.NetworkPolicyPort{port(tcp, d.hub.Port)},
		},
	}
	egress = append(egress, InternetRules()...)
	return &networkingv1.NetworkPolicy{
		ObjectMeta: meta,
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{
				LaunchLabel: meta.Labels[LaunchLabel],
			}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Egress:      egress,
		},
	}
}

// loginSecret builds a claude-login launch's Secret: the hub token and
// nothing else (validateLogin refuses any Env).
func (d *Driver) loginSecret(launchID string, spec runtime.Spec, dial runtime.DialInfo) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: d.loginMeta(launchID, spec),
		Type:       corev1.SecretTypeOpaque,
		Immutable:  ptr(true),
		Data:       map[string][]byte{"HUDDLE_HUB_TOKEN": []byte(dial.Token)},
	}
}
