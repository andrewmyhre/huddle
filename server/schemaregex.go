package server

// Portable regular expressions in an output_schema (IMM-2195). JSON Schema
// means a pattern as ECMA-262 (JavaScript, with the u flag) means it. The
// harness checks a reply's strings against the patterns with RE2 after the
// reply (harnesses/claude/src/patterns.ts), because JavaScript's
// backtracking engine can take minutes on one string. RE2's syntax is Go's,
// so this file refuses, at submit, every pattern whose meaning RE2 and
// ECMA-262 would not agree on: what passes means the same to both.
//
// It is a whitelist of the syntax the two share, not a list of known
// differences. Two differences in meaning are refused by name, because the
// syntax is valid in both: \s and \S (ECMA-262's \s also matches \v, U+00A0,
// U+FEFF and the Unicode spaces; RE2's matches [\t\n\f\r ] only) and . (it
// excludes \r, U+2028 and U+2029 in ECMA-262, only \n in RE2). The rest of
// the whitelist keeps out syntax only one side accepts, or that each reads
// differently: Go's (?i) and other flags, (?P<name>), \A, \z, \Q...\E,
// octal and \a escapes, [[:alpha:]], \pL without braces, x{,3}, a literal
// ] { or } (ECMA-262 with u refuses them, Go takes them as literals), [] and
// [^] (an empty class in ECMA-262; Go reads []a] as a class holding ]), an
// escaped character that is not syntax (\- outside a class, \@), \b inside
// a class (a backspace in ECMA-262), and a quantifier on an assertion.
//
// Unicode property classes (\p{Lu}) are allowed for the general categories
// both name the same way. The Unicode version behind them can differ
// between Go, the harness's RE2 and a client's JavaScript; that is not
// checked.

import (
	"fmt"
	"strings"
)

// Why a pattern is refused, beyond "not in the shared syntax".
const (
	whySpace  = `\s and \S do not mean the same: ECMA-262's \s also matches \v, U+00A0, U+FEFF and the Unicode spaces, RE2's only [\t\n\f\r ]; list the characters instead, for example [ \t\n\r]`
	whyDot    = `. does not mean the same: ECMA-262's excludes \r, U+2028 and U+2029 as well as \n, RE2's only \n; use a class instead, for example [^\n\r] (with U+2028 and U+2029 added if they matter)`
	whySyntax = "this is not in the syntax ECMA-262 (with the u flag) and RE2 share"
)

// unicodeCategories are the \p{...} names ECMA-262 and RE2 both accept for
// the same set: the Unicode general categories, by their short names.
var unicodeCategories = map[string]bool{}

func init() {
	for _, c := range strings.Fields("L Lu Ll Lt Lm Lo M Mn Mc Me N Nd Nl No P Pc Pd Ps Pe Pi Pf Po S Sm Sc Sk So Z Zs Zl Zp C Cc Cf Co Cs") {
		unicodeCategories[c] = true
	}
}

// isSyntaxChar reports a character ECMA-262 (u flag) lets a backslash
// escape outside a class: its syntax characters and /.
func isSyntaxChar(r rune) bool { return strings.ContainsRune(`^$\.*+?()[]{}|/`, r) }

