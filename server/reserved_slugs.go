package server

import (
	"context"
	"fmt"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"
)

// reservedSlugs are the first path segments the app itself uses, so an
// organization or project with one of them as its slug could not be reached
// at /{slug}/... (IMM-2185: a project lives at /{project}/... with one
// organization and an organization's at /{org}/{project}/... with several).
// Derived from, and pinned against, these places by
// TestReservedSlugsCoverTheTopLevelPaths:
//
//   - charts/huddle/templates/ingress.yaml: the prefixes sent to the API (api, auth,
//     health, files, view), which the browser never reaches as UI pages at all, and the
//     same list as the UI keeps it (API_PREFIXES in ui/src/lib/sw-policy.ts,
//     the proxy list in ui/vite.config.ts);
//   - ui/src/routes: the UI's top-level routes (account, activity, orgs, projects,
//     providers, sessions, settings), through route groups; "lab" stays reserved after IMM-2560
//     removed its route, so an old /lab URL never names a project;
//   - ui/static: the static directories served at the root (icons);
//   - deploy/ui-nginx.conf: the paths nginx answers itself (docs, the public
//     agent docs, IMM-2806).
//
// Top-level files (favicon.svg, manifest.webmanifest, service-worker.js)
// and _app hold a dot or an underscore, which no slug can, so they need no
// entry.
var reservedSlugs = map[string]bool{
	"api": true, "auth": true, "health": true,
	"activity": true, "sessions": true, "lab": true, "orgs": true, "projects": true, "providers": true,
	"icons": true, "admin": true, "me": true, "queue": true, "files": true, "view": true, "settings": true, "account": true, "docs": true,
}

// checkReservedSlug refuses a slug that is a top-level path of the app. It
// runs on create only: a slug is fixed afterwards, and rows created before
// the check are left alone (no constraint, so no migration can fail on
// existing data; WarnReservedSlugs reports them at startup).
func checkReservedSlug(slug string) error {
	if reservedSlugs[slug] {
		return huma.Error422UnprocessableEntity(fmt.Sprintf("slug %q is reserved: /%s is a path of the app itself", slug, slug))
	}
	return nil
}

// ReservedSlugRows names the organizations and projects whose slug is
// reserved: rows made before checkReservedSlug, which the UI cannot reach at
// their path. Each is "organization <slug>" or "project <org>/<slug>".
func ReservedSlugRows(ctx context.Context, store OrganizationSlugs) ([]string, error) {
	orgs, err := store.ListOrganizations(ctx)
	if err != nil {
		return nil, err
	}
	projects, err := store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	slugOf := map[string]string{}
	var out []string
	for _, o := range orgs {
		slugOf[uuidString(o.ID)] = o.Slug
		if reservedSlugs[o.Slug] {
			out = append(out, "organization "+o.Slug)
		}
	}
	for _, p := range projects {
		if reservedSlugs[p.Slug] {
			out = append(out, "project "+slugOf[uuidString(p.OrganizationID)]+"/"+p.Slug)
		}
	}
	return out, nil
}

// WarnReservedSlugs logs, once at startup, every row ReservedSlugRows finds.
// A failure to read is logged and otherwise ignored: it is advice, not a
// reason to refuse to start.
func WarnReservedSlugs(ctx context.Context, store OrganizationSlugs, log *zap.Logger) {
	rows, err := ReservedSlugRows(ctx, store)
	if err != nil {
		log.Warn("could not check slugs against the reserved paths", zap.Error(err))
		return
	}
	for _, r := range rows {
		log.Warn("slug is reserved for a path of the app, so the UI cannot reach it at /{slug}/; rename by recreating it", zap.String("row", r))
	}
}
