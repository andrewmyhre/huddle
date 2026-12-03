package broker

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrZipTooLarge is a zip (or its preflight walk) that crossed a cap. It
// answers 413 like an oversize upload.
var ErrZipTooLarge = fmt.Errorf("%w: the selection is over the zip cap", ErrTooLarge)

// zipItem is one entry the zip will hold.
type zipItem struct {
	rel  string // the path below the project root, also the entry name
	dir  bool
	size int64
	mod  time.Time
}

// ZipPlan is what a walk found: the items in walk order and the totals.
type ZipPlan struct {
	items []zipItem
	ZipPreflight
}

// zipEntryName reports whether rel is safe as a zip entry name: relative,
// clean, valid UTF-8 and free of backslashes and control characters, so no
// extractor, on any platform, can read it as absolute or as a step up.
func zipEntryName(rel string) bool {
	if len(rel) > MaxPathBytes || !utf8.ValidString(rel) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "." || seg == ".." || seg == "" {
			return false
		}
		// A drive prefix ("C:") would make the name absolute on Windows.
		if len(seg) >= 2 && seg[1] == ':' && (seg[0]|0x20 >= 'a' && seg[0]|0x20 <= 'z') {
			return false
		}
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	return true
}

// walker collects a ZipPlan under the caps.
type walker struct {
	ctx  context.Context
	pr   *os.Root
	s    *Store
	plan *ZipPlan
	seen map[string]struct{}
	// scanned counts raw directory entries read; scanCap bounds it.
	scanned, scanCap int64
	// readDir reads at most limit entries of an open directory; tests
	// replace it to see what a walk asks for.
	readDir func(d dirReader, limit int) ([]fs.DirEntry, error)
}

func (w *walker) over() bool {
	p := w.plan
	return p.Bytes > p.MaxBytes || p.Files+p.Dirs > p.MaxEntries
}

// add records an item once, whichever way it was reached, and reports
// whether a cap is now crossed.
func (w *walker) add(it zipItem) bool {
	if _, dup := w.seen[it.rel]; dup {
		return false
	}
	w.seen[it.rel] = struct{}{}
	w.plan.items = append(w.plan.items, it)
	if it.dir {
		w.plan.Dirs++
	} else {
		w.plan.Files++
		w.plan.Bytes += it.size
	}
	if w.over() {
		w.plan.Exceeded = true
		return true
	}
	return false
}

var errStopWalk = errors.New("stop walk")

// descend adds dir (already known to be a directory) and everything below.
func (w *walker) descend(dir string, depth int, mod time.Time) error {
	if dir != "." && w.add(zipItem{rel: dir, dir: true, mod: mod}) {
		return errStopWalk
	}
	f, err := openNB(w.pr, dir, true)
	if err != nil {
		return mapErr(err)
	}
	if err := w.s.fault("zipdir"); err != nil {
		f.Close()
		return mapErr(err)
	}
	// Read no more raw entries than the walk's scan budget still allows,
	// plus one to notice it is crossed, so a huge directory costs bounded
	// memory and time. Skipped entries (symlinks and the like) count here
	// but not against the entry cap, which counts what the zip keeps.
	scanLeft := w.scanCap - w.scanned
	des, err := w.readDir(f, int(min(scanLeft, int64(1<<30)))+1)
	f.Close()
	if err != nil {
		return mapErr(err)
	}
	if int64(len(des)) > scanLeft {
		w.plan.Exceeded = true
		return errStopWalk
	}
	w.scanned += int64(len(des))
	sort.Slice(des, func(i, j int) bool { return des[i].Name() < des[j].Name() })
	for _, de := range des {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		name := de.Name()
		rel := name
		if dir != "." {
			rel = dir + "/" + name
		}
		if !zipEntryName(rel) || tempNameRe.MatchString(name) {
			w.plan.Skipped++
			continue
		}
		switch t := de.Type(); {
		case t.IsDir():
			if depth+1 > MaxZipDepth {
				w.plan.Skipped++
				continue
			}
			info, err := de.Info()
			if err != nil {
				continue // vanished
			}
			if err := w.descend(rel, depth+1, info.ModTime()); err != nil {
				return err
			}
		case t.IsRegular():
			info, err := de.Info()
			if err != nil {
				continue // vanished
			}
			if w.add(zipItem{rel: rel, size: info.Size(), mod: info.ModTime()}) {
				return errStopWalk
			}
		default:
			// A symlink (never followed below a named directory, so a link
			// cannot add a tree twice or loop) or a special file.
			w.plan.Skipped++
		}
	}
	return nil
}

