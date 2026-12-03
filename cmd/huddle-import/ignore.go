package main

import (
	"path"
	"strings"
)

// MaxUploadBytes is the API's upload cap (POST /files/content: "at most
// 26214400"). A file over it is refused here, before a byte is sent.
const MaxUploadBytes = 25 << 20

// ignoredDirs are directory names (any depth) that are never walked: version
// control, dependency and build output, caches and per-user tool state.
var ignoredDirs = map[string]bool{
	".git": true, "node_modules": true, ".cache": true, ".local": true,
	".kube": true, "tmp": true, "__pycache__": true, ".venv": true,
	"venv": true, ".npm": true, ".pnpm-store": true, ".ssh": true,
	".gnupg": true, ".aws": true, ".docker": true, "secrets": true,
	".secrets": true, ".config": true, ".state": true,
}

// ignoredNames are exact file names (case-insensitive) that are never sent.
var ignoredNames = map[string]bool{
	"config.env": true, ".netrc": true, ".npmrc": true, ".pypirc": true,
	"kubeconfig": true, "admin.conf": true, "id_rsa": true, "id_dsa": true,
	"id_ecdsa": true, "id_ed25519": true, ".htpasswd": true,
	".dockercfg": true, ".git-credentials": true, ".pgpass": true,
	"settings.local.json": true,
}

// ignoredSuffixes end a file name (case-insensitive).
var ignoredSuffixes = []string{
	".env", ".pem", ".key", ".p12", ".pfx", ".kdbx", ".jks", ".keystore",
	".gpg", ".asc", ".pyc", ".tfvars",
}

// ignoredWords, found anywhere in a file name (case-insensitive), mark it as
// credential-like. This over-matches on purpose (tokenizer.py is skipped); a
// skipped file is listed in the report with its reason, a leaked one is not
// recoverable.
var ignoredWords = []string{
	"secret", "credential", "password", "passwd", "apikey", "api_key",
	"api-key", "private_key", "private-key", "token", "cookie", ".tfstate",
}

// IgnoreReason says why rel (slash-separated, relative to the project root)
// is not copied, or "" when it is. isDir tells whether rel is a directory.
// Every path segment is checked, so a file under an ignored directory is
// ignored even if the caller walks into it.
func IgnoreReason(rel string, isDir bool, extra []string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		if (!last || isDir) && ignoredDirs[strings.ToLower(s)] {
			return "ignored directory " + s
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	// Names are checked on directories too: credentials/prod.yaml is
	// caught by its directory, not only by a file rule.
	if !isDir && ignoredNames[base] {
		return "credential file name " + base
	}
	if strings.HasPrefix(base, ".env") || strings.HasPrefix(base, "kubeconfig") {
		return "credential-like name " + base
	}
	for _, suf := range ignoredSuffixes {
		if strings.HasSuffix(base, suf) {
			return "credential file type " + suf
		}
	}
	for _, w := range ignoredWords {
		if strings.Contains(base, w) {
			return "credential-like name (" + w + ")"
		}
	}
	// Credential words in a parent directory name also reach the files
	// under it (the walk does not descend, but callers may ask directly).
	for _, sg := range segs[:len(segs)-1] {
		l := strings.ToLower(sg)
		for _, w := range ignoredWords {
			if strings.Contains(l, w) {
				return "credential-like directory " + sg
			}
		}
	}
	lrel := strings.ToLower(rel)
	for _, g := range extra {
		lg := strings.ToLower(g)
		if ok, _ := path.Match(lg, lrel); ok {
			return "-ignore " + g
		}
		if ok, _ := path.Match(lg, base); ok {
			return "-ignore " + g
		}
	}
	return ""
}

// ReviewReason marks a file that is copied but that the owner should look at
// first: a journal or log may hold more than its name says.
func ReviewReason(rel string) string {
	if strings.HasSuffix(strings.ToLower(rel), ".jsonl") {
		return "journal file; may hold data you did not mean to copy"
	}
	return ""
}
