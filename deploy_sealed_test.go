package huddle

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3126: the SealedSecrets under deploy/dev and deploy/prod are in neither
// chart (the charts name each Secret and never hold one), so they stay, and
// these two tests keep guarding them. Everything else those directories held
// is rendered by the charts and is tested through chart_render_test.go.

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type sealedFile struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Spec struct {
		EncryptedData map[string]string `yaml:"encryptedData"`
	} `yaml:"spec"`
}

func readSealed(t *testing.T, path string) (sealedFile, int) {
	t.Helper()
	var s sealedFile
	dec := yaml.NewDecoder(strings.NewReader(mustRead(t, path)))
	n := 0
	for {
		var d sealedFile
		if err := dec.Decode(&d); err != nil {
			break
		}
		if d.Kind == "" {
			continue
		}
		s = d
		n++
	}
	return s, n
}

// TestFilesTokenSealedSecrets checks the sealed token Secrets once an admin
// has added them: files-token-agents-sealed.yaml in the agents namespace and
// files-token-api-sealed.yaml in the app's, both named huddle-files-token with
// the one key `token`. Absent files pass.
func TestFilesTokenSealedSecrets(t *testing.T) {
	for _, e := range deployEnvs {
		for file, ns := range map[string]string{"files-token-agents-sealed.yaml": e.agentsNS, "files-token-api-sealed.yaml": e.ns} {
			path := filepath.Join("deploy", e.name, file)
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
			s, n := readSealed(t, path)
			if n != 1 {
				t.Errorf("%s holds %d objects, want 1", path, n)
				continue
			}
			if s.Kind != "SealedSecret" || s.Metadata.Name != "huddle-files-token" || s.Metadata.Namespace != ns || len(s.Spec.EncryptedData) != 1 {
				t.Errorf("%s = %s %s/%s %v, want SealedSecret %s/huddle-files-token with one key", path, s.Kind, s.Metadata.Namespace, s.Metadata.Name, s.Spec.EncryptedData, ns)
			}
			if v, ok := s.Spec.EncryptedData["token"]; !ok || !strings.HasPrefix(v, "Ag") {
				t.Errorf("%s key token is missing or not a sealed value", path)
			}
		}
	}
}

// TestProdSealedSecrets pins the prod sealed secrets to the prod namespace and
// the keys the charts' Deployments read, the Google OAuth client's included.
func TestProdSealedSecrets(t *testing.T) {
	for file, want := range map[string]struct {
		name string
		keys []string
	}{
		"prod-services-sealed.yaml":   {"prod-services", []string{"postgres-password", "redis-password"}},
		"credentials-key-sealed.yaml": {"huddle-go-credentials-key", []string{"key"}},
		"google-oauth-sealed.yaml":    {"huddle-go-google-oauth", []string{"client-id", "client-secret"}},
	} {
		s, n := readSealed(t, filepath.Join("deploy/prod", file))
		if n != 1 {
			t.Errorf("%s holds %d objects, want 1", file, n)
			continue
		}
		var keys []string
		for k, v := range s.Spec.EncryptedData {
			keys = append(keys, k)
			if !strings.HasPrefix(v, "Ag") {
				t.Errorf("%s key %s is not a sealed value", file, k)
			}
		}
		sort.Strings(keys)
		if s.Kind != "SealedSecret" || s.Metadata.Name != want.name || s.Metadata.Namespace != "huddle-go-prod" || !reflect.DeepEqual(keys, want.keys) {
			t.Errorf("%s = %s %s/%s keys %v, want SealedSecret huddle-go-prod/%s keys %v",
				file, s.Kind, s.Metadata.Namespace, s.Metadata.Name, keys, want.name, want.keys)
		}
	}
}
