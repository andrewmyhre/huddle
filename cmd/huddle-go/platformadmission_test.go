package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func admissionClient(data map[string]string) *fake.Clientset {
	return fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: platformConfigMap, Namespace: "huddle-go-dev"},
		Data:       data,
	})
}

// IMM-3146: the published list is read from the platform ConfigMap.
func TestPlatformAdmissionReadsThePublishedList(t *testing.T) {
	p := newPlatformAdmission(admissionClient(map[string]string{"version": "0.4.0", "admittedStorageClasses": "longhorn, nfs,"}), "huddle-go-dev")
	got, known, err := p.AdmittedClasses(context.Background())
	if err != nil || !known || !reflect.DeepEqual(got, []string{"longhorn", "nfs"}) {
		t.Errorf("got %v known=%v err=%v, want [longhorn nfs] known", got, known, err)
	}
}

// IMM-3152: a platform from before the rename publishes only the old key, and
// the new key wins when both are present.
func TestPlatformAdmissionFallsBackToTheOldKey(t *testing.T) {
	old := newPlatformAdmission(admissionClient(map[string]string{"projectVolumeClasses": "longhorn, nfs"}), "huddle-go-dev")
	got, known, err := old.AdmittedClasses(context.Background())
	if err != nil || !known || !reflect.DeepEqual(got, []string{"longhorn", "nfs"}) {
		t.Errorf("old key only: got %v known=%v err=%v, want [longhorn nfs] known", got, known, err)
	}
	both := newPlatformAdmission(admissionClient(map[string]string{"projectVolumeClasses": "longhorn", "admittedStorageClasses": "nfs"}), "huddle-go-dev")
	got, known, err = both.AdmittedClasses(context.Background())
	if err != nil || !known || !reflect.DeepEqual(got, []string{"nfs"}) {
		t.Errorf("both keys: got %v known=%v err=%v, want [nfs] (the new key wins)", got, known, err)
	}
}

// An older platform has no key, no ConfigMap or no right to read it: only
// longhorn is taken as admitted, and known says the list was not published.
func TestPlatformAdmissionOlderPlatformIsLonghornOnly(t *testing.T) {
	missingKey := admissionClient(map[string]string{"version": "0.3.0"})
	noMap := fake.NewSimpleClientset()
	forbidden := fake.NewSimpleClientset()
	forbidden.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, platformConfigMap, errors.New("no"))
	})
	for name, c := range map[string]*fake.Clientset{"missing key": missingKey, "no ConfigMap": noMap, "forbidden": forbidden} {
		got, known, err := newPlatformAdmission(c, "huddle-go-dev").AdmittedClasses(context.Background())
		if err != nil || known || !reflect.DeepEqual(got, []string{"longhorn"}) {
			t.Errorf("%s: got %v known=%v err=%v, want [longhorn] unknown", name, got, known, err)
		}
	}
}

func TestPlatformAdmissionTransientErrorIsAnError(t *testing.T) {
	c := fake.NewSimpleClientset()
	c.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection reset")
	})
	if _, _, err := newPlatformAdmission(c, "huddle-go-dev").AdmittedClasses(context.Background()); err == nil {
		t.Error("a transient read error was swallowed")
	}
}

// The read is reused for the TTL, then repeated, so an admin's change shows up.
func TestPlatformAdmissionCachesThenRefreshes(t *testing.T) {
	c := admissionClient(map[string]string{"projectVolumeClasses": "longhorn"})
	now := time.Unix(1000, 0)
	p := newPlatformAdmission(c, "huddle-go-dev")
	p.now = func() time.Time { return now }
	reads := func() int {
		n := 0
		for _, a := range c.Actions() {
			if a.GetVerb() == "get" && a.GetResource().Resource == "configmaps" {
				n++
			}
		}
		return n
	}
	ctx := context.Background()
	p.AdmittedClasses(ctx)
	p.AdmittedClasses(ctx)
	if reads() != 1 {
		t.Fatalf("reads = %d, want 1 within the TTL", reads())
	}
	now = now.Add(platformAdmissionTTL + time.Second)
	p.AdmittedClasses(ctx)
	if reads() != 2 {
		t.Errorf("reads = %d, want 2 after the TTL", reads())
	}
}
