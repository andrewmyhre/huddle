package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type giRule struct {
	re      *regexp.Regexp
	neg     bool
	dirOnly bool
	text    string
}

// parseGitignore reads .gitignore lines. Supported: comments, blank lines,
// "!" negation, a trailing "/" (directories only), a leading or inner "/"
// (anchored to the file's directory), "*", "?", "[...]" and "**". Backslash
// escapes other than a leading "\#" or "\!" are not supported.
func parseGitignore(data string) []giRule {
	var out []giRule
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimRight(line, "\r ")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := giRule{text: line}
		if strings.HasPrefix(line, "!") {
			r.neg, line = true, line[1:]
		}
		line = strings.TrimPrefix(line, `\`)
		if strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimRight(line, "/")
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		var b strings.Builder
		b.WriteString("^")
		if !anchored {
			b.WriteString("(?:.*/)?")
		}
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case c == '*' && strings.HasPrefix(line[i:], "**/"):
				b.WriteString("(?:.*/)?")
				i += 2
			case c == '*' && strings.HasPrefix(line[i:], "**"):
				b.WriteString(".*")
				i++
			case c == '*':
				b.WriteString("[^/]*")
			case c == '?':
				b.WriteString("[^/]")
			case c == '[':
				if j := strings.IndexByte(line[i:], ']'); j > 1 {
					b.WriteString(strings.Replace(line[i:i+j+1], "[!", "[^", 1))
					i += j
				} else {
					b.WriteString(`\[`)
				}
			default:
				b.WriteString(regexp.QuoteMeta(string(c)))
			}
		}
		b.WriteString("$")
		re, err := regexp.Compile(b.String())
		if err != nil {
			continue
		}
		r.re = re
		out = append(out, r)
	}
	return out
}

// gitignores finds the rules that apply to a path: the .gitignore of the root
// folder and of every directory above the path, innermost last.
type gitignores struct {
	root  string
	cache map[string][]giRule
}

func newGitignores(root string) *gitignores {
	return &gitignores{root: root, cache: map[string][]giRule{}}
}

func (g *gitignores) rules(dir string) []giRule {
	if r, ok := g.cache[dir]; ok {
		return r
	}
	var r []giRule
	p := filepath.Join(g.root, filepath.FromSlash(dir), ".gitignore")
	if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() < 1<<20 {
		if b, err := os.ReadFile(p); err == nil {
			r = parseGitignore(string(b))
		}
	}
	g.cache[dir] = r
	return r
}

// Reason is why git would ignore rel (slash-separated from the root), or "".
// The last matching rule wins, deeper files after shallower ones.
func (g *gitignores) Reason(rel string, isDir bool) string {
	segs := strings.Split(rel, "/")
	reason := ""
	dir := ""
	for i := 0; i < len(segs); i++ {
		sub := strings.Join(segs[i:], "/")
		for _, r := range g.rules(dir) {
			if r.dirOnly && !isDir {
				continue
			}
			if r.re.MatchString(sub) {
				if r.neg {
					reason = ""
				} else {
					where := ".gitignore"
					if dir != "" {
						where = dir + "/.gitignore"
					}
					reason = "gitignore " + where + ": " + r.text
				}
			}
		}
		if i < len(segs)-1 {
			if dir == "" {
				dir = segs[i]
			} else {
				dir += "/" + segs[i]
			}
		}
	}
	return reason
}
