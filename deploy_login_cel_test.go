// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package huddle

import (
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/settings"
)

// celSubscription is the claude-login launch's subscription in these tests.
const celSubscription = "5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77"

func celLoginSpec() runtime.Spec {
	return runtime.Spec{
		Image:      settings.DefaultKubeImageRepo + ":abc123",
		LaunchKind: runtime.LaunchKindClaudeLogin,
		Login:      &runtime.LoginSpec{SubscriptionID: celSubscription, AuthClaim: "claude-auth-" + celSubscription, Action: runtime.LoginActionLogin},
	}
}

// TestAgentsPolicyAdmitsTheLoginPod (IMM-2961): in dev and prod, admission
// admits the driver's claude-login pod (its subscription's auth claim under
// its own huddle-go/subscription label) and its network policy (DNS, the hub
// and the internet rule), and refuses an auth claim that is not its own.
func TestAgentsPolicyAdmitsTheLoginPod(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			ps := loadPolicies(t, e.dir+"/agents-policy.yaml")
			pods, nps := ps[e.policy+"harness-pods"], ps[e.policy+"harness-netpols"]
			d := celDriverFor(t, e)
			pod := d.Pod(celLaunch, celLoginSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"})
			mustAllow(t, "login pod", pods.eval(t, "CREATE", e.apiUser(), pod, nil))
			mustAllow(t, "login pod, server-defaulted", pods.eval(t, "CREATE", e.apiUser(), defaulted(pod), nil))
			mustAllow(t, "login network policy", nps.eval(t, "CREATE", e.apiUser(), d.NetworkPolicy(celLaunch, celLoginSpec()), nil))

			auth := func(p *corev1.Pod) *corev1.PersistentVolumeClaimVolumeSource {
				for _, v := range p.Spec.Volumes {
					if v.PersistentVolumeClaim != nil {
						return v.PersistentVolumeClaim
					}
				}
				t.Fatal("login pod has no claim")
				return nil
			}
			for name, mut := range map[string]func(*corev1.Pod){
				"another subscription's claim": func(p *corev1.Pod) { auth(p).ClaimName = "claude-auth-" + celOther },
				"no subscription label":        func(p *corev1.Pod) { delete(p.Labels, kube.LoginLabel) },
				"subscription label not uuid": func(p *corev1.Pod) {
					p.Labels[kube.LoginLabel] = "x"
					auth(p).ClaimName = "claude-auth-x"
				},
				"label of the claimed other": func(p *corev1.Pod) { p.Labels[kube.LoginLabel] = celOther },
				"claim suffix trick":         func(p *corev1.Pod) { auth(p).ClaimName = "claude-auth-" + celSubscription + "x" },
				"project claim of the uuid":  func(p *corev1.Pod) { auth(p).ClaimName = "project-" + celOther + "-files" },
			} {
				bad := pod.DeepCopy()
				mut(bad)
				mustRefuse(t, name, pods.eval(t, "CREATE", e.apiUser(), bad, nil))
			}
			// A session pod may not mount an auth claim without the label.
			session := celDriverFor(t, e).Pod(celLaunch, celSpec(), runtime.DialInfo{Addr: "hub:8080", Token: "t"})
			session.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "claude-auth-" + celSubscription
			mustRefuse(t, "session pod with an auth claim and no label", pods.eval(t, "CREATE", e.apiUser(), session, nil))
		})
	}
}
