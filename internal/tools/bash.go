package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var bashSpec = spec{
	name:        "bash",
	description: "Run a bash command in the workspace. stdin is closed (no prompts). Output (stdout+stderr) is truncated to its start and end. Start servers in the background with output redirected to a file.",
	params:      `{"type":"object","properties":{"command":{"type":"string","description":"The command to run"},"timeout_seconds":{"type":"integer","description":"Kill the command after this many seconds (default 120, max 1200). cargo builds need 900."}},"required":["command"]}`,
	run:         runBash,
}

func runBash(ctx context.Context, env *Env, args json.RawMessage) (string, error) {
	var a struct {
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", errors.New("command is empty")
	}
	timeout := env.DefaultTimeout
	if a.TimeoutSeconds > 0 {
		timeout = time.Duration(a.TimeoutSeconds) * time.Second
	}
	timeout = min(timeout, env.MaxTimeout)

	// Output goes to a file, not a pipe. A background server inherits stdout
	// and would hold a pipe open, so the command would never seem to finish.
	outFile, err := os.CreateTemp("", "cara-bash-*.out")
	if err != nil {
		return "", err
	}
	defer os.Remove(outFile.Name())
	defer outFile.Close()

	// Without pipefail, a successful tail can conceal a failed build.
	cmd := env.Sandbox.command("bash", "-o", "pipefail", "-c", a.Command)
	cmd.Dir = env.Root
	cmd.Env = commandEnv()
	cmd.Stdout = outFile
	cmd.Stderr = outFile
	// A process group of its own, so the command and its children can be
	// killed together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	status := env.wait(ctx, cmd, timeout)

	// A successful head can close its input early. Keep the exit code
	// because SIGPIPE cannot safely be inferred from the number alone.
	note := ""
	if status == "exit 141" {
		note = "[possible SIGPIPE: a reader such as head may have closed early]\n"
	}
	// Leave room for the status and the marker, so Call does not cut again.
	body, err := readHeadTail(outFile, max(env.MaxOutput-len(status)-len(note)-markerRoom, 0))
	if err != nil {
		return "", err
	}
	if status == "exit 0" && searchCommand.MatchString(a.Command) {
		body = shortSearchPaths(body)
	}
	if body == "" {
		body = "(no output)"
	}
	return strings.TrimSuffix(body, "\n") + "\n" + note + "[" + status + "]", nil
}

// tidy removes what costs tokens but tells the model nothing. It runs before
// output is cut to size, so that the space goes to content.
func tidy(s string) string {
	return backtrace.ReplaceAllStringFunc(colorCode.ReplaceAllString(s, ""), hideLibraryFrames)
}

// colorCode matches terminal styling, which some programs print even when
// NO_COLOR is set.
var colorCode = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// A Rust backtrace is a header followed directly by frames: a numbered symbol,
// then usually the place it is at. Places in the project are relative.
const backtraceHeader = "stack backtrace:\n"

var (
	stackFrame = regexp.MustCompile(` +\d+: .+\n(?: +at .+\n)?`)
	backtrace  = regexp.MustCompile(backtraceHeader + `(?:` + stackFrame.String() + `)+`)
)

func hideLibraryFrames(trace string) string {
	var own strings.Builder
	for _, frame := range stackFrame.FindAllString(trace, -1) {
		if strings.Contains(frame, " at ./") {
			own.WriteString(frame)
		}
	}
	if own.Len() == len(trace)-len(backtraceHeader) {
		return trace
	}
	return "stack backtrace (library frames hidden):\n" + own.String()
}

// A numbered grep often repeats the same long absolute directory on
// every line. Keep it once with an explicit legend. Never shorten the match.
var searchCommand = regexp.MustCompile(`(?:^|[;&|\n])\s*grep\s+`)
var searchLine = regexp.MustCompile("(?m)^/[^:\r\n]*/[^/:\r\n]+:[0-9]+:")

