package huddle

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func policyWith(t *testing.T, validation string) celPolicy {
	t.Helper()
	var p celPolicy
	doc := "kind: ValidatingAdmissionPolicy\nmetadata:\n  name: probe\nspec:\n  variables:\n  - name: v\n    expression: \"'x'\"\n  validations:\n  - expression: \"" + validation + "\"\n"
	if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// The test environment must refuse what the live API server refuses
// (IMM-2783: cel.bind), and must not be stricter or looser by a version.
func TestAPIServerCELEnvironmentRefusesWhatTheServerRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, expr string
		refused    bool
		contains   string
	}{
		{"valid", "request.operation == 'CREATE' && variables.v == 'x' && object.spec.a.all(x, x > 1)", false, ""},
		{"cel.bind (IMM-2783)", "cel.bind(a, 1, a == 1)", true, "undeclared reference to 'cel'"},
		// includes is introduced after the compatibility version the server
		// builds its VAP env with (1.36 on a 1.37 binary).
		{"list includes is ahead of the server's env", "[1,2].includes(1)", true, "includes"},
		{"typo in request field", "request.operaton == 'CREATE'", true, "operaton"},
		{"unknown variable", "variables.nope == 'x'", true, "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkAgainstAPIServer(policyWith(t, tc.expr))
			if tc.refused != (err != nil) {
				t.Fatalf("refused=%v, want %v (err %v)", err != nil, tc.refused, err)
			}
			if tc.refused && !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("error %q lacks %q", err, tc.contains)
			}
		})
	}
}

// The evaluation env (dyn request) has the same language rules: a bind or an
// unreleased function must not compile there either.
func TestEvalEnvironmentRefusesIncludes(t *testing.T) {
	env := celEnv(t)
	if _, iss := env.Compile("[1,2].includes(1)"); iss.Err() == nil {
		t.Fatal("includes compiled in the eval env")
	}
	if _, iss := env.Compile("cel.bind(a, 1, a == 1)"); iss.Err() == nil {
		t.Fatal("cel.bind compiled in the eval env")
	}
}
