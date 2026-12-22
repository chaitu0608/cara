package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func newEnv(t *testing.T) *Env {
	t.Helper()
	env, err := NewEnv(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env.MaxOutput, env.DefaultTimeout, env.MaxTimeout = 4000, 5*time.Second, 10*time.Second
	t.Cleanup(env.Cleanup)
	return env
}

func TestWriteReadEdit(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	if out := env.Call(ctx, "write", `{"path":"a/b.txt","content":"one\ntwo\ntwo\n"}`); !strings.HasPrefix(out, "wrote") {
		t.Fatal(out)
	}
	if out := env.Call(ctx, "read", `{"path":"a/b.txt"}`); !strings.Contains(out, "    2\ttwo") {
		t.Fatal(out)
	}
	if out := env.Call(ctx, "edit", `{"path":"a/b.txt","old_text":"two","new_text":"x"}`); !strings.Contains(out, "occurs 2 times") {
		t.Fatal("ambiguous edit should fail:", out)
	}
	if out := env.Call(ctx, "edit", `{"path":"a/b.txt","old_text":"nope","new_text":"x"}`); !strings.Contains(out, "not found") {
		t.Fatal(out)
	}
	if out := env.Call(ctx, "edit", `{"path":"a/b.txt","old_text":"one\n","new_text":"1\n"}`); !strings.HasPrefix(out, "edited") {
		t.Fatal(out)
	}
	data, _ := os.ReadFile(filepath.Join(env.Root, "a/b.txt"))
	if string(data) != "1\ntwo\ntwo\n" {
		t.Fatalf("got %q", data)
	}
}

func TestPathsStayInWorkspace(t *testing.T) {
	env := newEnv(t)
	for _, p := range []string{"../x", "/etc/passwd", "a/../../x"} {
		out := env.Call(context.Background(), "read", `{"path":"`+p+`"}`)
		if !strings.Contains(out, "outside the workspace") {
			t.Errorf("%s: %s", p, out)
		}
	}
}

func TestBashExitCodeAndTimeout(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	if out := env.Call(ctx, "bash", `{"command":"echo hi; exit 3"}`); !strings.Contains(out, "hi") || !strings.HasSuffix(out, "[exit 3]") {
		t.Fatal(out)
	}
	start := time.Now()
	out := env.Call(ctx, "bash", `{"command":"sleep 30","timeout_seconds":1}`)
	if !strings.Contains(out, "TIMED OUT") || time.Since(start) > 5*time.Second {
		t.Fatal(out)
	}
}

func TestBashBackgroundProcessDoesNotHang(t *testing.T) {
	env := newEnv(t)
	start := time.Now()
	out := env.Call(context.Background(), "bash", `{"command":"nohup sleep 30 > /dev/null 2>&1 & echo started"}`)
	if !strings.Contains(out, "started") || time.Since(start) > 3*time.Second {
		t.Fatal(out, time.Since(start))
	}
}

// `a && b > log &` backgrounds a subshell that keeps the original stdout
// open while b runs. The tool must still return as soon as bash exits.
func TestBashBackgroundedListDoesNotHold(t *testing.T) {
	env := newEnv(t)
	os.Mkdir(filepath.Join(env.Root, "app"), 0o755)
	start := time.Now()
	out := env.Call(context.Background(), "bash", `{"command":"cd app && nohup sleep 30 > server.log 2>&1 &\necho started"}`)
	if !strings.Contains(out, "started") || !strings.HasSuffix(out, "[exit 0]") || time.Since(start) > 2*time.Second {
		t.Fatal(out, time.Since(start))
	}
}

func TestBashCapsHugeOutput(t *testing.T) {
	env := newEnv(t)
	out := env.Call(context.Background(), "bash", `{"command":"echo FIRST; yes x | head -c 20000000; echo; echo LAST"}`)
	if !strings.Contains(out, "FIRST") || !strings.Contains(out, "LAST") || len(out) > 5000 {
		t.Fatal(len(out), out[:100])
	}
}

// Some programs, such as servers with a colored log, ignore NO_COLOR.
func TestBashRemovesColorCodes(t *testing.T) {
	env := newEnv(t)
	out := env.Call(context.Background(), "bash", `{"command":"printf '\\033[2m12:00\\033[0m \\033[1;31mERROR\\033[0m app: port 5150 in use [E98]\\n'; exit 1"}`)
	if want := "12:00 ERROR app: port 5150 in use [E98]\n[exit 1]"; out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// Cargo must not spend output on progress, but everything needed to judge and
// fix a build has to survive.
func TestCargoReportsResultsWithoutProgress(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo is not installed")
	}
	env := newEnv(t)
	env.DefaultTimeout, env.MaxTimeout = time.Minute, time.Minute
	ctx := context.Background()
	env.Call(ctx, "write", `{"path":"Cargo.toml","content":"[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"}`)
	env.Call(ctx, "write", `{"path":"tests/sum.rs","content":"#[test]\nfn adds() { assert_eq!(demo::add(1, 2), 3); }\n#[test]\nfn adds_zero() { assert_eq!(demo::add(1, 0), 1); }\n"}`)

	for _, tt := range []struct {
		name, body, command string
		want                []string
	}{
		{"compile error", `\"three\"`, "cargo test", []string{"error[E0308]: mismatched types", "src/lib.rs:1:", "expected `i32`", "could not compile `demo`", "[exit 101]"}},
		{"failing test", "a - b", "cargo test", []string{"adds", "tests/sum.rs:2:", "left: -1", "right: 3", "1 passed; 1 failed", "[exit 101]"}},
		{"warning", "let unused = 1; a + b", "cargo build", []string{"warning: unused variable: `unused`", "src/lib.rs:1:", "[exit 0]"}},
		{"passing tests", "a + b", "cargo test", []string{"test result: ok. 2 passed; 0 failed", "[exit 0]"}},
		{"details on request", "a + b", "cargo test -v", []string{"Running", "test adds ... ok"}},
	} {
		env.Call(ctx, "write", `{"path":"src/lib.rs","content":"pub fn add(a: i32, b: i32) -> i32 { `+tt.body+` }\n"}`)
		out := env.Call(ctx, "bash", `{"command":"`+tt.command+`"}`)
		for _, want := range tt.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in:\n%s", tt.name, want, out)
			}
		}
		if !strings.Contains(tt.command, "-v") && (strings.Contains(out, "Compiling") || strings.Contains(out, "Finished")) {
			t.Errorf("%s: progress in:\n%s", tt.name, out)
		}
	}
}

