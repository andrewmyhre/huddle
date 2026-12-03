package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Modes for what the broker creates. The process umask would otherwise
// strip the group bits the agent pods need, so they are set explicitly.
// They match the agent harness's umask 002 (IMM-2463): group-writable, so the
// owner (a member of the host's huddle-files group, gid 10001) can edit what
// either side made. A folder keeps the setgid bit, which a plain chmod to
// 0775 would clear, so new folders stay in the group on the export. (os.Root
// refuses setgid in Mkdir, so Mkdir takes DirMode.Perm() and Chmod the rest.)
const (
	DirMode  fs.FileMode = 0o775 | fs.ModeSetgid
	FileMode fs.FileMode = 0o664
)

// Temp files are created beside their target and renamed into place. The
// name is fixed in shape so debris from a crash is recognisable and the
// sweep removes nothing else.
const (
	tempPrefix = ".huddle-upload-"
	tempSuffix = ".tmp"
)

// TempMaxAge is how old (by mtime) a temp file must be before the sweep
// removes it.
const TempMaxAge = time.Hour

var tempNameRe = regexp.MustCompile(`^\.huddle-upload-[0-9a-f]{16}\.tmp$`)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidSHA256 reports whether s is a lowercase hex sha256.
func ValidSHA256(s string) bool { return sha256Re.MatchString(s) }

// WriteOpts are the knobs of an upload.
type WriteOpts struct {
	// Overwrite lets the upload replace an existing non-directory.
	Overwrite bool
	// ExpectedSHA256, when set, must equal the sha256 of the current file,
	// which then may be replaced. A missing file does not match.
	ExpectedSHA256 string
	// Parents creates missing parent directories.
	Parents bool
}

func newEntry(info fs.FileInfo, name string) *Entry {
	return &Entry{Name: name, Kind: kindOf(info.Mode()), Size: info.Size(), ModTime: info.ModTime().UTC()}
}

func conflict(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrConflict, fmt.Sprintf(format, a...))
}

// notRoot rejects the project root where an operation needs a real entry.
func notRoot(p string) error {
	if p == "." {
		return fmt.Errorf("%w: the project root is not a valid target", ErrBadPath)
	}
	return nil
}

func dirOf(p string) string {
	d := path.Dir(p)
	return d
}

// precondition decides whether a write to p may proceed. existed reports
// whether something is at p now.
func precondition(pr *os.Root, p string, o WriteOpts) (existed bool, err error) {
	fi, err := pr.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			if o.ExpectedSHA256 != "" {
				return false, conflict("expected hash given but the file does not exist")
			}
			return false, nil
		}
		return false, mapWriteErr(err)
	}
	if fi.IsDir() {
		return true, conflict("target is a directory")
	}
	if !o.Overwrite && o.ExpectedSHA256 == "" {
		return true, conflict("target exists; set overwrite=true or give expectedSha256")
	}
	if o.ExpectedSHA256 != "" {
		f, err := openNB(pr, p, false)
		if err != nil {
			return true, mapWriteErr(err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return true, err
		}
		if !st.Mode().IsRegular() {
			return true, ErrNotFile
		}
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(f, MaxFileBytes+1))
		if err != nil {
			return true, mapWriteErr(err)
		}
		if n > MaxFileBytes {
			return true, conflict("current file is larger than the %d byte cap, so it cannot be hash-checked", MaxFileBytes)
		}
		if hex.EncodeToString(h.Sum(nil)) != o.ExpectedSHA256 {
			return true, conflict("expected hash does not match the current file")
		}
	}
	return true, nil
}

// ensureDirs creates every missing directory of rel (a directory path
// relative to pr, "." for none), one component at a time so each one made
// gets DirMode regardless of umask. A component that exists as a
// non-directory is a conflict.
func ensureDirs(pr *os.Root, rel string) error {
	if rel == "." {
		return nil
	}
	segs := strings.Split(rel, "/")
	for i := range segs {
		p := strings.Join(segs[:i+1], "/")
		fi, err := pr.Stat(p)
		if err == nil {
			if !fi.IsDir() {
				return conflict("%q exists and is not a directory", p)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return mapWriteErr(err)
		}
		if err := pr.Mkdir(p, DirMode.Perm()); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue // lost a race to another creator
			}
			return mapWriteErr(err)
		}
		if err := pr.Chmod(p, DirMode); err != nil {
			return mapWriteErr(err)
		}
	}
	return nil
}