func shortSearchPaths(body string) string {
	const alias = "…/"
	if strings.Contains(body, alias) {
		return body
	}
	hits := searchLine.FindAllStringIndex(body, -1)
	if len(hits) < 3 {
		return body
	}
	base := body[hits[0][0]:hits[0][1]]
	base = base[:strings.LastIndexByte(base, '/')+1]
	for _, hit := range hits[1:] {
		for !strings.HasPrefix(body[hit[0]:hit[1]], base) {
			base = base[:strings.LastIndexByte(base[:len(base)-1], '/')+1]
		}
	}
	if len(base) < 32 {
		return body
	}
	var out strings.Builder
	fmt.Fprintf(&out, "[%s = %s]\n", alias, base)
	pos := 0
	for _, hit := range hits {
		out.WriteString(body[pos:hit[0]])
		out.WriteString(alias)
		pos = hit[0] + len(base)
	}
	out.WriteString(body[pos:])
	return out.String()
}

// wait waits for cmd, killing its process group on timeout or cancellation,
// and describes how it ended.
func (e *Env) wait(ctx context.Context, cmd *exec.Cmd, timeout time.Duration) string {
	group := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if groupAlive(group) {
			e.background = append(e.background, group)
		}
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return "error: " + err.Error()
		}
		return fmt.Sprintf("exit %d", cmd.ProcessState.ExitCode())
	case <-time.After(timeout):
		syscall.Kill(-group, syscall.SIGKILL)
		<-done
		return fmt.Sprintf("TIMED OUT after %s, process killed", timeout)
	case <-ctx.Done():
		syscall.Kill(-group, syscall.SIGKILL)
		<-done
		return "interrupted, process killed"
	}
}

func groupAlive(group int) bool { return syscall.Kill(-group, 0) == nil }

// Cleanup stops everything bash left running, such as a server. SIGTERM comes
// first so servers can shut down cleanly, then SIGKILL for whatever remains.
func (e *Env) Cleanup() {
	for _, group := range e.background {
		syscall.Kill(-group, syscall.SIGTERM)
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, group := range e.background {
		for groupAlive(group) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if groupAlive(group) {
			syscall.Kill(-group, syscall.SIGKILL)
		}
	}
	e.background = nil
}

// markerRoom covers cutMarker with any byte count, plus "\n[" and "]".
const markerRoom = 64

// maxTidied is the largest output that is read whole and tidied before it is cut.
const maxTidied = 1 << 20

// readHeadTail is truncate for a file: it never loads the middle of a huge one.
func readHeadTail(f *os.File, max int) (string, error) {
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	if size <= maxTidied {
		b, err := io.ReadAll(io.NewSectionReader(f, 0, size))
		return truncate(tidy(string(b)), max), err
	}
	head, tail := make([]byte, max/4), make([]byte, max-max/4)
	if _, err := f.ReadAt(head, 0); err != nil {
		return "", err
	}
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil && err != io.EOF {
		return "", err
	}
	out := string(head) + fmt.Sprintf(cutMarker, size-int64(max)) + string(tail)
	return tidy(strings.ToValidUTF8(out, "")), nil
}

// allowedEnv is an allowlist because credentials have too many names to filter
// out. HOME stays: cargo and rustup live there.
var allowedEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "TMPDIR": true,
	"LANG": true, "TZ": true, "CARGO_HOME": true, "RUSTUP_HOME": true, "RUSTUP_TOOLCHAIN": true,
}

// commandEnv is the environment of every command the model runs: the allowed
// variables, plus settings that turn off prompts, colors and Cargo's progress
// lines. Quiet Cargo still prints warnings, errors, failed tests and test counts.
func commandEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if allowedEnv[name] || strings.HasPrefix(name, "LC_") {
			env = append(env, kv)
		}
	}
	return append(env, "CI=1", "TERM=dumb", "NO_COLOR=1", "CARGO_TERM_COLOR=never", "CARGO_TERM_QUIET=true")
}
