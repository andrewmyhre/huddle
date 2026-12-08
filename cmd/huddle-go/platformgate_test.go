package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func platformClient(version string) kubernetes.Interface {
	if version == "" {
		return fake.NewSimpleClientset()
	}
	return fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: platformConfigMap, Namespace: "huddle-go-dev"},
		Data:       map[string]string{"version": version},
	})
}

func TestPlatformGate(t *testing.T) {
	cases := []struct {
		name, have, min string
		wantErr         []string // substrings; nil means success
	}{
		{"lower fails naming both", "0.1.0", "0.2.0", []string{"0.2.0", "0.1.0", "helm upgrade huddle-platform", "Argo"}},
		{"lower major fails", "1.9.9", "2.0.0", []string{"2.0.0", "1.9.9"}},
		{"numeric not lexical", "0.9.0", "0.10.0", []string{"0.10.0", "0.9.0"}},
		{"higher major, lower minor passes", "1.0.0", "0.5.0", nil},
		{"higher minor, lower patch passes", "0.3.0", "0.2.9", nil},
		{"lower minor, higher patch fails", "0.1.9", "0.2.0", []string{"0.2.0", "0.1.9"}},
		{"equal passes", "0.2.0", "0.2.0", nil},
		{"higher passes", "0.10.0", "0.9.0", nil},
		{"missing configmap fails", "", "0.2.0", []string{"huddle-go-platform", "0.2.0", "helm upgrade huddle-platform"}},
		{"env unset skips", "", "", nil},
		{"malformed cluster version", "banana", "0.2.0", []string{"banana", "MAJOR.MINOR.PATCH"}},
		{"malformed minimum", "0.2.0", "v2", []string{"HUDDLE_PLATFORM_MIN_VERSION", "v2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkPlatformVersion(context.Background(), platformClient(c.have), "huddle-go-dev", c.min)
			if c.wantErr == nil {
				if err != nil {
					t.Fatalf("want success, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want an error containing %v, got none", c.wantErr)
			}
			for _, s := range c.wantErr {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q lacks %q", err, s)
				}
			}
		})
	}
}

func TestRefusePlatformTooOldUsesEnvAndClient(t *testing.T) {
	t.Setenv(platformMinVersionEnv, "")
	if err := refusePlatformTooOld(context.Background()); err != nil {
		t.Fatalf("unset env must skip: %v", err)
	}
	old := inCluster
	defer func() { inCluster = old }()
	inCluster = func() (kubernetes.Interface, string, error) { return platformClient("0.1.0"), "huddle-go-dev", nil }
	t.Setenv(platformMinVersionEnv, "0.2.0")
	if err := refusePlatformTooOld(context.Background()); err == nil || !strings.Contains(err.Error(), "0.1.0") {
		t.Fatalf("want a too-old error, got %v", err)
	}
	t.Setenv(platformMinVersionEnv, "0.1.0")
	if err := refusePlatformTooOld(context.Background()); err != nil {
		t.Fatalf("equal must pass: %v", err)
	}
}

func fastRetries(t *testing.T) *int {
	t.Helper()
	oldSleep, oldWin, oldFirst := platformSleep, platformRetryWindow, platformRetryFirst
	sleeps := new(int)
	platformSleep = func(context.Context, time.Duration) { *sleeps++ }
	platformRetryWindow, platformRetryFirst = 60*time.Second, time.Second
	t.Cleanup(func() { platformSleep, platformRetryWindow, platformRetryFirst = oldSleep, oldWin, oldFirst })
	return sleeps
}

func failingGets(c *fake.Clientset, err error, failures int) *int {
	gets := new(int)
	c.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		*gets++
		if *gets <= failures {
			return true, nil, err
		}
		return false, nil, nil
	})
	return gets
}

func TestPlatformGateRetriesTransientErrors(t *testing.T) {
	sleeps := fastRetries(t)
	c := platformClient("0.2.0").(*fake.Clientset)
	gets := failingGets(c, errors.New("connection refused"), 2)
	if err := checkPlatformVersion(context.Background(), c, "huddle-go-dev", "0.2.0"); err != nil {
		t.Fatalf("transient errors then success must pass: %v", err)
	}
	if *gets != 3 || *sleeps != 2 {
		t.Fatalf("gets = %d, sleeps = %d, want 3 and 2", *gets, *sleeps)
	}
}

func TestPlatformGateGivesUpOnAPersistentTransientError(t *testing.T) {
	sleeps := fastRetries(t)
	c := platformClient("0.2.0").(*fake.Clientset)
	failingGets(c, errors.New("connection refused"), 1000)
	err := checkPlatformVersion(context.Background(), c, "huddle-go-dev", "0.2.0")
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("want the last error, got %v", err)
	}
	if *sleeps < 3 || *sleeps > 7 {
		t.Fatalf("sleeps = %d, want a bounded handful within the 60s window", *sleeps)
	}
}

func TestPlatformGateDoesNotRetryDefinitiveErrors(t *testing.T) {
	gr := schema.GroupResource{Resource: "configmaps"}
	for name, e := range map[string]error{
		"not found":    apierrors.NewNotFound(gr, platformConfigMap),
		"forbidden":    apierrors.NewForbidden(gr, platformConfigMap, errors.New("no")),
		"unauthorized": apierrors.NewUnauthorized("no"),
	} {
		t.Run(name, func(t *testing.T) {
			sleeps := fastRetries(t)
			c := platformClient("0.2.0").(*fake.Clientset)
			gets := failingGets(c, e, 1000)
			if err := checkPlatformVersion(context.Background(), c, "huddle-go-dev", "0.2.0"); err == nil {
				t.Fatal("want an error")
			}
			if *gets != 1 || *sleeps != 0 {
				t.Fatalf("gets = %d, sleeps = %d, want one get and no retry", *gets, *sleeps)
			}
		})
	}
}