func randHex() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Write streams body to a temp file beside the target, then renames it into
// place, so a reader sees the old file or the whole new one, never part of
// it. At most MaxFileBytes are accepted. created is false when it replaced
// something.
//
// The precondition is checked before the body is consumed and again just
// before the rename. Between that check and the rename another writer can
// still slip in; rename(2) cannot refuse to replace, and a hard link would
// do it but this package never makes one. The window is microseconds and
// the loser's file is replaced whole, never torn.
func (s *Store) Write(projectID, rel string, body io.Reader, o WriteOpts) (e *Entry, created bool, err error) {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return nil, false, err
	}
	if err := notRoot(p); err != nil {
		return nil, false, err
	}
	if o.ExpectedSHA256 != "" && !ValidSHA256(o.ExpectedSHA256) {
		return nil, false, fmt.Errorf("%w: expected hash must be 64 lowercase hex digits", ErrBadPath)
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, false, err
	}
	defer pr.Close()
	if err := s.fault("write"); err != nil {
		return nil, false, mapWriteErr(err)
	}
	if _, err := precondition(pr, p, o); err != nil {
		return nil, false, err
	}
	dir := dirOf(p)
	if o.Parents {
		if err := ensureDirs(pr, dir); err != nil {
			return nil, false, err
		}
	}
	tmp := tempPrefix + randHex() + tempSuffix
	if dir != "." {
		tmp = dir + "/" + tmp
	}
	f, err := pr.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FileMode)
	if err != nil {
		return nil, false, mapWriteErr(err)
	}
	done := false
	defer func() {
		if !done {
			f.Close()
			pr.Remove(tmp)
		}
	}()
	if err := f.Chmod(FileMode); err != nil {
		return nil, false, mapWriteErr(err)
	}
	h := sha256.New()
	rr := &errReader{r: io.LimitReader(body, MaxFileBytes+1)}
	n, cerr := io.Copy(io.MultiWriter(f, h), rr)
	if rr.err != nil {
		var mbe *http.MaxBytesError
		if errors.As(rr.err, &mbe) {
			return nil, false, ErrTooLarge
		}
		if errors.Is(rr.err, ErrSlowUpload) || errors.Is(rr.err, os.ErrDeadlineExceeded) {
			return nil, false, ErrSlowUpload
		}
		return nil, false, &causeErr{ErrBadBody, ErrBadBody.Error(), rr.err}
	}
	if cerr != nil {
		return nil, false, mapWriteErr(cerr)
	}
	if n > MaxFileBytes {
		return nil, false, ErrTooLarge
	}
	if err := f.Sync(); err != nil {
		return nil, false, mapWriteErr(err)
	}
	if err := f.Close(); err != nil {
		return nil, false, mapWriteErr(err)
	}
	existed, err := precondition(pr, p, o)
	if err != nil {
		return nil, false, err
	}
	if err := pr.Rename(tmp, p); err != nil {
		return nil, false, mapWriteErr(err)
	}
	done = true
	info, err := pr.Lstat(p)
	if err != nil {
		return nil, false, mapWriteErr(err)
	}
	e = newEntry(info, path.Base(p))
	e.SHA256 = hex.EncodeToString(h.Sum(nil))
	return e, !existed, nil
}

// errReader remembers a read error so a failing body (client abort, size
// cap) is told apart from a failing write to disk.
type errReader struct {
	r   io.Reader
	err error
}

func (e *errReader) Read(b []byte) (int, error) {
	n, err := e.r.Read(b)
	if err != nil && err != io.EOF {
		e.err = err
	}
	return n, err
}

