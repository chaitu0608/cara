package tools

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

var grepSpec = spec{
	name:        "grep",
	description: "Search file contents with a regular expression. Returns file:line:text. Skips .git, target and node_modules.",
	params:      `{"type":"object","properties":{"pattern":{"type":"string","description":"Regular expression"},"path":{"type":"string","description":"File or directory (default: workspace root)"},"glob":{"type":"string","description":"Only search files matching this glob, e.g. *.rs"}},"required":["pattern"]}`,
	run: func(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
		var a struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
			Glob    string `json:"glob"`
		}
		if err := decode(args, &a); err != nil {
			return "", err
		}
		p, err := env.resolve(a.Path)
		if err != nil {
			return "", err
		}
		name, argv := "grep", []string{"-rnE", "--exclude-dir=.git", "--exclude-dir=target", "--exclude-dir=node_modules"}
		if a.Glob != "" {
			argv = append(argv, "--include="+a.Glob)
		}
		if _, err := exec.LookPath("rg"); err == nil {
			name, argv = "rg", []string{"-n", "--no-heading", "--hidden", "--no-ignore", "-g", "!.git", "-g", "!target", "-g", "!node_modules"}
			if a.Glob != "" {
				argv = append(argv, "-g", a.Glob)
			}
		}
		out, status, err := env.exec(ctx, 30*time.Second, name, append(argv, "--", a.Pattern, p)...)
		out = strings.TrimRight(strings.ReplaceAll(out, env.Root+"/", ""), "\n")
		switch {
		case err != nil:
			return "", err
		case status == "exit 1":
			return "no matches", nil
		case status != "exit 0":
			return out + "\n[" + status + "]", errReported
		}
		return out, nil
	},
}
