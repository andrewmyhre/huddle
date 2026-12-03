// Package skills validates and stores skill bundles (IMM-2876, epic IMM-2875).
//
// A skill is the agentskills.io format: a folder with a SKILL.md and its
// files. It is uploaded as a zip archive. Parse checks the archive and
// SKILL.md's frontmatter and returns a Bundle holding a normalised,
// deterministic zip (the wrapping folder stripped, entries sorted, no
// timestamps), which is what the store keeps. There is no versioning: a
// re-upload replaces the bundle.
package skills

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// The caps. The CHECK constraints of migration 000063 repeat the numbers that
// reach the database (name, description, file count, size); change both
// together, in a new migration.
const (
	// MaxUploadBytes bounds the uploaded archive, and so what the API reads.
	MaxUploadBytes = 8 << 20
	// MaxBundleBytes bounds the files' total uncompressed size. It equals
	// MaxUploadBytes so the stored zip (never larger than the sum of its
	// stored entries plus headers) stays inside the column's check; Parse
	// also checks the repacked size.
	MaxBundleBytes = 8 << 20
	// MaxFileBytes bounds one file.
	MaxFileBytes = 2 << 20
	// MaxSkillMDBytes bounds SKILL.md, which is read whole into a prompt.
	MaxSkillMDBytes = 256 << 10
	// MaxFiles bounds the number of files (directories are not counted).
	MaxFiles = 200
	// MaxPathBytes bounds one path inside the bundle.
	MaxPathBytes = 255
	// MaxNameLen and MaxDescriptionLen are the agentskills.io limits.
	MaxNameLen        = 64
	MaxDescriptionLen = 1024
)

// SkillFile is the entry every bundle must hold at its root.
const SkillFile = "SKILL.md"

// ErrInvalid is wrapped by every error that says the upload is wrong, so a
// route can answer 400 with the message and treat anything else as a 500.
var ErrInvalid = errors.New("invalid skill bundle")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

var nameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidateName checks the agentskills.io name rule: 1 to 64 characters,
// lowercase letters, digits and single hyphens, none at either end.
func ValidateName(name string) error {
	if name == "" || len(name) > MaxNameLen {
		return invalid("name must be 1 to %d characters", MaxNameLen)
	}
	if !nameRE.MatchString(name) {
		return invalid("name %q must be lowercase letters, digits and single hyphens, not starting or ending with one", name)
	}
	return nil
}

// ValidateDescription checks that the description is present and bounded.
func ValidateDescription(d string) error {
	if strings.TrimSpace(d) == "" {
		return invalid("description is required")
	}
	if utf8.RuneCountInString(d) > MaxDescriptionLen {
		return invalid("description must be at most %d characters", MaxDescriptionLen)
	}
	return nil
}

// Bundle is a validated skill.
type Bundle struct {
	Name        string
	Description string
	// FileCount and Size count the files (not the zip): Size is their total
	// uncompressed bytes.
	FileCount int
	Size      int64
	// Zip is the normalised archive to store. SHA256 is the digest of the
	// canonical content (see contentHash), not of the zip, so it does not
	// depend on the zip writer or its compression.
	Zip    []byte
	SHA256 [32]byte
}

// Parse validates an uploaded zip and returns the Bundle to store. Every
// complaint about the upload wraps ErrInvalid.
func Parse(upload []byte) (*Bundle, error) {
	if len(upload) == 0 {
		return nil, invalid("the upload is empty")
	}
	if len(upload) > MaxUploadBytes {
		return nil, invalid("the upload is larger than %d bytes", MaxUploadBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(upload), int64(len(upload)))
	if err != nil {
		return nil, invalid("not a zip archive: %v", err)
	}

	type entry struct {
		name string
		f    *zip.File
	}
	var entries []entry
	for _, f := range zr.File {
		name := f.Name
		if strings.HasSuffix(name, "/") {
			// A directory entry says nothing the file paths do not.
			if err := checkPath(strings.TrimSuffix(name, "/")); err != nil {
				return nil, err
			}
			continue
		}
		if err := checkPath(name); err != nil {
			return nil, err
		}
		if !f.Mode().IsRegular() {
			return nil, invalid("%q is not a regular file (links and devices are refused)", name)
		}
		if isJunk(name) {
			continue
		}
		entries = append(entries, entry{name, f})
	}

	// A zip of a folder usually wraps everything in that folder; accept it.
	prefix := ""
	hasRoot := false
	for _, e := range entries {
		if e.name == SkillFile {
			hasRoot = true
		}
	}
	if !hasRoot && len(entries) > 0 {
		top, _, _ := strings.Cut(entries[0].name, "/")
		same := true
		for _, e := range entries {
			if t, rest, ok := strings.Cut(e.name, "/"); !ok || t != top || rest == "" {
				same = false
				break
			}
		}
		if same {
			prefix = top + "/"
		}
	}

	files := map[string][]byte{}
	var total int64
	for _, e := range entries {
		name := strings.TrimPrefix(e.name, prefix)
		if len(name) > MaxPathBytes {
			return nil, invalid("path %q is longer than %d bytes", name, MaxPathBytes)
		}
		if _, dup := files[name]; dup {
			return nil, invalid("%q appears twice", name)
		}
		if len(files) >= MaxFiles {
			return nil, invalid("more than %d files", MaxFiles)
		}
		limit := int64(MaxFileBytes)
		if name == SkillFile {
			limit = MaxSkillMDBytes
		}
		if e.f.UncompressedSize64 > uint64(limit) {
			return nil, invalid("%q is larger than %d bytes", name, limit)
		}
		rc, err := e.f.Open()
		if err != nil {
			return nil, invalid("cannot read %q: %v", name, err)
		}
		// The declared size is already known to be within the cap. A stream
		// that inflates past it is refused by archive/zip itself (it errors
		// the read), which is what bounds this ReadAll;
		// TestParseCapsWhatIsReadNotWhatIsDeclared pins that, so a library
		// change that stopped doing it turns the test red.
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, invalid("cannot read %q: %v", name, err)
		}
		total += int64(len(data))
		if total > MaxBundleBytes {
			return nil, invalid("the files total more than %d bytes", MaxBundleBytes)
		}
		files[name] = data
	}

	if err := checkConflicts(files); err != nil {
		return nil, err
	}

	md, ok := files[SkillFile]
	if !ok {
		return nil, invalid("%s is missing at the root of the bundle", SkillFile)
	}
	name, desc, err := ParseFrontmatter(md)
	if err != nil {
		return nil, err
	}

	zipped, err := pack(files)
	if err != nil {
		return nil, err
	}
	if len(zipped) > MaxBundleBytes {
		return nil, invalid("the packed bundle is larger than %d bytes", MaxBundleBytes)
	}
	return &Bundle{Name: name, Description: desc, FileCount: len(files), Size: total, Zip: zipped, SHA256: contentHash(files)}, nil
}

