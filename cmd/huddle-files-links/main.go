// Command huddle-files-links keeps ~/huddle/<env>/<org-slug>/<project-slug>
// symlinks pointing at each project's files folder on the NFS export
// (IMM-2463), so Samba and VS Code Remote-SSH can open a project by name.
//
// The folder is <export-root>/<agents-ns>/project-<id>-files:
// volumes.FilesClaim names the claim and the nfs provisioner puts it under
// the agents namespace's folder on the host. The command lists projects from
// GET <api>/api/v1/projects, then makes the links match: create missing ones,
// repoint wrong ones, prune links whose project is gone. It is idempotent. It
// only ever touches symlinks two levels under <links-root>/<env> whose target
// is under <export-root>/<agents-ns>/project-; anything else there is left
// alone.
//
// With -samba-include it also writes a Samba include file with one share per
// project, [huddle-<env>-<org>-<slug>], whose path is the real export folder
// (never the link), "wide links = no" and "follow symlinks = yes". Samba then
// confines every share to its own folder: a symlink an agent plants in its
// workspace that points at /data/k8s-nfs, another project or a prod folder is
// not followed out. (A single share over the link farm would need wide links,
// and that is exactly the hole this avoids.) The command writes the file and
// never reloads Samba; the owner does, with smbcontrol all reload-config.
// Shares of deleted projects disappear because the file is regenerated whole.
//
// It is a Go command rather than a shell script so the planning logic is
// unit-tested in CI (which has no jq) and the owner's host needs only the
// static binary: go build -o ~/bin/huddle-files-links ./cmd/huddle-files-links
//
// Usage:
//
//	huddle-files-links -env dev -agents-ns huddle-go-agents \
//	    -api https://huddle-go-dev.example -cookie-file ~/.config/huddle/dev.cookie [-dry-run]
//
// A project token lists only its own project, so with -token-file every other
// project's link (and share) counts as stale and is pruned. For every project
// use a signed-in user's session cookie (-cookie-file, the Cookie header
// value). A session cookie on disk is a full credential for that user: keep
// the file mode 0600 and out of backups. When it expires the API answers 401,
// the command exits non-zero with "list projects: ... 401" and changes
// nothing (links and the include file stay as they were). -projects-json
// reads a saved list and skips the API. Run it from cron or a systemd timer.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/andrewmyhre/huddle/client"
)

