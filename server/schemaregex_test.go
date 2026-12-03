package server

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// portableCorpus is testdata/portable-patterns.json: patterns RE2 and
// ECMA-262 read the same way, each with strings it matches and strings it
// does not, and patterns refused with the reason. The Claude harness's
// tests run the same file through its RE2 (re2js) and JavaScript's RegExp,
// so the two sides are checked against one list.
type portableCorpus struct {
	Portable []struct {
		Pattern string   `json:"pattern"`
		Match   []string `json:"match"`
		NoMatch []string `json:"nomatch"`
	} `json:"portable"`
	Refused []struct {
		Pattern string `json:"pattern"`
		Why     string `json:"why"`
	} `json:"refused"`
}

func readPortableCorpus(t *testing.T) portableCorpus {
	t.Helper()
	b, err := os.ReadFile("testdata/portable-patterns.json")
	if err != nil {
		t.Fatal(err)
	}
	var c portableCorpus
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Portable) == 0 || len(c.Refused) == 0 {
		t.Fatalf("corpus has %d portable and %d refused patterns, want both", len(c.Portable), len(c.Refused))
	}
	return c
}

// TestCheckPatternPortable (IMM-2195): each portable pattern is accepted,
// as a pattern value and as a patternProperties key, and Go's RE2 matches
// its strings as the corpus says; each refused one is refused, both ways,
// with its reason.
func TestCheckPatternPortable(t *testing.T) {
	t.Parallel()
	c := readPortableCorpus(t)
	schemas := func(p string) []string {
		q := strconv.Quote(p)
		return []string{`{"type":"string","pattern":` + q + `}`, `{"type":"object","patternProperties":{` + q + `:{}}}`}
	}
	for _, p := range c.Portable {
		if err := checkPatternPortable(p.Pattern); err != nil {
			t.Errorf("checkPatternPortable(%q) = %v, want nil", p.Pattern, err)
			continue
		}
		for _, s := range schemas(p.Pattern) {
			if _, err := parseOutputSchema(json.RawMessage(s)); err != nil {
				t.Errorf("parseOutputSchema(%s) = %v, want nil", s, err)
			}
		}
		re := regexp.MustCompile(p.Pattern)
		for _, s := range p.Match {
			if !re.MatchString(s) {
				t.Errorf("%q does not match %q in Go, want a match", p.Pattern, s)
			}
		}
		for _, s := range p.NoMatch {
			if re.MatchString(s) {
				t.Errorf("%q matches %q in Go, want none", p.Pattern, s)
			}
		}
	}
	for _, r := range c.Refused {
		err := checkPatternPortable(r.Pattern)
		if err == nil || !strings.Contains(err.Error(), r.Why) {
			t.Errorf("checkPatternPortable(%q) = %v, want one containing %q", r.Pattern, err, r.Why)
			continue
		}
		for _, s := range schemas(r.Pattern) {
			if _, err := parseOutputSchema(json.RawMessage(s)); err == nil || !strings.Contains(err.Error(), r.Why) {
				t.Errorf("parseOutputSchema(%s) = %v, want one containing %q", s, err, r.Why)
			}
		}
	}
}

// TestCheckPatternPortableSaysWhere: the error quotes the pattern and the
// character where it goes wrong.
func TestCheckPatternPortableSaysWhere(t *testing.T) {
	t.Parallel()
	err := checkPatternPortable(`^ab\sc$`)
	if err == nil || !strings.Contains(err.Error(), `"^ab\\sc$"`) || !strings.Contains(err.Error(), "(at character 4)") {
		t.Errorf("err = %v, want the pattern quoted and character 4 named", err)
	}
}
