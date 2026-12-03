// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"strings"
	"testing"
)

// TestCheckCatalogImage (IMM-2482): only the prefix, one lowercase name
// component and an @sha256: digest of 64 lowercase hex digits.
func TestCheckCatalogImage(t *testing.T) {
	const prefix = "192.168.77.10:30500/huddle-go-harness-"
	digest := "@sha256:" + strings.Repeat("0a", 32)
	for _, ok := range []string{prefix + "python" + digest, prefix + "py.thon-3_x" + digest, prefix + "claude" + digest} {
		if err := CheckCatalogImage(prefix, ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for name, img := range map[string]string{
		"a tag":            prefix + "python:3",
		"tag and digest":   prefix + "python:3" + digest,
		"no name":          prefix + digest,
		"a subpath":        prefix + "a/b" + digest,
		"upper name":       prefix + "Python" + digest,
		"upper digest":     prefix + "python@sha256:" + strings.Repeat("0A", 32),
		"short digest":     prefix + "python" + digest[:len(digest)-1],
		"long digest":      prefix + "python" + digest + "0",
		"other algorithm":  prefix + "python@sha512:" + strings.Repeat("0a", 32),
		"leading dash":     prefix + "-python" + digest,
		"double separator": prefix + "py--thon" + digest,
		"not under prefix": "docker.io/python" + digest,
		"a bare name":      "python" + digest,
		"prefix's parent":  "192.168.77.10:30500/huddle-go-harnes" + digest,
		"trailing newline": prefix + "python" + digest + "\n",
		"too long":         prefix + strings.Repeat("a", MaxCatalogImageLen) + digest,
	} {
		if err := CheckCatalogImage(prefix, img); err == nil {
			t.Errorf("%s (%q) accepted", name, img)
		}
	}
	if err := CheckImagePrefix(""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("an empty prefix: %v, want it called empty", err)
	}
	for _, bad := range []string{"", "no-slash", "host/", "/path", "host/a:b", "host/a@b", "host /a", strings.Repeat("a", 120) + "/" + strings.Repeat("b", 10)} {
		if err := CheckImagePrefix(bad); err == nil {
			t.Errorf("prefix %q accepted", bad)
		}
		if err := CheckCatalogImage(bad, bad+"python"+digest); err == nil {
			t.Errorf("an image under the bad prefix %q accepted", bad)
		}
	}
}
