package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Instructions modes (-instructions).
const (
	InstrMissing   = "missing"   // default: set only when the project has none
	InstrOverwrite = "overwrite" // replace what the project has
	InstrSkip      = "skip"      // do not touch the instructions
)

// MaxInstructionBytes is the server's limit on a project's instructions
// (server/projectinstructions.go maxInstructionsBytes).
const MaxInstructionBytes = 32768

// instructionFiles are the root files read, in order.
var instructionFiles = []string{"CLAUDE.md", "AGENTS.md"}

// InstructionSource is the text to set and the files it came from.
type InstructionSource struct {
	Files []string
	Text  string
}

// ReadInstructions reads the root CLAUDE.md, then AGENTS.md. One file: its
// text. Both with the same text (often one is a symlink): one copy. Both
// differing: both, each under a heading naming its file. A blank or missing
// file counts as absent; a symlink that leaves dir is refused. It returns nil
// when there is nothing to set.
func ReadInstructions(dir string) (*InstructionSource, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	var names, texts []string
	for _, n := range instructionFiles {
		p, err := filepath.EvalSymlinks(filepath.Join(dir, n))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if rel, err := filepath.Rel(root, p); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("%s points outside the folder; it is not read as instructions", n)
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			continue
		}
		if st.Size() > 1<<20 {
			return nil, fmt.Errorf("%s is %d bytes, far over the %d byte instructions limit", n, st.Size(), MaxInstructionBytes)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		t := strings.TrimSpace(string(b))
		if t == "" {
			continue
		}
		names, texts = append(names, n), append(texts, t)
	}
	switch {
	case len(texts) == 0:
		return nil, nil
	case len(texts) == 1 || texts[0] == texts[1]:
		return &InstructionSource{Files: names[:1], Text: texts[0]}, nil
	}
	return &InstructionSource{Files: names, Text: "# " + names[0] + "\n\n" + texts[0] + "\n\n# " + names[1] + "\n\n" + texts[1]}, nil
}

// Check is nil when the server would accept the text.
func (s *InstructionSource) Check() error {
	if len(s.Text) > MaxInstructionBytes {
		return fmt.Errorf("the instructions from %s are %d bytes; the server's limit is %d. They were not set; shorten the file or set them in Project settings",
			strings.Join(s.Files, " and "), len(s.Text), MaxInstructionBytes)
	}
	if !utf8.ValidString(s.Text) || strings.ContainsRune(s.Text, 0) {
		return fmt.Errorf("the instructions from %s are not valid UTF-8 text (or hold a NUL byte); they were not set", strings.Join(s.Files, " and "))
	}
	return nil
}

// ErrNeedsManager names the role a refused instructions call needs.
var ErrNeedsManager = errors.New("setting a project's instructions needs Projects: Patch in the project, which the Organization Manager role (or above) holds; a project token, including Project Files Writer, cannot. Run with -cookie-file as an organization manager, or pass -instructions=skip and set them in Project settings")

func (a *API) instructionsPath(slug string) string {
	return "/api/v1/projects/" + url.PathEscape(slug) + "/instructions"
}

// GetInstructions is GET .../instructions: the current text.
func (a *API) GetInstructions(ctx context.Context, slug string) (string, error) {
	p := a.instructionsPath(slug)
	resp, err := a.send(ctx, func() (*http.Request, error) { return a.newReq(ctx, http.MethodGet, p, nil, nil) })
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden:
		return "", ErrNeedsManager
	default:
		return "", statusErr("GET", p, resp)
	}
	var out struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", err
	}
	return out.Body, nil
}

// SetInstructions is PUT .../instructions.
func (a *API) SetInstructions(ctx context.Context, slug, text string) error {
	p := a.instructionsPath(slug)
	body, _ := json.Marshal(map[string]string{"body": text})
	resp, err := a.send(ctx, func() (*http.Request, error) {
		r, err := a.newReq(ctx, http.MethodPut, p, nil, bytes.NewReader(body))
		if r != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		return r, err
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return nil
	case http.StatusForbidden:
		return ErrNeedsManager
	}
	return statusErr("PUT", p, resp)
}

// planInstructions reads and checks the source for the dry run and the real
// run. It returns nil, nil when the mode is skip or there is nothing to set.
func planInstructions(o Options) (*InstructionSource, error) {
	if o.Instructions == InstrSkip {
		return nil, nil
	}
	src, err := ReadInstructions(o.Dir)
	if err != nil || src == nil {
		return nil, err
	}
	return src, src.Check()
}

// applyInstructions sets the instructions per the mode and prints one line.
func applyInstructions(ctx context.Context, o Options, api *API, out io.Writer) error {
	src, err := planInstructions(o)
	if err != nil {
		return err
	}
	if src == nil {
		return nil
	}
	files := strings.Join(src.Files, " and ")
	if o.Instructions != InstrOverwrite {
		cur, err := api.GetInstructions(ctx, o.Slug)
		if err != nil {
			return err
		}
		if strings.TrimSpace(cur) != "" {
			fmt.Fprintf(out, "instructions: kept (the project has some; -instructions=overwrite replaces them)\n")
			return nil
		}
	}
	if err := api.SetInstructions(ctx, o.Slug, src.Text); err != nil {
		return err
	}
	fmt.Fprintf(out, "instructions: set from %s (%d bytes)\n", files, len(src.Text))
	return nil
}
