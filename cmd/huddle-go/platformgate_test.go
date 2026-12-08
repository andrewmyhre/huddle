package main

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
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
