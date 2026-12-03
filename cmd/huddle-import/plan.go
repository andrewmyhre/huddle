package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Item is one thing to create in the project.
type Item struct {
	Rel    string // slash-separated path inside the project
	Abs    string
	Dir    bool
	Size   int64
	Skip   string // non-empty: not copied, and why
	Large  bool   // over the upload cap (also has Skip set)
	Review string // non-empty: copied, but look at it first
}

var slugRE = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify turns a folder name into a project slug (a DNS label starting with
// a letter), or "" when nothing usable is left.
func Slugify(name string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	s = strings.TrimLeft(s, "0123456789-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	if !slugRE.MatchString(s) {
		return ""
	}
	return s
}

// Walk lists the folder: every directory and regular file, sorted, with the
// ones not copied marked Skip. Ignored directories are listed once and not
// descended into. Symlinks and special files are skipped, never followed.
func Walk(root string, extra []string) ([]Item, error) {
	var items []Item
	gi := newGitignores(root)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		it := Item{Rel: rel, Abs: p, Dir: d.IsDir()}
		r := IgnoreReason(rel, d.IsDir(), extra)
		if r == "" {
			r = gi.Reason(rel, d.IsDir())
		}
		if r != "" {
			it.Skip = r
			items = append(items, it)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case d.IsDir():
		case d.Type()&fs.ModeSymlink != 0:
			it.Skip = "symlink"
		case !d.Type().IsRegular():
			it.Skip = "not a regular file"
		default:
			info, err := d.Info()
			if err != nil {
				return err
			}
			it.Size = info.Size()
			it.Review = ReviewReason(rel)
			if it.Size > MaxUploadBytes {
				it.Skip = fmt.Sprintf("over the %d MiB upload cap", MaxUploadBytes>>20)
				it.Large = true
			}
		}
		items = append(items, it)
		return nil
	})
	sort.Slice(items, func(i, j int) bool { return items[i].Rel < items[j].Rel })
	return items, err
}

// Summary counts a plan.
type Summary struct {
	Dirs, Files, Skipped, Large int
	Bytes                       int64
}

func Summarize(items []Item) Summary {
	var s Summary
	for _, it := range items {
		switch {
		case it.Large:
			s.Large++
			s.Skipped++
		case it.Skip != "":
			s.Skipped++
		case it.Dir:
			s.Dirs++
		default:
			s.Files++
			s.Bytes += it.Size
		}
	}
	return s
}

func checkRoot(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}
