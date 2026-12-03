// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// A catalog image (IMM-2482) is a harness image the global Admin added to
// the image catalog: the allowed registry path prefix
// (HUDDLE_RUNTIME_KUBERNETES_IMAGE_PREFIX, e.g.
// 192.168.77.10:30500/huddle-go-harness-), then one repository name
// component, then a digest. Never a tag: a tag can be pushed over, a digest
// cannot. The API checks it when the image is added, the Kubernetes driver
// at every launch, and the agents admission policy
// (deploy/*/agents-policy.yaml, variables.prefix) again, with the same
// rule.

// catalogRest is what may follow the prefix: a lowercase repository name
// component (no further path, so nothing can reach outside the prefix's
// repositories) and @sha256: with 64 lowercase hex digits.
var catalogRest = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*@sha256:[a-f0-9]{64}$`)

// MaxCatalogImageLen is the longest reference a catalog image may have.
const MaxCatalogImageLen = 255

// CheckImagePrefix is why prefix cannot be the allowed registry path
// prefix, or nil: it names a registry host and a path (it has a /), holds
// no whitespace, @ or tag colon after the host, and is not longer than 128.
func CheckImagePrefix(prefix string) error {
	switch {
	case prefix == "":
		return errors.New("the image prefix is empty")
	case len(prefix) > 128:
		return errors.New("the image prefix is longer than 128")
	case strings.ContainsAny(prefix, "@ \t\r\n"):
		return fmt.Errorf("the image prefix %q holds whitespace or @", prefix)
	}
	// No "/" leaves path empty.
	host, path, _ := strings.Cut(prefix, "/")
	if host == "" || path == "" || strings.Contains(path, ":") {
		return fmt.Errorf("the image prefix %q is not a registry host and a path", prefix)
	}
	return nil
}

// CheckCatalogImage is why image is not a catalog image under prefix, or
// nil. A prefix that CheckImagePrefix refuses allows no image.
func CheckCatalogImage(prefix, image string) error {
	if err := CheckImagePrefix(prefix); err != nil {
		return err
	}
	if len(image) > MaxCatalogImageLen {
		return fmt.Errorf("the image reference is longer than %d", MaxCatalogImageLen)
	}
	rest, ok := strings.CutPrefix(image, prefix)
	if !ok {
		return fmt.Errorf("the image %q is not under %s", image, prefix)
	}
	if !catalogRest.MatchString(rest) {
		return fmt.Errorf("the image %q is not %s<name>@sha256:<64 hex digits>", image, prefix)
	}
	return nil
}
