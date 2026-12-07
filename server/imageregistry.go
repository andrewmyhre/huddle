// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// RegistryChecker asks a registry whether a digest-pinned image reference
// exists (IMM-2924). The API runs it before a catalog image is saved, so a
// typo'd or never-pushed digest is refused at the form rather than found
// later as an ImagePullBackOff.
type RegistryChecker interface {
	// Exists is nil when the manifest the reference names is in the
	// registry, ErrManifestNotFound (possibly wrapped) when the registry
	// answered that it is not, and any other error when the check could not
	// run (unreachable, timed out, or an answer that says neither).
	Exists(ctx context.Context, reference string) error
	// ResolveTag is the digest (sha256:<64 hex>) the tag reference
	// host[:port]/repo:tag names now (IMM-3109). ErrManifestNotFound
	// (possibly wrapped) when the registry says the tag is not there, and
	// any other error when the check could not run, or the registry
	// answered without a Docker-Content-Digest.
	ResolveTag(ctx context.Context, tagReference string) (string, error)
}

// ErrManifestNotFound is the registry's definite "not there": a 404 for
// the digest, or a 200 for a different digest.
var ErrManifestNotFound = errors.New("the registry has no manifest with that digest")

// RegistryCheckTimeout bounds one check, and there is no retry: the Admin
// is waiting at a form.
const RegistryCheckTimeout = 5 * time.Second

// manifestAccept is every manifest media type a catalog image may be
// pushed as, so the registry does not answer 404 or 406 for a type the
// request did not list.
const manifestAccept = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

// httpRegistry is the real RegistryChecker: HEAD /v2/<repo>/manifests/<digest>.
// The local registry is plain HTTP, so the scheme is a setting
// (HUDDLE_RUNTIME_KUBERNETES_IMAGE_REGISTRY_SCHEME), not assumed.
type httpRegistry struct {
	scheme  string
	timeout time.Duration
	client  *http.Client
}

// NewHTTPRegistry returns the checker that speaks the registry HTTP API
// over scheme ("http" or "https"). It sends no credentials and follows no
// redirect.
func NewHTTPRegistry(scheme string, timeout time.Duration) RegistryChecker {
	return &httpRegistry{scheme: scheme, timeout: timeout, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// splitReference is the registry host, repository and digest of a
// catalog reference host[:port]/repo@sha256:hex, which CheckCatalogImage
// has already admitted.
func splitReference(ref string) (host, repo, digest string, err error) {
	name, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return "", "", "", fmt.Errorf("the reference %q has no digest", ref)
	}
	host, repo, ok = strings.Cut(name, "/")
	if !ok || host == "" || repo == "" {
		return "", "", "", fmt.Errorf("the reference %q has no registry host", ref)
	}
	return host, repo, digest, nil
}

// splitTagReference is the registry host, repository and tag of a
// host[:port]/repo:tag name.
func splitTagReference(ref string) (host, repo, tag string, err error) {
	host, rest, ok := strings.Cut(ref, "/")
	if !ok || host == "" || rest == "" {
		return "", "", "", fmt.Errorf("the reference %q has no registry host", ref)
	}
	repo, tag, ok = strings.Cut(rest, ":")
	if !ok || repo == "" || tag == "" {
		return "", "", "", fmt.Errorf("the reference %q has no tag", ref)
	}
	return host, repo, tag, nil
}

// head asks the registry for the manifest at /v2/<repo>/manifests/<ref>.
func (h *httpRegistry) head(ctx context.Context, host, repo, ref string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, h.scheme+"://"+host+"/v2/"+repo+"/manifests/"+ref, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestAccept)
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the registry at %s did not answer: %w", host, err)
	}
	resp.Body.Close()
	return resp, nil
}

func (h *httpRegistry) ResolveTag(ctx context.Context, tagReference string) (string, error) {
	host, repo, tag, err := splitTagReference(tagReference)
	if err != nil {
		return "", err
	}
	resp, err := h.head(ctx, host, repo, tag)
	if err != nil {
		return "", err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		d := resp.Header.Get("Docker-Content-Digest")
		if !digestRE.MatchString(d) {
			return "", fmt.Errorf("the registry at %s answered without a usable Docker-Content-Digest for %s", host, tagReference)
		}
		return d, nil
	case http.StatusNotFound:
		return "", ErrManifestNotFound
	default:
		return "", fmt.Errorf("the registry at %s answered %d, which says neither found nor not found", host, resp.StatusCode)
	}
}

// digestRE is a manifest digest as the registry reports it.
var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (h *httpRegistry) Exists(ctx context.Context, reference string) error {
	host, repo, digest, err := splitReference(reference)
	if err != nil {
		return err
	}
	resp, err := h.head(ctx, host, repo, digest)
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		// The registry echoes the digest of the manifest it served; a
		// different one means the request did not find this manifest. No
		// header is taken as a match.
		if got := resp.Header.Get("Docker-Content-Digest"); got != "" && got != digest {
			return fmt.Errorf("%w: it answered with %s", ErrManifestNotFound, got)
		}
		return nil
	case http.StatusNotFound:
		return ErrManifestNotFound
	default:
		return fmt.Errorf("the registry at %s answered %d, which says neither found nor not found", host, resp.StatusCode)
	}
}