func TestTruncateKeepsHeadAndTail(t *testing.T) {
	s := strings.Repeat("a", 1000) + "END"
	out := truncate(s, 100)
	if !strings.HasPrefix(out, "aaa") || !strings.HasSuffix(out, "END") || len(out) > 200 {
		t.Fatal(out)
	}
}

// A cut can fall inside a multi-byte character. JSON would replace the broken
// half, so the model would see text that was never there.
func TestTruncationKeepsTextValid(t *testing.T) {
	env := newEnv(t)
	os.WriteFile(filepath.Join(env.Root, "long.txt"), []byte("x"+strings.Repeat("\u20ac", 5000)), 0o600)
	for tool, args := range map[string]string{"read": `{"path":"long.txt"}`, "bash": `{"command":"cat long.txt"}`} {
		for cut := 0; cut < 12; cut++ { // move the cuts through every byte of a character
			env.MaxOutput = 4000 + cut
			out := env.Call(context.Background(), tool, args)
			if !utf8.ValidString(out) || !strings.Contains(out, "bytes truncated") {
				t.Fatalf("%s, cap %d: invalid or not truncated", tool, env.MaxOutput)
			}
		}
	}
}

// The number in the truncation marker must be the bytes really removed.
// Output used to be cut twice (by bash, then by the registry), and the
// second cut replaced the first marker with its own tiny count.
func TestBashReportsRealTruncatedBytes(t *testing.T) {
	env := newEnv(t)
	marker := regexp.MustCompile(`\n\.\.\. \[(\d+) bytes truncated\] \.\.\.\n`)
	for _, size := range []int{env.MaxOutput - 5, env.MaxOutput, env.MaxOutput + 1, 100000} {
		out := env.Call(context.Background(), "bash", fmt.Sprintf(`{"command":"head -c %d /dev/zero | tr '\\0' x"}`, size))
		if len(out) > env.MaxOutput {
			t.Errorf("size %d: result is %d bytes, cap %d", size, len(out), env.MaxOutput)
		}
		if !strings.HasSuffix(out, "x\n[exit 0]") {
			t.Errorf("size %d: end or status lost: %q", size, out[len(out)-20:])
		}
		m := marker.FindAllStringSubmatch(out, -1)
		if len(m) != 1 {
			t.Errorf("size %d: %d truncation markers, want 1", size, len(m))
			continue
		}
		cut, _ := strconv.Atoi(m[0][1])
		kept := strings.Count(strings.TrimSuffix(marker.ReplaceAllString(out, ""), "[exit 0]"), "x")
		if kept+cut != size {
			t.Errorf("size %d: kept %d + reported cut %d = %d", size, kept, cut, kept+cut)
		}
	}
}

