// Command huddle-import copies one old Huddle project (a folder under the old
// projects directory) into huddle-go: it creates the project through the
// public API if it is missing and streams the folder's files into the
// project's files. A dry run (-dry-run) lists the plan and sends nothing.
// See docs/import-project.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Options are the parsed flags.
type Options struct {
	Dir       string
	Slug      string
	Name      string
	NameSet   bool
	Dry       bool
	Overwrite bool
	// Instructions is InstrMissing (default), InstrOverwrite or InstrSkip.
	Instructions string
	Extra        []string
	Verbose      bool
}

// Run does the import: plan, then (unless Dry) create and copy. It returns a
// non-nil error when anything failed or was refused for size.
func Run(ctx context.Context, o Options, api *API, out io.Writer) error {
	items, err := Walk(o.Dir, o.Extra)
	if err != nil {
		return err
	}
	sum := Summarize(items)
	mode := "import"
	if o.Dry {
		mode = "dry run"
	}
	fmt.Fprintf(out, "%s: %s -> project %q (name %q)\n", mode, o.Dir, o.Slug, o.Name)
	for _, it := range items {
		switch {
		case it.Skip != "":
			fmt.Fprintf(out, "skip   %q (%s)\n", it.Rel, it.Skip)
		case it.Dir:
			fmt.Fprintf(out, "mkdir  %q\n", it.Rel)
		case o.Dry:
			fmt.Fprintf(out, "copy   %q (%d bytes)\n", it.Rel, it.Size)
		}
	}
	var review []Item
	for _, it := range items {
		if it.Skip == "" && it.Review != "" {
			review = append(review, it)
		}
	}
	if len(review) > 0 {
		fmt.Fprintf(out, "review these (copied unless you add -ignore):\n")
		for _, it := range review {
			fmt.Fprintf(out, "  %q (%d bytes): %s\n", it.Rel, it.Size, it.Review)
		}
	}
	if o.Instructions == "" {
		o.Instructions = InstrMissing
	}
	if o.Dry {
		src, ierr := planInstructions(o)
		switch {
		case ierr != nil:
			fmt.Fprintf(out, "instructions: would be refused: %v\n", ierr)
		case src != nil:
			fmt.Fprintf(out, "instructions: would set from %s (%d bytes)%s\n", strings.Join(src.Files, " and "), len(src.Text), map[bool]string{true: "; replacing any", false: " if the project has none"}[o.Instructions == InstrOverwrite])
		case o.Instructions == InstrSkip:
			fmt.Fprintf(out, "instructions: skipped (-instructions=skip)\n")
		}
		fmt.Fprintf(out, "would create %d directories and copy %d files (%d bytes); skipped %d (%d over the %d MiB cap)\n",
			sum.Dirs, sum.Files, sum.Bytes, sum.Skipped, sum.Large, MaxUploadBytes>>20)
		return nil
	}
	proj, err := (*ProjectInfo)(nil), error(nil)
	if api.Token != "" {
		// A project token is bound to one project and holds no Projects
		// permission (Projects: Read would also list the project's secret
		// names), so there is nothing to look up, create or rename: every
		// file call below is refused 403 unless -slug names that project.
		mine, perr := api.OwnProjects(ctx)
		if perr != nil {
			return perr
		}
		if len(mine) != 1 || (mine[0].Slug != o.Slug && mine[0].ID != o.Slug) {
			names := make([]string, len(mine))
			for i, m := range mine {
				names[i] = m.Slug
			}
			return fmt.Errorf("the token is bound to project %q, not %q (-slug); nothing was written", strings.Join(names, ","), o.Slug)
		}
		fmt.Fprintf(out, "token mode: project %q is the one the token is bound to\n", o.Slug)
		if o.NameSet {
			fmt.Fprintf(out, "-name is ignored with a token (it cannot rename a project)\n")
		}
	} else {
		proj, err = api.GetProject(ctx, o.Slug)
	}
	if err != nil {
		return err
	}
	switch {
	case api.Token != "":
	case proj == nil:
		proj, err = api.CreateProject(ctx, o.Slug, o.Name)
		var se *StatusError
		if errors.As(err, &se) && se.Status == http.StatusConflict {
			// Lost a race with another run: the project exists now.
			proj, err = api.GetProject(ctx, o.Slug)
			if err == nil && proj == nil {
				err = errors.New("project create answered 409 but it cannot be read")
			}
		} else if err == nil {
			fmt.Fprintf(out, "created project %s (%s)\n", proj.Slug, proj.ID)
		}
		if err != nil {
			return err
		}
	default:
		fmt.Fprintf(out, "project %s exists (%s)\n", proj.Slug, proj.ID)
		if o.NameSet && proj.Name != o.Name {
			if err := api.RenameProject(ctx, o.Slug, o.Name); err != nil {
				return err
			}
			fmt.Fprintf(out, "renamed project to %q\n", o.Name)
		}
	}
	var created, replaced, kept, failed, refused int
	var bytesSent int64
	for _, it := range items {
		if it.Skip != "" {
			continue
		}
		if it.Dir {
			if err := api.Mkdir(ctx, o.Slug, it.Rel); err != nil {
				failed++
				fmt.Fprintf(out, "FAILED mkdir %q: %v\n", it.Rel, err)
			}
			continue
		}
		res, err := api.Upload(ctx, o.Slug, it.Rel, it.Abs, it.Size, o.Overwrite)
		switch {
		case errors.Is(err, ErrTooLarge):
			refused++
			fmt.Fprintf(out, "REFUSED %q: the server refused it as too large\n", it.Rel)
		case err != nil:
			failed++
			fmt.Fprintf(out, "FAILED %q: %v\n", it.Rel, err)
		case res == Exists:
			kept++
			if o.Verbose {
				fmt.Fprintf(out, "exists %q (kept; -overwrite replaces)\n", it.Rel)
			}
		default:
			if res == Created {
				created++
			} else {
				replaced++
			}
			bytesSent += it.Size
			if o.Verbose {
				fmt.Fprintf(out, "copied %q (%d bytes)\n", it.Rel, it.Size)
			}
		}
	}
	fmt.Fprintf(out, "files: %d created, %d replaced, %d already there; %d bytes sent; %d skipped (%d over the cap), %d refused by the server, %d failed; %d busy retries\n",
		created, replaced, kept, bytesSent, sum.Skipped, sum.Large, refused, failed, api.Retries)
	ierr := applyInstructions(ctx, o, api, out)
	if ierr != nil {
		fmt.Fprintf(out, "instructions: NOT set: %v\n", ierr)
	}
	return errors.Join(finishFiles(out, sum, failed+refused), ierr)
}