// Mkdir makes a directory. With parents it also makes the missing ancestors
// and an existing directory is success; without, the parent must exist. A
// path that exists as anything but a directory is a conflict.
func (s *Store) Mkdir(projectID, rel string, parents bool) (*Entry, error) {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return nil, err
	}
	if err := notRoot(p); err != nil {
		return nil, err
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("mkdir"); err != nil {
		return nil, mapWriteErr(err)
	}
	if fi, err := pr.Lstat(p); err == nil {
		if !fi.IsDir() {
			return nil, conflict("%q exists and is not a directory", p)
		}
	} else if parents {
		if err := ensureDirs(pr, p); err != nil {
			return nil, err
		}
	} else {
		if errors.Is(err, syscall.ENOTDIR) {
			return nil, conflict("a parent of %q is not a directory", p)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, mapWriteErr(err)
		}
		if err := pr.Mkdir(p, DirMode.Perm()); err != nil {
			return nil, mapWriteErr(err)
		}
		if err := pr.Chmod(p, DirMode); err != nil {
			return nil, mapWriteErr(err)
		}
	}
	info, err := pr.Stat(p)
	if err != nil {
		return nil, mapWriteErr(err)
	}
	return newEntry(info, path.Base(p)), nil
}

// Move renames within one project. The target must not exist unless
// overwrite is set, and then only a non-directory is replaced and only by a
// non-directory. A directory cannot move into itself.
func (s *Store) Move(projectID, from, to string, overwrite bool) (*Entry, error) {
	fp, err := ValidateRelPath(from)
	if err != nil {
		return nil, err
	}
	tp, err := ValidateRelPath(to)
	if err != nil {
		return nil, err
	}
	if err := notRoot(fp); err != nil {
		return nil, err
	}
	if err := notRoot(tp); err != nil {
		return nil, err
	}
	if fp == tp || strings.HasPrefix(tp, fp+"/") {
		return nil, fmt.Errorf("%w: cannot move a path onto or into itself", ErrBadPath)
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("move"); err != nil {
		return nil, mapWriteErr(err)
	}
	src, err := pr.Lstat(fp)
	if err != nil {
		return nil, mapWriteErr(err)
	}
	if dst, err := pr.Lstat(tp); err == nil {
		switch {
		case !overwrite:
			return nil, conflict("target exists; set overwrite=true")
		case dst.IsDir():
			return nil, conflict("target is a directory")
		case src.IsDir():
			return nil, conflict("cannot replace a non-directory with a directory")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, mapWriteErr(err)
	}
	if err := pr.Rename(fp, tp); err != nil {
		return nil, mapWriteErr(err)
	}
	info, err := pr.Lstat(tp)
	if err != nil {
		return nil, mapWriteErr(err)
	}
	return newEntry(info, path.Base(tp)), nil
}

// Delete removes a file or symlink (the link itself, never its target) or,
// with recursive, a directory tree. A directory without recursive is a
// conflict even when empty. os.Root unlinks symlinks met in the tree
// instead of following them.
func (s *Store) Delete(projectID, rel string, recursive bool) error {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return err
	}
	if err := notRoot(p); err != nil {
		return err
	}
	pr, err := s.project(projectID)
	if err != nil {
		return err
	}
	defer pr.Close()
	if err := s.fault("delete"); err != nil {
		return mapWriteErr(err)
	}
	fi, err := pr.Lstat(p)
	if err != nil {
		return mapWriteErr(err)
	}
	if fi.IsDir() {
		if !recursive {
			return conflict("target is a directory; set recursive=true")
		}
		return partialDelete(pr.RemoveAll(p))
	}
	return mapWriteErr(pr.Remove(p))
}

// EnsureProject creates the project's folder if it does not exist. It
// reports whether it did. An existing directory is success; anything else
// at that name (a file, a symlink) is a conflict.
func (s *Store) EnsureProject(projectID string) (created bool, err error) {
	if !projectIDRe.MatchString(projectID) {
		return false, ErrBadProject
	}
	if err := s.fault("ensure"); err != nil {
		return false, mapWriteErr(err)
	}
	name := ProjectFolder(projectID)
	if fi, err := s.root.Lstat(name); err == nil {
		if !fi.IsDir() {
			return false, conflict("project folder name is taken by a non-directory")
		}
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, mapWriteErr(err)
	}
	if err := s.root.Mkdir(name, DirMode.Perm()); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, mapWriteErr(err)
	}
	if err := s.root.Chmod(name, DirMode); err != nil {
		return true, mapWriteErr(err)
	}
	return true, nil
}

// DeleteProject removes exactly one project's folder and everything in it.
// A missing folder is success. A symlink at that name is refused rather
// than followed or removed.
func (s *Store) DeleteProject(projectID string) error {
	if !projectIDRe.MatchString(projectID) {
		return ErrBadProject
	}
	if err := s.fault("delete-project"); err != nil {
		return mapWriteErr(err)
	}
	name := ProjectFolder(projectID)
	fi, err := s.root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return mapWriteErr(err)
	}
	if !fi.IsDir() {
		return conflict("project folder name is held by a non-directory")
	}
	return partialDelete(s.root.RemoveAll(name))
}