func TestDefinitionsAreStable(t *testing.T) {
	want := []string{"read", "write", "edit", "bash", "grep", "find", "ls", "web_search"}
	first, _ := json.Marshal(Definitions())
	second, _ := json.Marshal(Definitions())
	if string(first) != string(second) {
		t.Fatal("definitions differ between calls")
	}
	for i, d := range Definitions() {
		if d.Function.Name != want[i] {
			t.Errorf("tool %d is %q, want %q", i, d.Function.Name, want[i])
		}
	}
}

func TestInvalidCallsReturnErrorsToTheModel(t *testing.T) {
	env := newEnv(t)
	for _, call := range [][2]string{{"bash", `{"command":`}, {"nope", `{}`}, {"read", ``}, {"bash", `{}`}, {"web_search", `{}`}} {
		if out := env.Call(context.Background(), call[0], call[1]); !strings.HasPrefix(out, "ERROR:") {
			t.Errorf("%s %s: %q", call[0], call[1], out)
		}
	}
}

func TestGrepFindLs(t *testing.T) {
	env := newEnv(t)
	ctx := context.Background()
	env.Call(ctx, "write", `{"path":"src/a.rs","content":"fn main() {}\n"}`)
	env.Call(ctx, "write", `{"path":"target/b.rs","content":"fn main() {}\n"}`)
	if out := env.Call(ctx, "grep", `{"pattern":"fn main"}`); out != "src/a.rs:1:fn main() {}" {
		t.Errorf("grep: %q", out)
	}
	if out := env.Call(ctx, "find", `{"pattern":"*.rs"}`); out != "src/a.rs" {
		t.Errorf("find: %q", out)
	}
	if out := env.Call(ctx, "ls", `{}`); out != "src/\ntarget/" {
		t.Errorf("ls: %q", out)
	}
}

func TestWebSearch(t *testing.T) {
	t.Setenv("RESPAN_API_KEY", "test-key-not-real")
	status, reply := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "loco docs") || r.Header.Get("Authorization") != "" || strings.Contains(string(body), "test-key") {
			t.Errorf("request: %v %s", r.Header, body)
		}
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	defer srv.Close()
	env := newEnv(t)
	env.SearchURL = srv.URL

	for _, tt := range []struct {
		status      int
		reply, want string
	}{
		{200, "event: message\ndata: {\"result\":{\"content\":[{\"text\":\"Title: Loco\"}]}}\n\n", "Title: Loco"},
		{200, `{"result":{"content":[{"text":"Title: Loco"}]}}`, "Title: Loco"},
		{200, `{"error":{"message":"rate limited"}}`, "ERROR: web search: rate limited"},
		{429, "", "ERROR: web search: HTTP 429"},
	} {
		status, reply = tt.status, tt.reply
		if out := env.Call(context.Background(), "web_search", `{"query":"loco docs"}`); out != tt.want {
			t.Errorf("got %q, want %q", out, tt.want)
		}
	}
}

// A background process that ignores SIGTERM must still be gone after Cleanup.
func TestCleanupKillsProcessesThatIgnoreTerm(t *testing.T) {
	env := newEnv(t)
	out := env.Call(context.Background(), "bash", `{"command":"(trap '' TERM; sleep 60) > /dev/null 2>&1 &\necho $!"}`)
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]))
	if err != nil {
		t.Fatal(out)
	}
	time.Sleep(200 * time.Millisecond) // let the trap be installed
	env.Cleanup()
	// A killed process can linger briefly as a zombie until it is reaped.
	for i := 0; i < 40 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		out, _ := exec.Command("ps", "-o", "pid,stat,comm", "-p", strconv.Itoa(pid)).CombinedOutput()
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("process ignoring SIGTERM survived Cleanup:\n%s", out)
	}
}

