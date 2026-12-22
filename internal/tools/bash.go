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
	"slices"
	"strings"
	"syscall"
	"time"
)

var bashSpec = spec{
	name:        "bash",
	description: "Run a bash command in the workspace. stdin is closed (no prompts). Output (stdout+stderr) is truncated to its start and end. Start servers in the background with output redirected to a file.",
	params:      `{"type":"object","properties":{"command":{"type":"string","description":"The command to run"},"timeout_seconds":{"type":"integer","description":"Kill the command after this many seconds (default 120, max 1200). Slow builds need 900."}},"required":["command"]}`,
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

	// Without pipefail, a successful tail can conceal a failed build.
	body, status, err := env.exec(ctx, timeout, "bash", "-o", "pipefail", "-c", a.Command)
	if err != nil {
		return "", err
	}
	// A successful head can close its input early. Keep the exit code
	// because SIGPIPE cannot safely be inferred from the number alone.
	note := ""
	if status == "exit 141" {
		note = "[possible SIGPIPE: a reader such as head may have closed early]\n"
	}
	if status == "exit 0" && searchCommand.MatchString(a.Command) {
		body = shortSearchPaths(body)
	}
	if body == "" {
		body = "(no output)"
	}
	out := strings.TrimSuffix(body, "\n") + "\n" + note + "[" + status + "]"
	if status != "exit 0" {
		return out, errReported
	}
	return out, nil
}

// exec runs a program in the workspace. It returns the start and the end of the
// combined output, and how the program ended: "exit N" or what killed it.
func (e *Env) exec(ctx context.Context, timeout time.Duration, name string, args ...string) (output, status string, err error) {
	// Output goes to a file, not a pipe. A background server inherits stdout
	// and would hold a pipe open, so the command would never seem to finish.
	outFile, err := os.CreateTemp("", "cara-*.out")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(outFile.Name())
	defer outFile.Close()

	cmd := e.Sandbox.command(name, args...)
	cmd.Dir = e.Root
	cmd.Env = commandEnv()
	// A quiet Cargo leaves the output to warnings and errors, but it would also
	// reduce each test to a dot, and the names show which tests really ran.
	if !strings.Contains(strings.Join(args, " "), "cargo test") {
		cmd.Env = append(cmd.Env, "CARGO_TERM_QUIET=true")
	}
	cmd.Stdout = outFile
	cmd.Stderr = outFile
	// A process group of its own, so the command and its children can be
	// killed together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	status = e.wait(ctx, cmd, outFile, timeout)
	// Leave room for the status and the marker, so Call does not cut again.
	output, err = e.readHeadTail(outFile, max(e.MaxOutput-statusRoom-markerRoom, 0))
	return output, status, err
}

// tidy removes what costs tokens but tells the model nothing. It runs before
// output is cut to size, so that the space goes to content.
func tidy(s string) string {
	s = crateLine.ReplaceAllString(colorCode.ReplaceAllString(s, ""), "")
	return backtrace.ReplaceAllStringFunc(s, hideLibraryFrames)
}

// colorCode matches terminal styling, which some programs print even when
// NO_COLOR is set.
var colorCode = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// crateLine matches Cargo's note that it fetches or builds one crate.
var crateLine = regexp.MustCompile(`(?m)^ +(?:Compiling|Checking|Downloading|Downloaded) \S+ v\d.*\n`)

// A Rust backtrace is a header followed directly by frames: a numbered symbol,
// then usually the place it is at.
const backtraceHeader = "stack backtrace:\n"

var (
	stackFrame = regexp.MustCompile(` +\d+: .+\n(?: +at .+\n)?`)
	backtrace  = regexp.MustCompile(backtraceHeader + `(?:` + stackFrame.String() + `)+`)
	libraryAt  = regexp.MustCompile(` at (?:/rustc/|\S*/\.cargo/|\S*/\.rustup/)`)
)

func hideLibraryFrames(trace string) string {
	var own strings.Builder
	for _, frame := range stackFrame.FindAllString(trace, -1) {
		if strings.Contains(frame, " at ") && !libraryAt.MatchString(frame) {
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

// maxSpool is the most output a command may write before it is stopped, so that
// a runaway one cannot fill the disk.
const maxSpool = 100 << 20

// wait waits for cmd, killing its process group on timeout, cancellation or
// runaway output, and describes how it ended.
func (e *Env) wait(ctx context.Context, cmd *exec.Cmd, out *os.File, timeout time.Duration) string {
	group := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := func(why string) string {
		syscall.Kill(-group, syscall.SIGKILL)
		<-done
		return why + ", process killed"
	}

	deadline := time.After(timeout)
	size := time.NewTicker(100 * time.Millisecond)
	defer size.Stop()
	for {
		select {
		case err := <-done:
			// Group IDs are reused, so forget those that ended: Cleanup must
			// never signal a stranger.
			e.background = slices.DeleteFunc(append(e.background, group), func(g int) bool { return !groupAlive(g) })
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				return "error: " + err.Error()
			}
			if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				return "killed by signal: " + ws.Signal().String()
			}
			return fmt.Sprintf("exit %d", cmd.ProcessState.ExitCode())
		case <-deadline:
			return kill(fmt.Sprintf("TIMED OUT after %s", timeout))
		case <-ctx.Done():
			return kill("interrupted")
		case <-size.C:
			if st, err := out.Stat(); err == nil && st.Size() > maxSpool {
				return kill(fmt.Sprintf("more than %d MB of output", maxSpool>>20))
			}
		}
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

const (
	markerRoom = 64  // covers cutMarker with any byte count, plus "\n[" and "]"
	statusRoom = 100 // covers any status and the SIGPIPE note
)

// maxTidied is the largest output that is read whole and tidied before it is cut.
const maxTidied = 1 << 20

// readHeadTail is truncate for a file: it never loads the middle of a huge one.
func (e *Env) readHeadTail(f *os.File, max int) (string, error) {
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	if size <= maxTidied {
		b, err := io.ReadAll(io.NewSectionReader(f, 0, size))
		return truncate(e.redact(tidy(string(b))), max), err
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
// variables, plus settings that turn off prompts and colors.
func commandEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if allowedEnv[name] || strings.HasPrefix(name, "LC_") {
			env = append(env, kv)
		}
	}
	return append(env, "CI=1", "TERM=dumb", "NO_COLOR=1", "CARGO_TERM_COLOR=never")
}
