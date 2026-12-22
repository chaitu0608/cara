// Package tools implements the agent's tools: read, write, edit, bash, grep,
// find, ls and web_search. All of them work inside one workspace directory.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chaitu0608/cara/internal/llm"
)

// Env is the setting the tools run in.
type Env struct {
	Root           string        // absolute workspace path, symlinks resolved
	MaxOutput      int           // bytes of one tool result returned to the model
	DefaultTimeout time.Duration // bash timeout when the model gives none
	MaxTimeout     time.Duration // upper bound on any bash timeout
	Sandbox        *Sandbox      // nil: commands run unconfined
	SearchURL      string        // web_search backend

	// Redact removes secrets from what tools return. nil removes nothing.
	Redact func(string) string

	background []int // process groups still running after their command returned
}

// NewEnv returns an Env for workspace with the default limits.
func NewEnv(workspace string) (*Env, error) {
	root, err := realPath(workspace)
	if err != nil {
		return nil, fmt.Errorf("workspace: %w", err)
	}
	return &Env{
		Root:           root,
		MaxOutput:      8000,
		DefaultTimeout: 2 * time.Minute,
		MaxTimeout:     20 * time.Minute,
		SearchURL:      exaURL,
	}, nil
}

// spec is one tool: its definition for the model and its implementation.
type spec struct {
	name        string
	description string
	params      string // JSON Schema, written out so its bytes never change
	run         func(ctx context.Context, env *Env, args json.RawMessage) (string, error)
}

// Result is the outcome of one tool call.
type Result struct {
	Text   string // what the model sees
	Failed bool
}

// errReported is returned by a tool that failed and whose output says why.
var errReported = errors.New("failed")

// specs is in the order the model sees. The definitions are part of the cached
// prompt prefix, so the order must not change during a run.
var specs = []spec{readSpec, writeSpec, editSpec, bashSpec, grepSpec, findSpec, lsSpec, webSearchSpec}

// Definitions returns the tool definitions in their fixed order.
func Definitions() []llm.Tool {
	defs := make([]llm.Tool, len(specs))
	for i, s := range specs {
		defs[i] = llm.Tool{Type: "function", Function: llm.ToolFunction{
			Name: s.name, Description: s.description, Parameters: json.RawMessage(s.params),
		}}
	}
	return defs
}

// Call runs one tool. A failure is explained in the text, so that the model can
// read it and react.
func (e *Env) Call(ctx context.Context, name, args string) Result {
	for _, s := range specs {
		if s.name != name {
			continue
		}
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		err := s.checkRequired(args)
		out := ""
		if err == nil {
			out, err = s.run(ctx, e, json.RawMessage(args))
		}
		if err != nil && err != errReported {
			out = "ERROR: " + err.Error()
		}
		return Result{Text: truncate(e.redact(out), e.MaxOutput), Failed: err != nil}
	}
	return Result{Text: fmt.Sprintf("ERROR: unknown tool %q", name), Failed: true}
}

// redact must run before output is cut, or a part of a secret could stay.
func (e *Env) redact(s string) string {
	if e.Redact == nil {
		return s
	}
	return e.Redact(s)
}

// checkRequired rejects a call that leaves out a required argument. Decoding
// alone would turn it into an empty string, and write would empty the file.
func (s spec) checkRequired(args string) error {
	var schema struct{ Required []string }
	if err := json.Unmarshal([]byte(s.params), &schema); err != nil {
		return err
	}
	var given map[string]*json.RawMessage // nil for null
	if err := decode(json.RawMessage(args), &given); err != nil {
		return err
	}
	for _, name := range schema.Required {
		if given[name] == nil {
			return fmt.Errorf("argument %q is missing", name)
		}
	}
	return nil
}

// resolve maps a path from the model to a real path inside the workspace.
// Symlinks are followed before the check, so a link that points outside the
// workspace cannot be used to read or write there.
//
// This confines the file tools only. Sandbox is what confines bash.
func (e *Env) resolve(p string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(e.Root, p)
	}
	real, err := realPath(p)
	if err != nil {
		return "", err
	}
	if !within(real, e.Root) {
		return "", fmt.Errorf("path %q is outside the workspace", p)
	}
	return real, nil
}

// rel shows a workspace path the way the model refers to it.
func (e *Env) rel(p string) string {
	if r, err := filepath.Rel(e.Root, p); err == nil {
		return r
	}
	return p
}

// realPath makes p absolute and resolves its symlinks. Parts that do not exist
// yet (a file about to be written) are kept as they are.
func realPath(p string) (string, error) {
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	missing := ""
	for cur := p; ; cur = filepath.Dir(cur) {
		if _, err := os.Lstat(cur); err == nil {
			real, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err // for example a dangling symlink
			}
			return filepath.Join(real, missing), nil
		}
		if filepath.Dir(cur) == cur {
			return p, nil
		}
		missing = filepath.Join(filepath.Base(cur), missing)
	}
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// truncate keeps the start and the end of long output. Build tools print the
// useful error last, so the end gets three quarters of the space.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	head := max / 4
	tail := max - head
	out := s[:head] + fmt.Sprintf(cutMarker, len(s)-max) + s[len(s)-tail:]
	return strings.ToValidUTF8(out, "")
}

const cutMarker = "\n... [%d bytes truncated] ...\n"

func decode(args json.RawMessage, v any) error {
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments JSON: %w", err)
	}
	return nil
}
