package huddle

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// IMM-3126: SealedSecrets are in neither chart, so deploy/<env>/*-sealed.yaml
// stay (deploy/README.md) and these two tests pin them.

// rawDir is the environment's directory of sealed secrets.
func (e deployEnv) rawDir() string { return "deploy/" + e.name }

// decodeRaw decodes every document of a file under deploy/<env>.
func decodeRaw(t *testing.T, path string) []any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs []any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var d any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		docs = append(docs, d)
	}
	return docs
}

// TestFilesTokenSealedSecrets checks the sealed token Secrets once an admin
// has added them (deploy/README.md): files-token-agents-sealed.yaml
// in the agents namespace and files-token-api-sealed.yaml in the app's, both
// named huddle-files-token with the one key `token`. Absent files pass: they
// cannot exist before the admin seals them.
func TestFilesTokenSealedSecrets(t *testing.T) { forEachEnv(t, checkFilesTokenSealedSecrets) }

func checkFilesTokenSealedSecrets(t *testing.T, e deployEnv) {
	for file, ns := range map[string]string{"files-token-agents-sealed.yaml": e.agentsNS, "files-token-api-sealed.yaml": e.ns} {
		path := filepath.Join(e.rawDir(), file)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		docs := decodeRaw(t, path)
		if len(docs) != 1 {
			t.Errorf("%s holds %d objects, want 1", path, len(docs))
			continue
		}
		b, _ := yaml.Marshal(docs[0])
		var s struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Spec struct {
				EncryptedData map[string]string `yaml:"encryptedData"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		if s.Kind != "SealedSecret" || s.Metadata.Name != "huddle-files-token" || s.Metadata.Namespace != ns || len(s.Spec.EncryptedData) != 1 {
			t.Errorf("%s = %s %s/%s %v, want SealedSecret %s/huddle-files-token with one key", path, s.Kind, s.Metadata.Namespace, s.Metadata.Name, s.Spec.EncryptedData, ns)
		}
		if v, ok := s.Spec.EncryptedData["token"]; !ok || !strings.HasPrefix(v, "Ag") {
			t.Errorf("%s key token is missing or not a sealed value", path)
		}
	}
}

// TestProdSealedSecrets pins the prod sealed secrets to the prod namespace
// and the keys the huddle chart's api, postgres and redis read, the Google
// OAuth client's included (sealed for the prod client, deploy/README.md).
func TestProdSealedSecrets(t *testing.T) {
	type sealed struct {
		Kind     string `yaml:"kind"`
		Metadata struct {
			Name      string `yaml:"name"`
			Namespace string `yaml:"namespace"`
		} `yaml:"metadata"`
		Spec struct {
			EncryptedData map[string]string `yaml:"encryptedData"`
		} `yaml:"spec"`
	}
	for file, want := range map[string]struct {
		name string
		keys []string
	}{
		"prod-services-sealed.yaml":   {"prod-services", []string{"postgres-password", "redis-password"}},
		"credentials-key-sealed.yaml": {"huddle-go-credentials-key", []string{"key"}},
		"google-oauth-sealed.yaml":    {"huddle-go-google-oauth", []string{"client-id", "client-secret"}},
	} {
		docs := decodeRaw(t, filepath.Join(prodEnv.rawDir(), file))
		if len(docs) != 1 {
			t.Errorf("%s holds %d objects, want 1", file, len(docs))
			continue
		}
		b, _ := yaml.Marshal(docs[0])
		var s sealed
		if err := yaml.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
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