// PlanZip walks the named paths of a project (each a file or a directory,
// "" being the whole project) under the store's caps. A named path may be a
// symlink that stays in the project; anything met below a named directory
// that is a symlink or a special file is skipped. A walk that crosses a cap
// stops there with Exceeded set; its error is nil.
func (s *Store) PlanZip(ctx context.Context, projectID string, rels []string) (*ZipPlan, error) {
	if len(rels) == 0 || len(rels) > MaxZipPaths {
		return nil, fmt.Errorf("%w: name between 1 and %d paths", ErrBadPath, MaxZipPaths)
	}
	cleaned := make([]string, len(rels))
	for i, r := range rels {
		p, err := ValidateRelPath(r)
		if err != nil {
			return nil, err
		}
		cleaned[i] = p
	}
	pr, err := s.project(projectID)
	if err != nil {
		return nil, err
	}
	defer pr.Close()
	if err := s.fault("zip"); err != nil {
		return nil, mapErr(err)
	}
	w := &walker{ctx: ctx, pr: pr, s: s, seen: map[string]struct{}{}, plan: &ZipPlan{}, readDir: readEntries}
	w.plan.MaxBytes, w.plan.MaxEntries = s.zipCaps()
	w.scanCap = w.plan.MaxEntries * ZipScanFactor
	for _, p := range cleaned {
		// Every named path becomes an entry name, so an unsafe one is
		// refused here, before any byte, whether it is a file or a directory.
		if p != "." && !zipEntryName(p) {
			return nil, fmt.Errorf("%w: %q cannot be a zip entry name", ErrBadPath, p)
		}
		info, err := pr.Stat(p)
		if err != nil {
			return nil, mapErr(err)
		}
		switch {
		case info.IsDir():
			err = w.descend(p, 0, info.ModTime())
		case info.Mode().IsRegular():
			if w.add(zipItem{rel: p, size: info.Size(), mod: info.ModTime()}) {
				err = errStopWalk
			}
		default:
			return nil, ErrNotFile
		}
		if errors.Is(err, errStopWalk) {
			return w.plan, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return w.plan, nil
}

func (s *Store) zipCaps() (bytes, entries int64) {
	bytes, entries = s.MaxZipBytes, s.MaxZipEntries
	if bytes <= 0 {
		bytes = DefaultMaxZipBytes
	}
	if entries <= 0 {
		entries = DefaultMaxZipEntries
	}
	return
}

// ctxReader fails reads once ctx ends, so a zip stream is bounded in time
// however steadily the client reads.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// WriteZip streams plan as a zip to w. The bytes actually read are counted
// against the cap again, since a file can grow after the plan was made; the
// call fails with ErrZipTooLarge the moment the total passes it. Memory is
// one copy buffer and the zip writer's: nothing is held whole. A failure
// after the first byte leaves a zip without its central directory, which no
// reader accepts; the caller must also cut the connection.
func (s *Store) WriteZip(ctx context.Context, w io.Writer, projectID string, plan *ZipPlan) error {
	pr, err := s.project(projectID)
	if err != nil {
		return err
	}
	defer pr.Close()
	maxBytes, _ := s.zipCaps()
	var total int64
	zw := zip.NewWriter(w)
	for _, it := range plan.items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !zipEntryName(it.rel) { // the plan checked it; the writer re-checks what it writes
			return fmt.Errorf("%w: unsafe zip entry name", ErrBadPath)
		}
		if it.dir {
			if _, err := zw.CreateHeader(&zip.FileHeader{Name: it.rel + "/", Method: zip.Store, Modified: it.mod}); err != nil {
				return err
			}
			continue
		}
		if err := s.fault("zipfile"); err != nil {
			return err
		}
		f, err := openNB(pr, it.rel, false)
		if err != nil {
			continue // gone or changed since the plan
		}
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			f.Close()
			continue
		}
		hdr := &zip.FileHeader{Name: it.rel, Method: zip.Deflate, Modified: fi.ModTime()}
		hdr.SetMode(0o644)
		ew, err := zw.CreateHeader(hdr)
		if err != nil {
			f.Close()
			return err
		}
		// Copy at most what is left of the cap, plus one byte to see that
		// the file would have gone past it.
		n, err := io.Copy(ew, io.LimitReader(ctxReader{ctx, f}, maxBytes-total+1))
		f.Close()
		total += n
		if err != nil {
			return err
		}
		if total > maxBytes {
			return ErrZipTooLarge
		}
	}
	return zw.Close()
}

// zipPaths reads the repeated path parameter. None is a 400 (PlanZip); an
// empty value is the project root.
func zipPaths(r *http.Request) []string { return r.URL.Query()["path"] }

func (s *Server) zipPreflight(w http.ResponseWriter, r *http.Request) {
	ps := zipPaths(r)
	ctx, cancel := context.WithTimeout(r.Context(), s.zipDuration())
	defer cancel()
	plan, err := s.store.PlanZip(ctx, r.PathValue("project"), ps)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// A walk longer than ProgressTimeout is fine: the writer limited() hands
	// us re-arms the write deadline before every Write
	// (TestZipSlowWalkStillAnswers).
	writeJSON(w, http.StatusOK, plan.ZipPreflight)
}

func (s *Server) zipDuration() time.Duration {
	if s.MaxZipDuration > 0 {
		return s.MaxZipDuration
	}
	return DefaultMaxZipDuration
}

// zip answers the cap with 413 before the first byte; once streaming has
// begun a failure aborts the connection, since the status is sent.
func (s *Server) zip(w http.ResponseWriter, r *http.Request) {
	ps := zipPaths(r)
	ctx, cancel := context.WithTimeout(r.Context(), s.zipDuration())
	defer cancel()
	select {
	case s.zipSem <- struct{}{}:
		defer func() { <-s.zipSem }()
	default:
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusServiceUnavailable, "busy")
		return
	}
	project := r.PathValue("project")
	plan, err := s.store.PlanZip(ctx, project, ps)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if plan.Exceeded {
		s.fail(w, r, ErrZipTooLarge)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", "attachment")
	h.Set("X-Accel-Buffering", "no") // a reverse proxy must not spool the zip
	w.WriteHeader(http.StatusOK)
	if err := s.store.WriteZip(ctx, w, project, plan); err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.Warn("zip stream cut", "path", r.URL.Path, "err", err)
		}
		panic(http.ErrAbortHandler)
	}
}