var (
	slugRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// Project is the part of the API's project the links need.
type Project struct {
	ID               string `json:"id"`
	Slug             string `json:"slug"`
	OrganizationSlug string `json:"organization_slug"`
}

// Action is one step of a plan.
type Action struct {
	Op     string // create, repoint, keep or prune
	Key    string // <org-slug>/<project-slug>
	Target string
}

// Desired maps each project to key -> target, skipping (and naming) any whose
// slugs or id are not safe to use as path parts.
func Desired(projects []Project, exportRoot, ns string) (want map[string]string, skipped []string) {
	want = map[string]string{}
	for _, p := range projects {
		if !slugRE.MatchString(p.OrganizationSlug) || !slugRE.MatchString(p.Slug) || !uuidRE.MatchString(p.ID) {
			skipped = append(skipped, fmt.Sprintf("%s/%s/%s", p.OrganizationSlug, p.Slug, p.ID))
			continue
		}
		want[p.OrganizationSlug+"/"+p.Slug] = filepath.Join(exportRoot, ns, "project-"+p.ID+"-files")
	}
	return want, skipped
}

// Plan compares the wanted links with the existing managed ones. The result is
// sorted by key, so output is stable.
func Plan(want, have map[string]string) []Action {
	var out []Action
	for k, t := range want {
		switch h, ok := have[k]; {
		case !ok:
			out = append(out, Action{"create", k, t})
		case h != t:
			out = append(out, Action{"repoint", k, t})
		default:
			out = append(out, Action{"keep", k, t})
		}
	}
	for k, t := range have {
		if _, ok := want[k]; !ok {
			out = append(out, Action{"prune", k, t})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Existing lists the managed symlinks under base (<links-root>/<env>): those
// two levels down whose target is under <exportRoot>/<ns>/project-.
func Existing(base, exportRoot, ns string) (map[string]string, error) {
	have := map[string]string{}
	prefix := filepath.Join(exportRoot, ns) + "/project-"
	orgs, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return have, nil
	}
	if err != nil {
		return nil, err
	}
	for _, o := range orgs {
		if !o.IsDir() { // a symlink to a directory is not a real org folder
			continue
		}
		ents, err := os.ReadDir(filepath.Join(base, o.Name()))
		if err != nil {
			return nil, err
		}
		for _, e := range ents {
			if e.Type()&fs.ModeSymlink == 0 {
				continue
			}
			t, err := os.Readlink(filepath.Join(base, o.Name(), e.Name()))
			if err != nil || !strings.HasPrefix(t, prefix) {
				continue
			}
			have[o.Name()+"/"+e.Name()] = t
		}
	}
	return have, nil
}

// Apply carries out a plan under base and writes one line per change to w.
// With dry set it only says what it would do.
//
// A create where something that is not one of our links already sits (a file,
// a folder, the owner's own symlink) is reported on w and skipped, and the
// rest of the plan still runs; the skipped paths come back as the error.
func Apply(base string, actions []Action, dry bool, w io.Writer) error {
	var skipped []string
	for _, a := range actions {
		path := filepath.Join(base, a.Key)
		switch a.Op {
		case "create", "repoint":
			if a.Op == "create" {
				if _, err := os.Lstat(path); err == nil {
					fmt.Fprintf(w, "skipping %s: something that is not a managed link is already there\n", path)
					skipped = append(skipped, path)
					continue
				}
			}
			if dry {
				fmt.Fprintf(w, "would %s %s -> %s\n", a.Op, path, a.Target)
				continue
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if a.Op == "repoint" {
				if err := os.Remove(path); err != nil {
					return err
				}
			}
			if err := os.Symlink(a.Target, path); err != nil {
				return err
			}
			fmt.Fprintf(w, "%s %s -> %s\n", a.Op, path, a.Target)
		case "prune":
			if dry {
				fmt.Fprintf(w, "would prune %s\n", path)
				continue
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			_ = os.Remove(filepath.Dir(path)) // only succeeds when empty
			fmt.Fprintf(w, "pruned %s\n", path)
		}
	}
	if len(skipped) > 0 {
		return fmt.Errorf("skipped %d path(s) that are not managed links: %s", len(skipped), strings.Join(skipped, ", "))
	}
	return nil
}

// maxShareName is Samba's limit on a share name.
const maxShareName = 80

var userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// SambaInclude renders the include file: one share per wanted project, named
// huddle-<env>-<org>-<slug>, over the real export folder. Names come only from
// validated slugs (DNS labels), so none can hold a newline, "]" or "=". A name
// over Samba's 80 characters, or one two projects would share (org "a-b" slug
// "c" against org "a" slug "b-c"), is skipped and named in the second result;
// keys are visited in order, so the same one always wins.
func SambaInclude(env, owner, force string, want map[string]string) (string, []string, error) {
	if !slugRE.MatchString(env) || !userRE.MatchString(owner) || !userRE.MatchString(force) {
		return "", nil, errors.New("unsafe env, owner or force user for the Samba file")
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# Generated by huddle-files-links (IMM-2463). Do not edit: it is rewritten whole.\n")
	var skipped []string
	seen := map[string]bool{}
	for _, k := range keys {
		name := "huddle-" + env + "-" + strings.ReplaceAll(k, "/", "-")
		if len(name) > maxShareName || seen[name] {
			skipped = append(skipped, k)
			continue
		}
		seen[name] = true
		fmt.Fprintf(&b, "\n[%s]\n\tcomment = huddle-go project files (%s)\n\tpath = %s\n\tread only = no\n\tvalid users = %s\n\tforce user = %s\n\tforce group = %s\n\tcreate mask = 0664\n\tdirectory mask = 2775\n\tfollow symlinks = yes\n\twide links = no\n",
			name, k, want[k], owner, force, force)
	}
	return b.String(), skipped, nil
}

// WriteIfChanged writes content to path by temp file and rename, unless it
// already holds exactly that. It reports whether it wrote (or would, in dry).
func WriteIfChanged(path, content string, dry bool) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && string(old) == content {
		return false, nil
	}
	if dry {
		return true, nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".huddle-shares-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), path)
}

func fetch(ctx context.Context, api string, opts ...client.Option) ([]Project, error) {
	list, err := client.New(api, http.DefaultClient, opts...).ListProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	out := make([]Project, len(list))
	for i, p := range list {
		out[i] = Project{ID: p.ID, Slug: p.Slug, OrganizationSlug: p.OrganizationSlug}
	}
	return out, nil
}

func decode(r io.Reader) ([]Project, error) {
	var body struct {
		Projects []Project `json:"projects"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&body); err != nil {
		return nil, err
	}
	return body.Projects, nil
}

func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func run(args []string, stdout, stderr io.Writer) error {
	fl := flag.NewFlagSet("huddle-files-links", flag.ContinueOnError)
	fl.SetOutput(stderr)
	home, _ := os.UserHomeDir()
	envName := fl.String("env", "", "folder under the links root (dev, prod); required")
	ns := fl.String("agents-ns", "", "the agents namespace folder on the export; required")
	api := fl.String("api", "", "API base URL; required unless -projects-json")
	tokenFile := fl.String("token-file", "", "file holding a bearer token")
	cookieFile := fl.String("cookie-file", "", "file holding a Cookie header value (a session cookie)")
	exportRoot := fl.String("export-root", "/data/k8s-nfs", "the NFS export root on this host")
	linksRoot := fl.String("links-root", filepath.Join(home, "huddle"), "where the links live")
	projectsJSON := fl.String("projects-json", "", "read the project list from this file instead of the API")
	sambaInclude := fl.String("samba-include", "", "also write a Samba include file with one share per project, here (e.g. /etc/samba/huddle-shares.conf)")
	sambaOwner := fl.String("samba-owner", currentUser(), "valid users of every generated share (default: the user running this command)")
	sambaForce := fl.String("samba-force", "huddle-files", "force user and group of every generated share (uid and gid 10001)")
	dry := fl.Bool("dry-run", false, "print the plan, change nothing")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if !slugRE.MatchString(*envName) || !slugRE.MatchString(*ns) {
		return errors.New("-env and -agents-ns are required and must be DNS labels")
	}
	if *linksRoot == "" {
		return errors.New("-links-root is empty (no home directory)")
	}
	var projects []Project
	var err error
	switch {
	case *projectsJSON != "":
		f, e := os.Open(*projectsJSON)
		if e != nil {
			return e
		}
		defer f.Close()
		projects, err = decode(f)
	case *api == "":
		return errors.New("-api or -projects-json is required")
	case *cookieFile != "":
		v, e := readSecret(*cookieFile)
		if e != nil {
			return e
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		projects, err = fetch(ctx, *api, client.WithHeader("Cookie", v))
	case *tokenFile != "":
		v, e := readSecret(*tokenFile)
		if e != nil {
			return e
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		projects, err = fetch(ctx, *api, client.WithToken(v))
	default:
		return errors.New("-token-file or -cookie-file is required with -api")
	}
	if err != nil {
		return err
	}
	want, skipped := Desired(projects, *exportRoot, *ns)
	for _, s := range skipped {
		fmt.Fprintf(stderr, "huddle-files-links: skipping project with an unsafe name or id: %s\n", s)
	}
	base := filepath.Join(*linksRoot, *envName)
	have, err := Existing(base, *exportRoot, *ns)
	if err != nil {
		return err
	}
	if *tokenFile != "" && *projectsJSON == "" {
		fmt.Fprintln(stderr, "huddle-files-links: a project token lists only its own project, so every other link and share will be pruned; use -cookie-file for all projects")
	}
	applyErr := Apply(base, Plan(want, have), *dry, stdout)
	if *sambaInclude != "" {
		conf, skippedShares, err := SambaInclude(*envName, *sambaOwner, *sambaForce, want)
		if err != nil {
			return err
		}
		for _, k := range skippedShares {
			fmt.Fprintf(stderr, "huddle-files-links: no share for %s: name too long or already taken\n", k)
		}
		wrote, err := WriteIfChanged(*sambaInclude, conf, *dry)
		if err != nil {
			return errors.Join(applyErr, err)
		}
		switch {
		case wrote && *dry:
			fmt.Fprintf(stdout, "would write %s\n", *sambaInclude)
		case wrote:
			fmt.Fprintf(stdout, "wrote %s; reload Samba: smbcontrol all reload-config\n", *sambaInclude)
		}
	}
	return applyErr
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "huddle-files-links:", err)
		os.Exit(1)
	}
}

// currentUser is the default -samba-owner: whoever runs the command, which is
// the person whose Samba login the shares are for. Empty if it cannot be
// found, and SambaInclude then refuses the empty owner.
func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}
