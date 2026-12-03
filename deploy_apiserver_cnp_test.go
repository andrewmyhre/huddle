package huddle

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime/kube"
)

// TestAPIServerCiliumPolicy pins agents-apiserver-cnp.yaml (IMM-2912): under
// Cilium the API server is the reserved kube-apiserver identity, which a
// NetworkPolicy ipBlock cannot select, so one CiliumNetworkPolicy allows it.
// It must grant no more than the per-launch ipBlock rule does: that one
// entity, on the one port api.yaml's HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS
// names, for harness pods in the environment's agents namespace.
func TestAPIServerCiliumPolicy(t *testing.T) {
	forEachEnv(t, func(t *testing.T, e deployEnv) {
		docs := decodeAll(t, e.dir+"/agents-apiserver-cnp.yaml")
		if len(docs) != 1 {
			t.Fatalf("%d documents, want 1", len(docs))
		}
		m := docs[0].(map[string]any)
		md := m["metadata"].(map[string]any)
		if m["apiVersion"] != "cilium.io/v2" || m["kind"] != "CiliumNetworkPolicy" || md["namespace"] != e.agentsNS {
			t.Errorf("got %v %v in %v, want a cilium.io/v2 CiliumNetworkPolicy in %s", m["apiVersion"], m["kind"], md["namespace"], e.agentsNS)
		}
		spec := m["spec"].(map[string]any)
		wantSel := map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/component": "harness"}}
		if !reflect.DeepEqual(spec["endpointSelector"], wantSel) {
			t.Errorf("endpointSelector = %v, want %v", spec["endpointSelector"], wantSel)
		}
		if _, ok := spec["ingress"]; ok {
			t.Error("the policy must not carry ingress rules")
		}
		// The port is the one the API's per-launch rule uses.
		eps, err := kube.ParseEndpoints(apiEnv(t, e)["HUDDLE_RUNTIME_KUBERNETES_APISERVER_EGRESS"])
		if err != nil || len(eps) != 1 {
			t.Fatalf("api.yaml apiserver egress: %v", err)
		}
		wantEgress := []any{map[string]any{
			"toEntities": []any{"kube-apiserver"},
			"toPorts":    []any{map[string]any{"ports": []any{map[string]any{"port": strconv.Itoa(int(eps[0].Port)), "protocol": "TCP"}}}},
		}}
		if !reflect.DeepEqual(spec["egress"], wantEgress) {
			t.Errorf("egress = %v, want %v", spec["egress"], wantEgress)
		}
	})
}
