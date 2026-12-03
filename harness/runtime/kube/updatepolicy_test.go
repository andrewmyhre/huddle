package kube

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-2771: UpdatePolicy changes a started launch's NetworkPolicy in place,
// with the builder and the checks a launch has.

func startedLaunch(t *testing.T, d *Driver, s runtime.Spec) {
	t.Helper()
	if _, err := d.Start(context.Background(), launch, s, dial()); err != nil {
		t.Fatal(err)
	}
}

func policyOf(t *testing.T, d *Driver) *networkingv1.NetworkPolicy {
	t.Helper()
	np, err := d.client.NetworkingV1().NetworkPolicies(ns).Get(context.Background(), ObjectName(launch), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return np
}

// The policy after an update is the one a fresh launch with the new spec
// gets: the allow-list add and remove, a CIDR rule and the internet rule.
// Kills: building the rules anywhere but NetworkPolicy (assertion), not
// replacing the spec (assertion).
func TestUpdatePolicyMatchesAFreshLaunch(t *testing.T) {
	d, _ := cidrDriver(t, testFloorCIDRs)
	base := spec()
	startedLaunch(t, d, base)
	steps := []struct {
		name string
		eps  []runtime.ServiceEndpoint
		net  bool
	}{
		{"service added", []runtime.ServiceEndpoint{mediaService("tv", 8989)}, false},
		{"second service", []runtime.ServiceEndpoint{mediaService("tv", 8989), mediaService("movies", 7878)}, false},
		{"service removed", []runtime.ServiceEndpoint{mediaService("movies", 7878)}, false},
		{"cidr added", []runtime.ServiceEndpoint{mediaService("movies", 7878), {CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{80}}}, false},
		{"cidr removed", []runtime.ServiceEndpoint{mediaService("movies", 7878)}, false},
		{"internet on", []runtime.ServiceEndpoint{mediaService("movies", 7878)}, true},
		{"internet off", []runtime.ServiceEndpoint{mediaService("movies", 7878)}, false},
		{"everything off", nil, false},
	}
	for _, st := range steps {
		s := base
		s.ServiceEgress, s.InternetEgress = st.eps, st.net
		if err := d.UpdatePolicy(context.Background(), launch, s); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		got := policyOf(t, d)
		want := d.NetworkPolicy(launch, s)
		if !reflect.DeepEqual(got.Spec, want.Spec) {
			t.Errorf("%s: the updated policy differs from a fresh launch's:\n got %+v\nwant %+v", st.name, got.Spec, want.Spec)
		}
		// The rest of the object is what Start made.
		if len(got.OwnerReferences) != 1 || got.OwnerReferences[0].Kind != "Pod" {
			t.Errorf("%s: owner references = %+v", st.name, got.OwnerReferences)
		}
		if got.Annotations[LaunchIDAnnotation] != launch || got.Labels[ProjectLabel] != project {
			t.Errorf("%s: metadata = %+v %+v", st.name, got.Annotations, got.Labels)
		}
	}
}

// A refused spec changes nothing: the old policy stays, whatever the new
// spec asked for. Each refusal is a launch's own (floor, bound, private
// address, project id).
// Kills: updating before validating (assertion: the policy changed).
func TestUpdatePolicyRefusedKeepsTheOldPolicy(t *testing.T) {
	d, _ := cidrDriver(t, testFloorCIDRs)
	base := spec()
	base.ServiceEgress = []runtime.ServiceEndpoint{mediaService("tv", 8989)}
	startedLaunch(t, d, base)
	before := policyOf(t, d).Spec
	many := make([]runtime.ServiceEndpoint, MaxServiceEgress+1)
	for i := range many {
		many[i] = mediaService(fmt.Sprintf("s%d", i), 8080)
	}
	for name, mod := range map[string]func(*runtime.Spec){
		"floor namespace": func(s *runtime.Spec) {
			s.ServiceEgress = []runtime.ServiceEndpoint{{Namespace: "kube-system", Selector: map[string]string{"k8s-app": "x"}, Port: 443}}
		},
		"too many": func(s *runtime.Spec) { s.ServiceEgress = many },
		"cidr in floor": func(s *runtime.Spec) {
			s.ServiceEgress = []runtime.ServiceEndpoint{{CIDR: "10.1.2.3/32", Ports: []int32{}}}
		},
		"private provider": func(s *runtime.Spec) {
			s.ProviderEgress = []runtime.Endpoint{{CIDR: "192.168.77.99/32", Port: 443}}
		},
		"bad project": func(s *runtime.Spec) { s.ProjectID = "nope" },
	} {
		t.Run(name, func(t *testing.T) {
			s := base
			mod(&s)
			if err := d.UpdatePolicy(context.Background(), launch, s); err == nil {
				t.Fatal("a spec a launch would refuse was applied")
			}
			if got := policyOf(t, d).Spec; !reflect.DeepEqual(got, before) {
				t.Errorf("the policy changed:\n got %+v\nwant %+v", got, before)
			}
		})
	}
}

// An API failure on the update leaves the old policy and says so; a policy
// that is gone, or another launch's, is not rewritten.
// Kills: ignoring the update's error (assertion), dropping the ownership
// check (assertion).
func TestUpdatePolicyFailures(t *testing.T) {
	t.Run("update fails", func(t *testing.T) {
		d, cs := cidrDriver(t, testFloorCIDRs)
		base := spec()
		startedLaunch(t, d, base)
		before := policyOf(t, d).Spec
		cs.PrependReactor("update", "networkpolicies", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, nil, errors.New("forbidden")
		})
		s := base
		s.InternetEgress = true
		if err := d.UpdatePolicy(context.Background(), launch, s); err == nil {
			t.Fatal("a failed update reported success")
		}
		if got := policyOf(t, d).Spec; !reflect.DeepEqual(got, before) {
			t.Error("a failed update changed the policy")
		}
	})
	t.Run("missing", func(t *testing.T) {
		d, _ := cidrDriver(t, testFloorCIDRs)
		if err := d.UpdatePolicy(context.Background(), launch, spec()); !errors.Is(err, runtime.ErrHarnessGone) {
			t.Fatalf("updating a policy that does not exist = %v, want ErrHarnessGone", err)
		}
	})
	t.Run("another launch's", func(t *testing.T) {
		d, _ := cidrDriver(t, testFloorCIDRs)
		startedLaunch(t, d, spec())
		np := policyOf(t, d)
		np.Annotations[LaunchIDAnnotation] = "someone-else"
		if _, err := d.client.NetworkingV1().NetworkPolicies(ns).Update(context.Background(), np, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		s := spec()
		s.InternetEgress = true
		if err := d.UpdatePolicy(context.Background(), launch, s); err == nil {
			t.Fatal("another launch's policy was rewritten")
		}
	})
	t.Run("empty launch id", func(t *testing.T) {
		d, _ := cidrDriver(t, testFloorCIDRs)
		if err := d.UpdatePolicy(context.Background(), "", spec()); err == nil {
			t.Fatal("empty launch id accepted")
		}
	})
}

// CheckPolicyAccess reads the RBAC with a review per verb, and only when
// both are allowed are updates on. A Forbidden from an update itself is never
// read as "unsupported".
// Kills: enabling on one verb (assertion), not resetting the flag (assertion),
// treating a review error as allowed (assertion), asking for the wrong verb or
// resource (assertion on what was asked).
func TestCheckPolicyAccess(t *testing.T) {
	type ask struct{ verb, resource, group, ns string }
	run := func(t *testing.T, allowed map[string]bool, reviewErr error) (*Driver, []ask, []string, error) {
		d, cs := cidrDriver(t, testFloorCIDRs)
		var asked []ask
		cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			rev := a.(k8stesting.CreateAction).GetObject().(*authzv1.SelfSubjectAccessReview)
			ra := rev.Spec.ResourceAttributes
			asked = append(asked, ask{ra.Verb, ra.Resource, ra.Group, ra.Namespace})
			if reviewErr != nil {
				return true, nil, reviewErr
			}
			rev.Status.Allowed = allowed[ra.Verb]
			return true, rev, nil
		})
		denied, err := d.CheckPolicyAccess(context.Background())
		return d, asked, denied, err
	}
	t.Run("both allowed", func(t *testing.T) {
		d, asked, denied, err := run(t, map[string]bool{"get": true, "update": true}, nil)
		if err != nil || len(denied) != 0 || !d.PolicyUpdatesEnabled() {
			t.Fatalf("err %v denied %v enabled %v", err, denied, d.PolicyUpdatesEnabled())
		}
		want := []ask{{"get", "networkpolicies", "networking.k8s.io", ns}, {"update", "networkpolicies", "networking.k8s.io", ns}}
		if !reflect.DeepEqual(asked, want) {
			t.Errorf("asked %+v, want %+v", asked, want)
		}
	})
	for _, c := range []struct {
		name    string
		allowed map[string]bool
		denied  []string
	}{
		{"get denied", map[string]bool{"update": true}, []string{"get"}},
		{"update denied", map[string]bool{"get": true}, []string{"update"}},
		{"both denied", nil, []string{"get", "update"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, denied, err := run(t, c.allowed, nil)
			if err != nil || !reflect.DeepEqual(denied, c.denied) || d.PolicyUpdatesEnabled() {
				t.Errorf("err %v denied %v enabled %v", err, denied, d.PolicyUpdatesEnabled())
			}
		})
	}
	t.Run("review fails", func(t *testing.T) {
		d, _, _, err := run(t, map[string]bool{"get": true, "update": true}, errors.New("apiserver down"))
		if err == nil || d.PolicyUpdatesEnabled() {
			t.Errorf("err %v enabled %v", err, d.PolicyUpdatesEnabled())
		}
	})
	t.Run("default off, and a later denial turns it off", func(t *testing.T) {
		d, _ := cidrDriver(t, testFloorCIDRs)
		if d.PolicyUpdatesEnabled() {
			t.Fatal("updates on before any check")
		}
		d.policyUpdates.Store(true)
		d2, cs := cidrDriver(t, testFloorCIDRs)
		d2.policyUpdates.Store(true)
		cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, a.(k8stesting.CreateAction).GetObject(), nil // Allowed false
		})
		if _, err := d2.CheckPolicyAccess(context.Background()); err != nil || d2.PolicyUpdatesEnabled() {
			t.Errorf("err %v enabled %v", err, d2.PolicyUpdatesEnabled())
		}
	})
}
