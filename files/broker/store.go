package broker

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// ProjectFolder is the directory under the export root that holds one
// project's files. It is the csi-driver-nfs layout for the PVC
// project-<id>-files (volumes.FilesClaim). This is the only place the
// name is built.
func ProjectFolder(projectID string) string { return "project-" + projectID + "-files" }

// projectIDRe is a lowercase UUID, the shape of the API's project ids (and
// of the id inside volumes.FilesClaim).
var projectIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Errors the HTTP layer maps to statuses.
var (
	ErrBadProject = errors.New("invalid project id")
	ErrBadPath    = errors.New("invalid path")
	ErrNotFound   = errors.New("not found")
	ErrNotDir     = errors.New("not a directory")
	ErrNotFile    = errors.New("not a regular file")
	ErrConflict   = errors.New("conflict")
	ErrTooLarge   = errors.New("file too large")
	ErrForbidden  = errors.New("permission denied")
	ErrSlowUpload = errors.New("upload too slow")
	ErrBadBody    = errors.New("request body could not be read")
)

// ValidateRelPath checks a client-supplied relative path and returns it in
// the form os.Root takes ("." for the project root, which is the empty path). It is the first line
// of defence; os.Root is the second and is what holds against symlinks.
func ValidateRelPath(p string) (string, error) {
	if len(p) > MaxPathBytes {
		return "", fmt.Errorf("%w: too long", ErrBadPath)
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: NUL", ErrBadPath)
	}
	if strings.ContainsRune(p, '\\') {
		return "", fmt.Errorf("%w: backslash", ErrBadPath)
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: absolute", ErrBadPath)
	}
	if p == "" {
		return ".", nil
	}
	// No trailing slash and no "." segment: the empty path is the root and
	// every other path is spelled one way.
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "..":
			return "", fmt.Errorf("%w: parent segment", ErrBadPath)
		case "":
			return "", fmt.Errorf("%w: empty segment or trailing slash", ErrBadPath)
		case ".":
			return "", fmt.Errorf("%w: dot segment", ErrBadPath)
		}
	}
	return p, nil
}

// Store reads project folders under one export root.
type Store struct {
	root *os.Root
	// MaxEntries caps one list response.
	MaxEntries int
	// MaxZipBytes and MaxZipEntries are the caps of one zip (see
	// DefaultMaxZipBytes); zero takes the default.
	MaxZipBytes, MaxZipEntries int64
	// SweepBudget is the most time one SweepTemp run may take.
	SweepBudget time.Duration
	// SweepMaxEntries is how many entries the sweep reads from one directory.
	SweepMaxEntries int
	// Fault is a test hook: when set, it is called with the operation
	// ("project", "list", "readdir", "stat", "open") and a non-nil result is treated as
	// the filesystem's error. Production leaves it nil.
	Fault func(op string) error
	// Identity is a test hook for FolderAccess: the uid, gid and groups to
	// compare a folder with instead of the process's own. Production leaves
	// it nil.
	Identity func() (uid, gid uint32, groups []uint32)
}

func (s *Store) fault(op string) error {
	if s.Fault == nil {
		return nil
	}
	return s.Fault(op)
}

// OpenStore opens the export root. It fails if the directory is missing.
func OpenStore(dir string) (*Store, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Store{root: r, MaxEntries: DefaultMaxEntries, SweepBudget: DefaultSweepBudget, SweepMaxEntries: DefaultSweepMaxEntries}, nil
}

// Close releases the root.
func (s *Store) Close() error { return s.root.Close() }

// escapeText is os.Root's message when a path (or a symlink in it) leaves
// the root. Go exports no typed error for it; TestEscapeTextPinned checks
// this string against a real escape so a Go upgrade that rewords it fails
// loudly instead of turning escapes into 500s.
const escapeText = "path escapes from parent"

// causeErr is a client-class error that remembers the errno behind it, so
// the HTTP layer can answer with the sentinel and log the cause at debug.
type causeErr struct {
	kind  error
	msg   string
	cause error
}

func (e *causeErr) Error() string   { return e.msg }
func (e *causeErr) Unwrap() []error { return []error{e.kind, e.cause} }

// Cause returns the underlying filesystem error of a client-class error,
// or nil.
func Cause(err error) error {
	var c *causeErr
	if errors.As(err, &c) {
		return c.cause
	}
	return nil
}

// mapErr classifies a filesystem error. Anything an agent can provoke by
// what it leaves in its own folder is a client-class answer, not a fault:
//
//	404  missing, a file where a directory was needed, a symlink loop, an
//	     escaping symlink, and EACCES/EPERM (a mode-000 or root-squashed
//	     file is indistinguishable from an absent one; one answer for all
//	     so existence is not leaked)
//	409  ENOTEMPTY, EEXIST, EISDIR: a write met something already there
//	422  ENXIO: a socket or device with no open (not a regular file)
//	400  ENAMETOOLONG, EINVAL
//
// Everything else (EIO, ESTALE, EMFILE, ENFILE and the unexpected) is
// returned unchanged for the HTTP layer to log at ERROR and answer 500.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP),
		errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM), strings.Contains(err.Error(), escapeText):
		return &causeErr{ErrNotFound, ErrNotFound.Error(), err}
	case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, syscall.EEXIST), errors.Is(err, syscall.EISDIR):
		return &causeErr{ErrConflict, ErrConflict.Error(), err}
	case errors.Is(err, syscall.ENXIO):
		return &causeErr{ErrNotFile, ErrNotFile.Error(), err}
	case errors.Is(err, syscall.ENAMETOOLONG), errors.Is(err, syscall.EINVAL):
		return &causeErr{ErrBadPath, ErrBadPath.Error() + ": name rejected by the filesystem", err}
	}
	return err
}