// checkConflicts refuses two paths a filesystem would merge or cannot hold
// together: one that is a directory prefix of another ("a" and "a/b"), and
// two that differ only in case ("A.txt" and "a.txt").
func checkConflicts(files map[string][]byte) error {
	folded := map[string]string{}
	for name := range files {
		k := strings.ToLower(name)
		if other, dup := folded[k]; dup {
			a, b := name, other
			if a > b {
				a, b = b, a
			}
			return invalid("%q and %q differ only in case", a, b)
		}
		folded[k] = name
	}
	for name := range files {
		for i := 0; i < len(name); i++ {
			if name[i] == '/' {
				if _, isFile := files[name[:i]]; isFile {
					return invalid("%q is both a file and a directory (of %q)", name[:i], name)
				}
			}
		}
	}
	return nil
}

// contentHash is the sha256 of the files in canonical form: paths sorted,
// and for each the path length, the path, the content length and the content,
// lengths as 8-byte big-endian so no two file sets share an encoding.
func contentHash(files map[string][]byte) [32]byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	var n [8]byte
	for _, name := range names {
		binary.BigEndian.PutUint64(n[:], uint64(len(name)))
		h.Write(n[:])
		h.Write([]byte(name))
		binary.BigEndian.PutUint64(n[:], uint64(len(files[name])))
		h.Write(n[:])
		h.Write(files[name])
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// checkPath refuses a path that could leave the bundle's folder or that no
// filesystem takes the same way twice.
func checkPath(name string) error {
	switch {
	case name == "":
		return invalid("an entry has an empty name")
	case strings.ContainsAny(name, "\\\x00"):
		return invalid("%q has a backslash or NUL in its path", name)
	case strings.HasPrefix(name, "/"):
		return invalid("%q is an absolute path", name)
	case !utf8.ValidString(name):
		return invalid("a path is not valid UTF-8")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return invalid("%q has an empty, . or .. segment", name)
		}
	}
	if path.Clean(name) != name {
		return invalid("%q is not a clean path", name)
	}
	return nil
}

// isJunk is what a Mac's archive tool adds that is not part of the skill.
func isJunk(name string) bool {
	return name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store"
}

// ParseFrontmatter reads the YAML block SKILL.md opens with, and returns the
// validated name and description. Other keys (license, compatibility,
// metadata, allowed-tools) are allowed and not checked.
func ParseFrontmatter(md []byte) (name, description string, err error) {
	if !utf8.Valid(md) {
		return "", "", invalid("%s is not valid UTF-8", SkillFile)
	}
	s := strings.TrimPrefix(string(md), "\xef\xbb\xbf")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return "", "", invalid("%s must start with a --- frontmatter block", SkillFile)
	}
	lines := strings.Split(rest, "\n")
	end := -1
	for i, l := range lines {
		if strings.TrimRight(l, " \t") == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return "", "", invalid("%s frontmatter has no closing ---", SkillFile)
	}
	block := strings.Join(lines[:end], "\n")
	var m map[string]any
	if err := yaml.Unmarshal([]byte(block), &m); err != nil {
		return "", "", invalid("%s frontmatter is not valid YAML: %v", SkillFile, err)
	}
	name, ok = m["name"].(string)
	if !ok {
		return "", "", invalid("frontmatter needs a name (a string)")
	}
	description, ok = m["description"].(string)
	if !ok {
		return "", "", invalid("frontmatter needs a description (a string)")
	}
	description = strings.TrimSpace(description)
	if err := ValidateName(name); err != nil {
		return "", "", err
	}
	if err := ValidateDescription(description); err != nil {
		return "", "", err
	}
	return name, description, nil
}

// pack writes files as a deterministic zip: sorted, no timestamps, one mode.
func pack(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range names {
		h := &zip.FileHeader{Name: n, Method: zip.Deflate}
		h.SetMode(0o644)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