// partialDelete maps the error of a RemoveAll. RemoveAll deletes what it
// can and stops at the first failure, so any error may mean the tree is
// partly gone; a permission error says so, because an agent can chmod a
// directory it owns to 0555.
func partialDelete(err error) error {
	if err == nil {
		return nil
	}
	m := mapWriteErr(err)
	if errors.Is(m, ErrForbidden) {
		return &causeErr{ErrForbidden, "permission denied: the directory may be partly deleted", err}
	}
	return m
}

// mapWriteErr is mapErr for operations that change things. A permission
// failure there is a fact the caller needs (the entry exists and cannot be
// changed), so it is 403 and not the "not found" that reads use to avoid
// leaking existence.
func mapWriteErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		return &causeErr{ErrForbidden, ErrForbidden.Error(), err}
	}
	return mapErr(err)
}

const maxSweepDepth = 64

// Sweep limits. A project folder can hold an agent's node_modules or .git,
// so a run is bounded in time and in entries read per directory, and those
// two trees are not entered.
const (
	DefaultSweepBudget     = 5 * time.Minute
	DefaultSweepMaxEntries = 20000
)

// ErrSweepBudget is returned by SweepTemp when it ran out of time; what it
// had removed by then stays removed and the next run continues.
var ErrSweepBudget = errors.New("temp sweep stopped at its time budget")

func skipSweepDir(name string) bool { return name == "node_modules" || name == ".git" }

// SweepTemp removes upload temp files older than maxAge from every project
// folder. It deletes ANY regular file whose name matches the temp pattern
// and whose mtime is older than maxAge, whoever made it. It never follows
// a symlink, never descends into one, and does not enter node_modules or
// .git. It stops at SweepBudget and reads at most SweepMaxEntries entries
// per directory (the rest wait for a later run). It returns how many it
// removed.
func (s *Store) SweepTemp(ctx context.Context, maxAge time.Duration) (int, error) {
	budget := s.SweepBudget
	if budget <= 0 {
		budget = DefaultSweepBudget
	}
	maxEntries := s.SweepMaxEntries
	if maxEntries <= 0 {
		maxEntries = DefaultSweepMaxEntries
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	parent := ctx
	rootDir, err := openNB(s.root, ".", true)
	if err != nil {
		return 0, err
	}
	entries, err := readEntries(rootDir, 1<<20)
	rootDir.Close()
	if err != nil {
		return 0, err
	}
	removed := 0
	cutoff := time.Now().Add(-maxAge)
	for _, de := range entries {
		name := de.Name()
		if !de.IsDir() || !strings.HasPrefix(name, "project-") || !strings.HasSuffix(name, "-files") {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, "project-"), "-files")
		if !projectIDRe.MatchString(id) {
			continue
		}
		pr, err := s.project(id)
		if err != nil {
			continue
		}
		removed += sweepDir(parent, pr, ".", cutoff, 0, maxEntries)
		pr.Close()
	}
	if err := parent.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return removed, ErrSweepBudget
		}
		return removed, err
	}
	return removed, nil
}

func sweepDir(ctx context.Context, pr *os.Root, rel string, cutoff time.Time, depth, maxEntries int) int {
	if depth > maxSweepDepth || ctx.Err() != nil {
		return 0
	}
	f, err := openNB(pr, rel, true)
	if err != nil {
		return 0
	}
	des, err := readEntries(f, maxEntries)
	f.Close()
	if err != nil {
		return 0
	}
	removed := 0
	for _, de := range des {
		child := de.Name()
		if rel != "." {
			child = rel + "/" + de.Name()
		}
		switch {
		case de.IsDir():
			if !skipSweepDir(de.Name()) {
				removed += sweepDir(ctx, pr, child, cutoff, depth+1, maxEntries)
			}
		case de.Type().IsRegular() && tempNameRe.MatchString(de.Name()):
			info, err := de.Info()
			if err != nil || info.ModTime().After(cutoff) {
				continue
			}
			if pr.Remove(child) == nil {
				removed++
			}
		}
	}
	return removed
}