func isHex(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// checkPatternPortable reports an error unless p is in the regular
// expression syntax ECMA-262 (with the u flag) and RE2 share, with the
// same meaning in both. Whether p compiles is Go's to say afterwards: this
// checks the form of each token, not that groups balance.
func checkPatternPortable(p string) error {
	rs := []rune(p)
	bad := func(at int, why string) error {
		return fmt.Errorf("output_schema has a regular expression, %q, that RE2 and ECMA-262 would not read the same way (at character %d): %s", p, at+1, why)
	}
	// atom: the token just read can take a quantifier.
	atom := false
	names := map[string]bool{}
	for i := 0; i < len(rs); {
		switch c := rs[i]; c {
		case '^', '$', '|':
			atom = false
			i++
		case '.':
			return bad(i, whyDot)
		case '(':
			atom = false
			if i+1 < len(rs) && rs[i+1] == '?' {
				j, ok := groupPrefix(rs, i+2)
				if !ok {
					return bad(i, "only (...), (?:...) and (?<name>...) groups mean the same in both; flags such as (?i), (?P<name>...) and lookaround do not")
				}
				if rs[i+2] == '<' {
					// ECMA-262 refuses a name used twice; Go accepts it.
					name := string(rs[i+3 : j-1])
					if names[name] {
						return bad(i, fmt.Sprintf("the group name %q is used twice, which ECMA-262 refuses", name))
					}
					names[name] = true
				}
				i = j
				continue
			}
			i++
		case ')':
			atom = true
			i++
		case '*', '+', '?':
			if !atom {
				return bad(i, "a quantifier must follow a character, a class or a group")
			}
			i++
			if i < len(rs) && rs[i] == '?' {
				i++ // lazy
			}
			atom = false
		case '{':
			j, ok := braceQuantifier(rs, i)
			if !ok {
				return bad(i, "a literal { must be escaped as \\{, and a quantifier is {n}, {n,} or {n,m}")
			}
			if !atom {
				return bad(i, "a quantifier must follow a character, a class or a group")
			}
			i = j
			if i < len(rs) && rs[i] == '?' {
				i++
			}
			atom = false
		case '}', ']':
			return bad(i, fmt.Sprintf("a literal %c must be escaped as \\%c", c, c))
		case '[':
			j, err := classEnd(rs, i)
			if err != nil {
				return bad(err.at, err.why)
			}
			i, atom = j, true
		case '\\':
			if i+1 >= len(rs) {
				return bad(i, "a trailing backslash")
			}
			e := rs[i+1]
			switch {
			case e == 's' || e == 'S':
				return bad(i, whySpace)
			case e == 'b' || e == 'B':
				i, atom = i+2, false
			case strings.ContainsRune("dDwWtnrfv", e) || isSyntaxChar(e):
				i, atom = i+2, true
			case e == 'x' || e == 'p' || e == 'P':
				j, ok := longEscape(rs, i)
				if !ok {
					return bad(i, `\x takes exactly two hex digits (\x41), and \p{...} a Unicode general category (\p{Lu})`)
				}
				i, atom = j, true
			default:
				return bad(i, fmt.Sprintf("\\%c: %s", e, whySyntax))
			}
		default:
			i, atom = i+1, true
		}
	}
	return nil
}

// groupPrefix is the index after a group's "(?" prefix that starts at
// rs[i] (just past the "?"): ":" or "<name>", a name of ASCII letters,
// digits and _ not starting with a digit.
func groupPrefix(rs []rune, i int) (int, bool) {
	if i < len(rs) && rs[i] == ':' {
		return i + 1, true
	}
	if i >= len(rs) || rs[i] != '<' {
		return 0, false
	}
	j := i + 1
	for j < len(rs) && (rs[j] == '_' || rs[j] >= 'a' && rs[j] <= 'z' || rs[j] >= 'A' && rs[j] <= 'Z' || j > i+1 && isDigit(rs[j])) {
		j++
	}
	if j == i+1 || j >= len(rs) || rs[j] != '>' {
		return 0, false
	}
	return j + 1, true
}

// braceQuantifier is the index after {n}, {n,} or {n,m} at rs[i].
func braceQuantifier(rs []rune, i int) (int, bool) {
	j := i + 1
	digits := func() int {
		n := 0
		for j < len(rs) && isDigit(rs[j]) {
			j, n = j+1, n+1
		}
		return n
	}
	if digits() == 0 {
		return 0, false
	}
	if j < len(rs) && rs[j] == ',' {
		j++
		digits()
	}
	if j >= len(rs) || rs[j] != '}' {
		return 0, false
	}
	return j + 1, true
}

// longEscape is the index after \xHH or \p{Cat} / \P{Cat} at rs[i].
func longEscape(rs []rune, i int) (int, bool) {
	if rs[i+1] == 'x' {
		if i+3 < len(rs) && isHex(rs[i+2]) && isHex(rs[i+3]) {
			return i + 4, true
		}
		return 0, false
	}
	if i+2 >= len(rs) || rs[i+2] != '{' {
		return 0, false
	}
	end := i + 3
	for end < len(rs) && rs[end] != '}' {
		end++
	}
	if end >= len(rs) || !unicodeCategories[string(rs[i+3:end])] {
		return 0, false
	}
	return end + 1, true
}

type patternErr struct {
	at  int
	why string
}

// classEnd is the index after the class that starts at rs[i] ("["), or
// where and why it is not portable.
func classEnd(rs []rune, i int) (int, *patternErr) {
	j := i + 1
	if j < len(rs) && rs[j] == '^' {
		j++
	}
	if j < len(rs) && rs[j] == ']' {
		return 0, &patternErr{j, "[] and [^] are empty classes in ECMA-262, while RE2 reads []...] as a class holding ]; escape a literal ] as \\]"}
	}
	first := true
	for {
		if j >= len(rs) {
			return 0, &patternErr{i, "the class is not closed"}
		}
		if rs[j] == ']' {
			return j + 1, nil
		}
		if rs[j] == '-' {
			if first || j+1 < len(rs) && rs[j+1] == ']' {
				j, first = j+1, false
				continue
			}
			return 0, &patternErr{j, "a - inside a class must be first, last, or between the two characters of a range; escape it as \\- elsewhere"}
		}
		next, char, err := classAtom(rs, j)
		if err != nil {
			return 0, err
		}
		first = false
		if next+1 < len(rs) && rs[next] == '-' && rs[next+1] != ']' {
			hiNext, hiChar, err := classAtom(rs, next+1)
			if err != nil {
				return 0, err
			}
			if !char || !hiChar {
				return 0, &patternErr{j, "a range's ends must be single characters, not a class such as \\d"}
			}
			next = hiNext
		}
		j = next
	}
}

// classAtom reads one class member at rs[j]: the index after it, and
// whether it is a single character (a range may end at it) rather than a
// class escape such as \d.
func classAtom(rs []rune, j int) (int, bool, *patternErr) {
	switch rs[j] {
	case '[':
		return 0, false, &patternErr{j, "a [ inside a class must be escaped as \\[ (RE2 reads [: as a POSIX class)"}
	case '\\':
		if j+1 >= len(rs) {
			return 0, false, &patternErr{j, "a trailing backslash"}
		}
		e := rs[j+1]
		switch {
		case e == 's' || e == 'S':
			return 0, false, &patternErr{j, whySpace}
		case strings.ContainsRune("dDwW", e):
			return j + 2, false, nil
		case strings.ContainsRune("tnrfv-", e) || isSyntaxChar(e):
			return j + 2, true, nil
		case e == 'x':
			k, ok := longEscape(rs, j)
			if !ok {
				return 0, false, &patternErr{j, `\x takes exactly two hex digits (\x41)`}
			}
			return k, true, nil
		case e == 'p' || e == 'P':
			k, ok := longEscape(rs, j)
			if !ok {
				return 0, false, &patternErr{j, `\p{...} takes a Unicode general category (\p{Lu})`}
			}
			return k, false, nil
		default:
			return 0, false, &patternErr{j, fmt.Sprintf("\\%c inside a class: %s", e, whySyntax)}
		}
	}
	return j + 1, true, nil
}
