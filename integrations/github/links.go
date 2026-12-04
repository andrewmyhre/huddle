package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/andrewmyhre/huddle/integrations"
)

// Repository association (IMM-2983, ADR 0004 section 8). GitHub is a Linker:
// the resources a project may link are the repositories the organization's
// installation can see, listed through the App with a token narrowed to
// metadata:read. A link is a project_integration_links row (resource_kind
// "repository"); the framework in server/projectintegrations.go owns the
// routes, the permission check and the audit.

// ResourceRepository is the resource kind of a linked repository. The
// resource id is the lowercased "owner/name" (GitHub names are case
// insensitive and the webhook lowercases them), and the numeric repository id
// travels as Resource.ExternalID so a rename finds the link again.
const ResourceRepository = "repository"

// Link check statuses (integrations.LinkCheck.Status).
const (
	CheckProtected    = "protected"
	CheckNotProtected = "not_protected"
	CheckUnknown      = "unknown"
)

var (
	_ integrations.Linker           = (*GitHub)(nil)
	_ integrations.LinkChecker      = (*GitHub)(nil)
	_ integrations.TruncatingLinker = (*GitHub)(nil)
)

// installationFor reads the installation a link call acts on and refuses one
// that is not there or is suspended. The installation id is server-set, so a
// request cannot name another organization's.
func (g *GitHub) installationFor(h integrations.Host, cfg integrations.Config) (*Client, int64, error) {
	app, ok := g.App()
	if !ok {
		return nil, 0, integrations.Refusal("GitHub is not configured for this deployment")
	}
	id, ok := InstallationID(cfg.Public)
	if !ok {
		return nil, 0, integrations.Refusal("GitHub is not installed for this organization")
	}
	if s, _ := cfg.Public["suspended"].(bool); s {
		return nil, 0, integrations.Refusal("the GitHub installation is suspended; resume it on GitHub to link repositories")
	}
	return NewClient(app, h.HTTP()), id, nil
}

var metadataRead = map[string]string{"metadata": "read"}

// Candidates lists the repositories the installation can see. The user is not
// consulted: the installation, not the person, is what GitHub grants, and the
// route already requires the project manager's permission.
func (g *GitHub) Candidates(ctx context.Context, h integrations.Host, cfg integrations.Config, user string) ([]integrations.Resource, error) {
	rs, _, err := g.CandidatesTruncated(ctx, h, cfg, user)
	return rs, err
}

// CandidatesTruncated is Candidates and says whether the listing stopped at
// the cap (maxRepositoryPages pages) with more repositories left, so the
// route can tell the manager rather than drop them silently.
func (g *GitHub) CandidatesTruncated(ctx context.Context, h integrations.Host, cfg integrations.Config, _ string) ([]integrations.Resource, bool, error) {
	c, id, err := g.installationFor(h, cfg)
	if err != nil {
		return nil, false, err
	}
	tok, err := c.InstallationToken(ctx, id, TokenOptions{Permissions: metadataRead})
	if err != nil {
		return nil, false, err
	}
	repos, truncated, err := c.InstallationRepositories(ctx, tok)
	if err != nil {
		return nil, false, err
	}
	out := make([]integrations.Resource, 0, len(repos))
	for _, r := range repos {
		if !validFullName(r.FullName) || r.ID < 1 {
			continue
		}
		visibility := "public"
		if r.Private {
			visibility = "private"
		}
		out = append(out, integrations.Resource{
			Kind: ResourceRepository, ID: strings.ToLower(r.FullName), Label: r.FullName,
			ExternalID: strconv.FormatInt(r.ID, 10),
			Attrs:      map[string]string{"visibility": visibility, "default_branch": r.DefaultBranch, "archived": strconv.FormatBool(r.Archived)},
		})
	}
	return out, truncated, nil
}

