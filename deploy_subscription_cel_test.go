// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package huddle

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/andrewmyhre/huddle/harness/runtime"
	"github.com/andrewmyhre/huddle/harness/runtime/kube"
	"github.com/andrewmyhre/huddle/settings"
)

// celSessionSubscriptionSpec is a session launch on a subscription (IMM-2958),
// as the planner hands it to the driver: the project's own volumes, the
// subscription and the provider blocks its hosts resolve to.
func celSessionSubscriptionSpec() runtime.Spec {
	return runtime.Spec{
		ProjectID: celProject, SessionID: celOther, Image: settings.DefaultKubeImageRepo + ":abc123",
		Env:            map[string]string{"HUDDLE_PROVIDER": "subscription", "HUDDLE_MODEL": "sonnet"},
		SubscriptionID: celSubscription,
		// The CLI's two hosts as the launch resolves them (SubscriptionHosts):
		// provider blocks on 443, not the internet rule.
		ProviderEgress: []runtime.Endpoint{{CIDR: "160.79.104.10/32", Port: 443}, {CIDR: "2607:6bc0::10/128", Port: 443}},
	}
}

// TestAgentsPolicyAdmitsASessionOnASubscription: in dev and prod, admission
// admits the driver's real pod of a session on a subscription (the project's
// two claims plus claude-auth-<uuid> under huddle-go/subscription=<uuid>) and
// its network policy, and refuses the pod when the label or the claim does not
// match, or when another project's claim comes with it.
func TestAgentsPolicyAdmitsASessionOnASubscription(t *testing.T) {
	for _, e := range []deployEnv{devEnv, prodEnv} {
		t.Run(e.name, func(t *testing.T) {
			ps := loadPolicies(t, e.dir+"/agents-policy.yaml")
			pods, nps := ps[e.policy+"harness-pods"], ps[e.policy+"harness-netpols"]
			d := celDriverFor(t, e)
			spec := celSessionSubscriptionSpec()
			pod := d.Pod(celLaunch, spec, runtime.DialInfo{Addr: "hub:8080", Token: "t"})

			// The planned pod has the label and the volume the policy needs.
			if got := pod.Labels[kube.LoginLabel]; got != celSubscription {
				t.Fatalf("pod %s = %q, want %q", kube.LoginLabel, got, celSubscription)
			}
			auth := func(p *corev1.Pod) *corev1.PersistentVolumeClaimVolumeSource {
				for _, v := range p.Spec.Volumes {
					if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName != "project-"+celProject+"-files" &&
						v.PersistentVolumeClaim.ClaimName != "project-"+celProject+"-sessions" {
						return v.PersistentVolumeClaim
					}
				}
				t.Fatal("the session pod has no auth claim")
				return nil
			}
			if got := auth(pod).ClaimName; got != "claude-auth-"+celSubscription {
				t.Fatalf("auth claim = %q, want claude-auth-%s", got, celSubscription)
			}

			mustAllow(t, "session pod on a subscription", pods.eval(t, "CREATE", e.apiUser(), pod, nil))
			mustAllow(t, "session pod on a subscription, server-defaulted", pods.eval(t, "CREATE", e.apiUser(), defaulted(pod), nil))
			np := d.NetworkPolicy(celLaunch, spec)
			mustAllow(t, "network policy of a session on a subscription", nps.eval(t, "CREATE", e.apiUser(), np, nil))
			var blocks []string
			for _, r := range np.Spec.Egress {
				for _, to := range r.To {
					if to.IPBlock != nil {
						blocks = append(blocks, to.IPBlock.CIDR)
					}
				}
			}
			if !slices.Contains(blocks, "160.79.104.10/32") && !slices.Contains(blocks, "160.79.104.0/23") {
				t.Errorf("egress blocks = %v, want the Anthropic address allowed", blocks)
			}
			if slices.Contains(blocks, "0.0.0.0/0") {
				t.Errorf("egress blocks = %v: a subscription launch with the toggle off got the internet rule", blocks)
			}

			for name, mut := range map[string]func(*corev1.Pod){
				"no subscription label":        func(p *corev1.Pod) { delete(p.Labels, kube.LoginLabel) },
				"another subscription's claim": func(p *corev1.Pod) { auth(p).ClaimName = "claude-auth-" + celOther },
				"label of another":             func(p *corev1.Pod) { p.Labels[kube.LoginLabel] = celOther },
				"label not a uuid": func(p *corev1.Pod) {
					p.Labels[kube.LoginLabel] = "x"
				},
				"claim suffix trick":      func(p *corev1.Pod) { auth(p).ClaimName = "claude-auth-" + celSubscription + "x" },
				"another project's claim": func(p *corev1.Pod) { auth(p).ClaimName = "project-" + celOther + "-files" },
			} {
				bad := pod.DeepCopy()
				mut(bad)
				mustRefuse(t, name, pods.eval(t, "CREATE", e.apiUser(), bad, nil))
			}
		})
	}
}