// A symlink inside the workspace must not let file tools reach outside it.
func TestSymlinkEscapeRefused(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("s3cret"), 0o600)
	env := newEnv(t)
	os.Symlink(outside, filepath.Join(env.Root, "link"))
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(env.Root, "direct"))
	for _, call := range []struct{ tool, args string }{
		{"read", `{"path":"link/secret.txt"}`},
		{"read", `{"path":"direct"}`},
		{"write", `{"path":"link/new.txt","content":"x"}`},
		{"edit", `{"path":"link/secret.txt","old_text":"s3cret","new_text":"x"}`},
		{"ls", `{"path":"link"}`},
	} {
		if out := env.Call(context.Background(), call.tool, call.args); strings.Contains(out, "s3cret") || !strings.Contains(out, "outside the workspace") {
			t.Errorf("%s %s: %q", call.tool, call.args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); err == nil {
		t.Fatal("write escaped through the symlink")
	}
	// A symlink that stays inside the workspace is fine.
	os.WriteFile(filepath.Join(env.Root, "real.txt"), []byte("ok"), 0o600)
	os.Symlink("real.txt", filepath.Join(env.Root, "alias.txt"))
	if out := env.Call(context.Background(), "read", `{"path":"alias.txt"}`); !strings.Contains(out, "ok") {
		t.Fatal(out)
	}
}

// Only an allowlist of variables reaches generated code.
func TestSubprocessEnvIsAllowlisted(t *testing.T) {
	for k, v := range map[string]string{"SSH_AUTH_SOCK": "/tmp/agent", "AWS_ACCESS_KEY_ID": "AKIA", "GOOGLE_APPLICATION_CREDENTIALS": "/c.json",
		"DOCKER_HOST": "unix:///x", "RESPAN_API_KEY": "sk-x", "MY_PASSWORD": "p"} {
		t.Setenv(k, v)
	}
	env := newEnv(t)
	out := env.Call(context.Background(), "bash", `{"command":"env"}`)
	for _, leak := range []string{"SSH_AUTH_SOCK", "AWS_ACCESS_KEY_ID", "GOOGLE_APPLICATION_CREDENTIALS", "DOCKER_HOST", "RESPAN", "PASSWORD"} {
		if strings.Contains(out, leak) {
			t.Errorf("%s reached the subprocess", leak)
		}
	}
	if !strings.Contains(out, "PATH=") || !strings.Contains(out, "HOME=") {
		t.Fatal("cargo needs PATH and HOME")
	}
}

// The agent's commands cannot read denied paths or write
// outside the workspace, cargo-style writes inside it still work.
func TestMacSandboxConfinesBash(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	secret := t.TempDir()
	os.WriteFile(filepath.Join(secret, "s.txt"), []byte("s3cret"), 0o600)
	env := newEnv(t)
	sb, err := NewSandbox(env.Root, []string{secret})
	if err != nil {
		t.Fatal(err)
	}
	env.Sandbox = sb
	home, _ := os.UserHomeDir()
	homeFile := filepath.Join(home, ".cara-sandbox-test")
	out := env.Call(context.Background(), "bash", `{"command":"cat `+secret+`/s.txt; echo x > `+homeFile+`; echo ok > inside.txt && cat inside.txt; ls ~/.ssh"}`)
	if strings.Contains(out, "s3cret") {
		t.Fatal("read a denied path:", out)
	}
	if _, err := os.Stat(homeFile); err == nil {
		os.Remove(homeFile)
		t.Fatal("wrote outside the workspace")
	}
	if !strings.Contains(out, "ok") {
		t.Fatal("could not write inside the workspace:", out)
	}
	want := 3 // the denied file, the home write, ~/.ssh (when it exists)
	if _, err := os.Stat(filepath.Join(home, ".ssh")); err != nil {
		want = 2
	}
	if strings.Count(out, "Operation not permitted") < want {
		t.Fatalf("expected %d denials:\n%s", want, out)
	}
	if _, err := NewSandbox(filepath.Join(secret, "ws"), []string{secret}); err == nil {
		t.Fatal("workspace inside a denied path accepted")
	}
}

func shellOutput(t *testing.T, command string) string {
	t.Helper()
	args, err := json.Marshal(map[string]string{"command": command})
	if err != nil {
		t.Fatal(err)
	}
	return newEnv(t).Call(context.Background(), "bash", string(args))
}

func TestFilteredFailure(t *testing.T) {
	got := shellOutput(t, "(echo 'compilation failed' >&2; exit 101) 2>&1 | tail -n 5")
	if got != "compilation failed\n[exit 101]" {
		t.Errorf("got %q", got)
	}
}

func TestBashPipeClosedEarly(t *testing.T) {
	got := shellOutput(t, "yes sample | head -n 1")
	if !strings.HasPrefix(got, "sample\n") || !strings.Contains(got, "SIGPIPE") || !strings.HasSuffix(got, "[exit 141]") {
		t.Errorf("got %q", got)
	}
}

func TestColorRemovalBeforeTruncation(t *testing.T) {
	out := shellOutput(t, "printf '\\033[31mword\\033[0m%.0s' {1..450}; echo DIAGNOSTIC; exit 3")
	if strings.Contains(out, "truncated") || strings.Contains(out, "\x1b") || !strings.HasSuffix(out, "DIAGNOSTIC\n[exit 3]") || strings.Count(out, "word") != 450 {
		t.Fatalf("lost diagnostic or content, bytes %d", len(out))
	}
}

// Loco turns backtraces on in tests, and one failure then prints dozens of
// frames of library code. The message and the project's own frames must survive.
func TestBashHidesLibraryStackFrames(t *testing.T) {
	log := `running 1 test
F
---- requests::notes::can_create_note stdout ----
thread 'requests::notes::can_create_note' (992333) panicked at tests/requests/notes.rs:56:9:
assertion ` + "`left == right`" + ` failed
  left: 500
 right: 200
stack backtrace:
   0: __rustc::rust_begin_unwind
             at /rustc/20ddd017/library/std/src/panicking.rs:676:5
   1: core::panicking::assert_failed_inner
   2: mod::requests::notes::can_create_note::{closure#0}
             at ./tests/requests/notes.rs:56:9
   3: tokio::runtime::runtime::Runtime::block_on
             at /Users/me/.cargo/registry/src/index.crates.io-1949/tokio-1.55.0/src/runtime/runtime.rs:363:18
note: Some details are omitted, run with ` + "`RUST_BACKTRACE=full`" + ` for a verbose backtrace.

  12: not a stack frame
test result: FAILED. 0 passed; 1 failed
`
	env := newEnv(t)
	os.WriteFile(filepath.Join(env.Root, "log"), []byte(log), 0o600)
	out := env.Call(context.Background(), "bash", `{"command":"cat log; exit 101"}`)
	want := log[:strings.Index(log, "stack backtrace:")] + `stack backtrace (library frames hidden):
   2: mod::requests::notes::can_create_note::{closure#0}
             at ./tests/requests/notes.rs:56:9
` + log[strings.Index(log, "note: Some"):] + "[exit 101]"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	if out := env.Call(context.Background(), "read", `{"path":"log"}`); !strings.Contains(out, "tokio::runtime") {
		t.Error("read must show the file as it is")
	}
}

// A failing test run can print far more than fits. Every failure should still
// be there once the library frames are gone.
func TestBashShowsEveryFailureOfALongTestRun(t *testing.T) {
	env := newEnv(t)
	var log strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&log, "thread 'test_%d' panicked at tests/a.rs:%d:9:\nstack backtrace:\n", i, i)
		for f := 0; f < 100; f++ {
			fmt.Fprintf(&log, "  %2d: tokio::runtime::poll\n             at /home/me/.cargo/registry/src/tokio-1.55.0/src/runtime/runtime.rs:%d:18\n", f, f)
		}
	}
	os.WriteFile(filepath.Join(env.Root, "log"), []byte(log.String()), 0o600)
	out := env.Call(context.Background(), "bash", `{"command":"cat log; exit 101"}`)
	if n := strings.Count(out, "panicked at"); n != 12 || strings.Contains(out, "truncated") {
		t.Errorf("%d of 12 failures shown in %d bytes", n, len(out))
	}
}

func TestBashShowsCommonSearchDirectoryOnce(t *testing.T) {
	cmd := `mkdir -p "$PWD/library/src" &&
        printf 'a matching line\nanother matching line\n' > library/src/alpha &&
        printf 'matching line again\n' > library/src/beta &&
        grep -n matching "$PWD"/library/src/{alpha,beta}`
	args, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	got := newEnv(t).Call(context.Background(), "bash", string(args))
	expected := "/library/src/]\n…/alpha:1:a matching line\n…/alpha:2:another matching line\n…/beta:1:matching line again\n[exit 0]"
	if !strings.HasPrefix(got, "[…/ = /") || !strings.HasSuffix(got, expected) {
		t.Fatalf("matching lines should keep their source and line number: %q", got)
	}
}