// validFullName is repoRe plus the two names GitHub never has and a URL path
// would resolve away: "." and "..", as owner or as name.
func validFullName(full string) bool {
	if !repoRe.MatchString(full) {
		return false
	}
	for _, part := range strings.Split(full, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func splitRepo(full string) (owner, name string, ok bool) {
	if !validFullName(full) {
		return "", "", false
	}
	owner, name, _ = strings.Cut(full, "/")
	return owner, name, true
}

// Allowed re-verifies, at link time and against GitHub, that the installation
// can see the repository, so a client's list is never trusted: it asks for a
// token narrowed to that one repository (GitHub refuses a repository the
// installation does not hold) and reads the repository with it to confirm the
// numeric id is the one that was listed (a repository deleted and recreated
// under the same name is another repository).
func (g *GitHub) Allowed(ctx context.Context, h integrations.Host, cfg integrations.Config, r integrations.Resource) error {
	if r.Kind != ResourceRepository {
		return errors.New("github: only repositories can be linked")
	}
	owner, name, ok := splitRepo(r.ID)
	if !ok || r.ID != strings.ToLower(r.ID) || r.ExternalID == "" {
		return errors.New("github: not a repository")
	}
	c, id, err := g.installationFor(h, cfg)
	if err != nil {
		return err
	}
	if login, _ := cfg.Public["account_login"].(string); login != "" && !strings.EqualFold(login, owner) {
		return errors.New("github: the repository is not in the installation's account")
	}
	tok, err := c.InstallationToken(ctx, id, TokenOptions{Repositories: []string{name}, Permissions: metadataRead})
	if err != nil {
		return err
	}
	status, raw, err := c.installGet(ctx, tok, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return errors.New("github: the installation cannot read the repository")
	}
	var got struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	}
	if json.Unmarshal(raw, &got) != nil || strconv.FormatInt(got.ID, 10) != r.ExternalID || strings.ToLower(got.FullName) != r.ID {
		return errors.New("github: the repository is not the one that was listed")
	}
	return nil
}

// CheckLink reads the default branch's protection, read-only, and reports it
// to the manager (ADR 0004 section 8.2: a token that can push is only as safe
// as the branch behind it). Classic protection needs the App's
// administration:read permission; a ruleset needs only metadata. A missing
// permission, a missing branch or a failed call is "unknown", never a
// refusal: the link is already allowed.
func (g *GitHub) CheckLink(ctx context.Context, h integrations.Host, cfg integrations.Config, r integrations.Resource) (integrations.LinkCheck, error) {
	owner, name, ok := splitRepo(r.ID)
	branch := r.Attrs["default_branch"]
	if !ok || branch == "" {
		return unknownCheck("The repository's default branch is not known, so its protection was not checked."), nil
	}
	c, id, err := g.installationFor(h, cfg)
	if err != nil {
		return integrations.LinkCheck{}, err
	}
	base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	// Try the wider token first; an App without administration:read cannot be
	// given it, so fall back to the rulesets read.
	canAdmin := true
	tok, err := c.InstallationToken(ctx, id, TokenOptions{Repositories: []string{name}, Permissions: map[string]string{"metadata": "read", "administration": "read"}})
	if err != nil {
		canAdmin = false
		if tok, err = c.InstallationToken(ctx, id, TokenOptions{Repositories: []string{name}, Permissions: metadataRead}); err != nil {
			return integrations.LinkCheck{}, err
		}
	}
	if canAdmin {
		status, raw, err := c.installGet(ctx, tok, base+"/branches/"+url.PathEscape(branch)+"/protection")
		if err != nil {
			return integrations.LinkCheck{}, err
		}
		switch {
		case status == http.StatusOK:
			return integrations.LinkCheck{Status: CheckProtected, Message: "The default branch " + branch + " is protected."}, nil
		case status == http.StatusNotFound && isNotProtected(raw):
			// No classic rule: a ruleset may still protect it.
		default:
			canAdmin = false // forbidden or unreadable: classic protection is unknown
		}
	}
	rules, err := g.branchRules(ctx, c, tok, base, branch)
	if err != nil {
		return unknownCheck("The default branch's protection could not be read."), nil
	}
	switch {
	case rules > 0:
		return integrations.LinkCheck{Status: CheckProtected, Message: "The default branch " + branch + " is protected by a ruleset."}, nil
	case canAdmin:
		return integrations.LinkCheck{Status: CheckNotProtected, Message: "The default branch " + branch + " is not protected. A token that can push can change it directly: require a pull request on it."}, nil
	}
	return unknownCheck("The default branch's classic protection could not be read: the GitHub App needs the Administration: read permission. No ruleset applies to " + branch + "."), nil
}

func unknownCheck(msg string) integrations.LinkCheck {
	return integrations.LinkCheck{Status: CheckUnknown, Message: msg}
}

// branchRules counts the active rules that apply to a branch
// (GET /repos/{o}/{r}/rules/branches/{branch}).
func (g *GitHub) branchRules(ctx context.Context, c *Client, tok Token, base, branch string) (int, error) {
	status, raw, err := c.installGet(ctx, tok, base+"/rules/branches/"+url.PathEscape(branch))
	if err != nil {
		return 0, err
	}
	if status != http.StatusOK {
		return 0, errors.New("github: rules unreadable")
	}
	var rules []json.RawMessage
	if json.Unmarshal(raw, &rules) != nil {
		return 0, errors.New("github: unreadable answer")
	}
	return len(rules), nil
}