func finishFiles(out io.Writer, sum Summary, bad int) error {
	if sum.Large > 0 {
		fmt.Fprintf(out, "%d file(s) over the cap were not copied; they are listed above as skip\n", sum.Large)
		return fmt.Errorf("%d file(s) over the %d MiB cap were not copied", sum.Large, MaxUploadBytes>>20)
	}
	if bad > 0 {
		return fmt.Errorf("%d file(s) failed or were refused", bad)
	}
	return nil
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func readSecret(p string, warn io.Writer) (string, error) {
	if st, err := os.Stat(p); err == nil && st.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(warn, "huddle-import: warning: %s is readable by group or others (mode %04o); chmod 600 it\n", p, st.Mode().Perm())
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func run(args []string, stdout, stderr io.Writer) error {
	fl := flag.NewFlagSet("huddle-import", flag.ContinueOnError)
	fl.SetOutput(stderr)
	dir := fl.String("dir", "", "the old project's folder (required)")
	slug := fl.String("slug", "", "the new project's slug (default: derived from the folder name)")
	name := fl.String("name", "", "the new project's display name (default: the folder name); on an existing project, renames it")
	api := fl.String("api", "", "API base URL (required unless -dry-run)")
	org := fl.String("org", "", "organization id or slug (required unless -dry-run)")
	tokenFile := fl.String("token-file", "", "file holding a bearer token; files only, for a Project Files Writer project token; it cannot look up, create or rename a project")
	cookieFile := fl.String("cookie-file", "", "file holding a Cookie header value (a session); needed to create the project")
	host := fl.String("host", "", "send this Host header")
	dry := fl.Bool("dry-run", false, "list what would be created and copied, with sizes; send nothing (no API access)")
	overwrite := fl.Bool("overwrite", false, "replace files that already exist (default: keep them)")
	instr := fl.String("instructions", InstrMissing, "project instructions from the root CLAUDE.md / AGENTS.md: missing (set only when the project has none), overwrite (replace them), skip")
	verbose := fl.Bool("v", false, "list every file copied or kept")
	var extra listFlag
	fl.Var(&extra, "ignore", "extra glob to skip, matched on the path and on the name, case-insensitive (repeatable)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *instr != InstrMissing && *instr != InstrOverwrite && *instr != InstrSkip {
		return fmt.Errorf("-instructions must be %s, %s or %s", InstrMissing, InstrOverwrite, InstrSkip)
	}
	if *dir == "" {
		return errors.New("-dir is required")
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if err := checkRoot(abs); err != nil {
		return err
	}
	o := Options{Dir: abs, Slug: *slug, Name: *name, NameSet: *name != "", Dry: *dry, Overwrite: *overwrite, Instructions: *instr, Extra: extra, Verbose: *verbose}
	base := filepath.Base(abs)
	if o.Slug == "" {
		o.Slug = Slugify(base)
	}
	if !slugRE.MatchString(o.Slug) {
		return fmt.Errorf("%q is not a valid slug (a DNS label starting with a letter); pass -slug", o.Slug)
	}
	if o.Name == "" {
		o.Name = base
	}
	a := &API{HTTP: &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if !o.Dry {
		if (*tokenFile == "") == (*cookieFile == "") {
			return errors.New("give exactly one of -token-file and -cookie-file")
		}
		if *api == "" || (*org == "" && *tokenFile == "") {
			return errors.New("-api is required unless -dry-run, and -org unless -token-file")
		}
		a.Base, a.Org, a.Host = strings.TrimRight(*api, "/"), *org, *host
		var e error
		if *tokenFile != "" {
			a.Token, e = readSecret(*tokenFile, stderr)
		} else {
			a.Cookie, e = readSecret(*cookieFile, stderr)
		}
		if e != nil {
			return e
		}
	}
	return Run(context.Background(), o, a, stdout)
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "huddle-import:", err)
		os.Exit(1)
	}
}