// openNB is the ONLY way this package opens a file below a project. It is
// always non-blocking, so a FIFO (or a symlink to one) planted by an agent
// returns at once instead of pinning a goroutine, an fd and a thread; dir
// adds O_DIRECTORY so a non-directory fails at open time.
func openNB(r *os.Root, p string, dir bool) (*os.File, error) {
	flags := os.O_RDONLY | syscall.O_NONBLOCK
	if dir {
		flags |= syscall.O_DIRECTORY
	}
	return r.OpenFile(p, flags, 0)
}

// project opens the project's folder, confined to the export root. It never
// creates the folder.
func (s *Store) project(id string) (*os.Root, error) {
	if !projectIDRe.MatchString(id) {
		return nil, ErrBadProject
	}
	if err := s.fault("project"); err != nil {
		return nil, mapErr(err)
	}
	r, err := s.root.OpenRoot(ProjectFolder(id))
	if err != nil {
		return nil, mapErr(err)
	}
	return r, nil
}

func kindOf(m fs.FileMode) Kind {
	switch {
	case m&fs.ModeSymlink != 0:
		return KindSymlink
	case m.IsDir():
		return KindDir
	case m.IsRegular():
		return KindFile
	}
	return KindOther
}

const listBatch = 256

// List returns a directory's entries, capped at MaxEntries. It reads at
// most MaxEntries+1 entries (in batches) so a huge directory costs bounded
// memory. The returned entries are sorted by name, but when Truncated is
// true they are the first MaxEntries of what the filesystem returned, not
// the first MaxEntries by name: a truncated listing is not a prefix of the
// full sorted listing.
func (s *Store) List(projectID, rel string) (*ListResponse, error) {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return nil, err
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("list"); err != nil {
		return nil, mapErr(err)
	}
	f, err := openNB(pr, p, true)
	if err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			// A non-directory (file, FIFO, symlink to one), or a path that
			// runs through a file. Only the former exists.
			if _, serr := pr.Stat(p); serr == nil {
				return nil, ErrNotDir
			}
		}
		return nil, mapErr(err)
	}
	defer f.Close()
	des, err := readEntries(f, s.MaxEntries+1)
	if err == nil {
		err = s.fault("readdir")
	}
	if err != nil {
		return nil, mapErr(err)
	}
	resp := &ListResponse{Path: p, Entries: []Entry{}}
	if len(des) > s.MaxEntries {
		des = des[:s.MaxEntries]
		resp.Truncated = true
	}
	sort.Slice(des, func(i, j int) bool { return des[i].Name() < des[j].Name() })
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue // vanished between ReadDir and Info
		}
		resp.Entries = append(resp.Entries, Entry{
			Name: de.Name(), Kind: kindOf(info.Mode()), Size: info.Size(), ModTime: info.ModTime().UTC(),
		})
	}
	return resp, nil
}

// dirReader is the part of *os.File that readEntries needs.
type dirReader interface {
	ReadDir(n int) ([]fs.DirEntry, error)
}

// readEntries reads at most limit entries, in batches, asking the directory
// for no more than it still needs, so memory and CPU are bounded by limit
// and not by the directory's size.
func readEntries(d dirReader, limit int) ([]fs.DirEntry, error) {
	var des []fs.DirEntry
	for len(des) < limit {
		batch, err := d.ReadDir(min(listBatch, limit-len(des)))
		des = append(des, batch...)
		if err == io.EOF || (err == nil && len(batch) == 0) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return des, nil
}

// Stat describes one path, following symlinks that stay inside the project.
func (s *Store) Stat(projectID, rel string) (*Entry, error) {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return nil, err
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("stat"); err != nil {
		return nil, mapErr(err)
	}
	info, err := pr.Stat(p)
	if err != nil {
		return nil, mapErr(err)
	}
	e := &Entry{Name: info.Name(), Kind: kindOf(info.Mode()), Size: info.Size(), ModTime: info.ModTime().UTC()}
	if p == "." {
		e.Name = "."
	}
	if e.Kind == KindFile {
		// Re-open non-blocking and re-check on the open handle: the path may
		// have been swapped for a FIFO since the stat above.
		if f, err := openNB(pr, p, false); err == nil {
			if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
				e.MediaType = detectMedia(p, f)
			}
			f.Close()
		}
	}
	return e, nil
}

// File is an open regular file inside a project.
type File struct {
	*os.File
	Info      fs.FileInfo
	MediaType string
}

// OpenFile opens a regular file for reading. Anything else (directory,
// FIFO, socket, device) is ErrNotFile, decided on the open handle before
// any byte is read.
func (s *Store) OpenFile(projectID, rel string) (*File, error) {
	p, err := ValidateRelPath(rel)
	if err != nil {
		return nil, err
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("open"); err != nil {
		return nil, mapErr(err)
	}
	f, err := openNB(pr, p, false)
	if err != nil {
		return nil, mapErr(err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, ErrNotFile
	}
	return &File{File: f, Info: info, MediaType: detectMedia(p, f)}, nil
}

// detectMedia picks a type from the extension, else from the first 512
// bytes. It restores the read offset. f must be a regular file.
func detectMedia(p string, f *os.File) string {
	if t := mime.TypeByExtension(path.Ext(p)); t != "" {
		return t
	}
	buf := make([]byte, 512)
	n, _ := io.ReadFull(f, buf)
	f.Seek(0, io.SeekStart)
	return http.DetectContentType(buf[:n])
}
