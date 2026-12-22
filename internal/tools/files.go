package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const defaultReadLines = 400

var readSpec = spec{
	name:        "read",
	description: "Read a text file. Returns numbered lines. Use offset/limit for large files.",
	params:      `{"type":"object","properties":{"path":{"type":"string","description":"File path relative to the workspace"},"offset":{"type":"integer","description":"First line to return, 1-based (default 1)"},"limit":{"type":"integer","description":"Max lines to return (default 400)"}},"required":["path"]}`,
	run: func(_ context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Path   string `json:"path"`
			Offset int    `json:"offset"`
			Limit  int    `json:"limit"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		p, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		text, err := readText(p)
		if err != nil {
			return "", err
		}
		if text == "" {
			return "(empty file)", nil
		}
		lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		a.Offset = max(a.Offset, 1)
		if a.Limit < 1 {
			a.Limit = defaultReadLines
		}
		if a.Offset > len(lines) {
			return fmt.Sprintf("[file has %d lines]", len(lines)), nil
		}
		end := min(a.Offset-1+a.Limit, len(lines))
		var b strings.Builder
		for i := a.Offset - 1; i < end; i++ {
			line := fmt.Sprintf("%5d\t%s\n", i+1, lines[i])
			if b.Len() > 0 && b.Len()+len(line) > env.MaxOutput-markerRoom {
				end = i // stop at a whole line, so the next read can continue there
				break
			}
			b.WriteString(line)
		}
		if end < len(lines) {
			fmt.Fprintf(&b, "[showing lines %d-%d of %d; use offset to read more]\n", a.Offset, end, len(lines))
		}
		return b.String(), nil
	},
}

const maxReadFile = 10 << 20

// readText returns the contents of a text file. Anything else is refused: a
// named pipe would block forever, and binary data is useless to the model.
func readText(p string) (string, error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	if st.Size() > maxReadFile {
		return "", fmt.Errorf("%s has %d MB; use bash to look at a part of it", p, st.Size()>>20)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", fmt.Errorf("%s is a binary file", p)
	}
	return string(data), nil
}

var writeSpec = spec{
	name:        "write",
	description: "Create or overwrite a file with the given content. Creates parent directories.",
	params:      `{"type":"object","properties":{"path":{"type":"string","description":"File path relative to the workspace"},"content":{"type":"string","description":"Full file content"}},"required":["path","content"]}`,
	run: func(_ context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		p, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte(a.Content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(a.Content), env.rel(p)), nil
	},
}

var editSpec = spec{
	name:        "edit",
	description: "Replace one exact occurrence of old_text with new_text in a file. old_text must match exactly once, including whitespace.",
	params:      `{"type":"object","properties":{"path":{"type":"string","description":"File path relative to the workspace"},"old_text":{"type":"string","description":"Exact text to replace; must be unique in the file"},"new_text":{"type":"string","description":"Replacement text"}},"required":["path","old_text","new_text"]}`,
	run: func(_ context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Path    string `json:"path"`
			OldText string `json:"old_text"`
			NewText string `json:"new_text"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		if a.OldText == "" {
			return "", errors.New("old_text is empty; use write to create a file")
		}
		p, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		s, err := readText(p)
		if err != nil {
			return "", err
		}
		switch n := strings.Count(s, a.OldText); n {
		case 0:
			return "", fmt.Errorf("old_text not found in %s; read the file again, whitespace must match exactly", env.rel(p))
		case 1:
		default:
			return "", fmt.Errorf("old_text occurs %d times in %s; include more surrounding lines to make it unique", n, env.rel(p))
		}
		s = strings.Replace(s, a.OldText, a.NewText, 1)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("edited %s", env.rel(p)), nil
	},
}

// skipDirs are not searched by find: their contents are huge and generated.
var skipDirs = map[string]bool{".git": true, "target": true, "node_modules": true}

const maxListed = 200

var findSpec = spec{
	name:        "find",
	description: "Find files whose name matches a glob pattern (e.g. *.rs). Skips .git, target and node_modules.",
	params:      `{"type":"object","properties":{"pattern":{"type":"string","description":"Glob matched against the file name"},"path":{"type":"string","description":"Directory to search (default: workspace root)"}},"required":["pattern"]}`,
	run: func(_ context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		if _, err := filepath.Match(a.Pattern, ""); err != nil {
			return "", fmt.Errorf("bad pattern: %v", err)
		}
		root, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		var out []string
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == root {
					return err
				}
				return nil // skip what cannot be read
			}
			if d.IsDir() && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			if ok, _ := filepath.Match(a.Pattern, d.Name()); ok {
				if len(out) == maxListed {
					out = append(out, "[more files omitted; narrow the pattern or path]")
					return fs.SkipAll
				}
				out = append(out, env.rel(p))
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if len(out) == 0 {
			return "no matches", nil
		}
		return strings.Join(out, "\n"), nil
	},
}

var lsSpec = spec{
	name:        "ls",
	description: "List a directory. Directories end with /.",
	params:      `{"type":"object","properties":{"path":{"type":"string","description":"Directory (default: workspace root)"}}}`,
	run: func(_ context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Path string `json:"path"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		p, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return "", err
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			n := e.Name()
			if e.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
		if len(names) == 0 {
			return "(empty)", nil
		}
		return strings.Join(names, "\n"), nil
	},
}
