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
	description: "Search file contents with a regular expression. Returns file:line:text. Skips .git and target.",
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
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		var cmd *exec.Cmd
		if _, err := exec.LookPath("rg"); err == nil {
			argv := []string{"-n", "--no-heading", "--color", "never", "-g", "!target", "-g", "!.git"}
			if a.Glob != "" {
				argv = append(argv, "-g", a.Glob)
			}
			cmd = exec.CommandContext(ctx, "rg", append(argv, "--", a.Pattern, p)...)
		} else {
			argv := []string{"-rnE", "--exclude-dir=target", "--exclude-dir=.git"}
			if a.Glob != "" {
				argv = append(argv, "--include="+a.Glob)
			}
			cmd = exec.CommandContext(ctx, "grep", append(argv, "--", a.Pattern, p)...)
		}
		cmd.Env = commandEnv()
		out, _ := cmd.CombinedOutput() // exit 1 means "no matches"; other errors are in the output
		s := strings.ReplaceAll(string(out), env.Root+"/", "")
		if strings.TrimSpace(s) == "" {
			return "no matches", nil
		}
		lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
		if len(lines) > maxListed {
			lines = append(lines[:maxListed], "[more matches omitted; narrow the pattern or path]")
		}
		return strings.Join(lines, "\n"), nil
	},
}
