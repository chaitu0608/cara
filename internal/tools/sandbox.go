package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const sandboxExec = "/usr/bin/sandbox-exec"

// Sandbox confines the commands bash runs, using the sandbox built into macOS.
// Commands cannot read common credential locations or any extra denied path,
// and can write only to the workspace, cargo's caches and temporary directories.
// The network stays open because cargo downloads crates.
//
// It limits accidents. It is no boundary against hostile code: other files the
// user can read stay readable and can be sent anywhere, and a command can ask
// programs outside the sandbox to act for it. A nil *Sandbox runs commands unconfined.
type Sandbox struct {
	profile string
}

// NewSandbox returns the sandbox for workspace, or nil on systems without one.
func NewSandbox(workspace string, deny []string) (*Sandbox, error) {
	if runtime.GOOS != "darwin" {
		return nil, nil
	}
	if _, err := os.Stat(sandboxExec); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	workspace, err = realPath(workspace)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{".ssh", ".aws", ".gnupg", ".config/gcloud", ".config/gh", ".docker",
		".netrc", ".git-credentials", ".cargo/credentials.toml", ".cargo/credentials", ".kube", ".azure",
		".zsh_history", ".bash_history", ".cara", "Library/Keychains"} {
		deny = append(deny, filepath.Join(home, p))
	}
	cargo := envOr("CARGO_HOME", filepath.Join(home, ".cargo"))
	writable := []string{workspace, "/dev", "/private/tmp", os.TempDir(), cargo}
	// What is changed here would later run outside the sandbox.
	toolchain := []string{filepath.Join(cargo, "bin"), filepath.Join(cargo, "env"), filepath.Join(cargo, "config"),
		filepath.Join(cargo, "config.toml"), envOr("RUSTUP_HOME", filepath.Join(home, ".rustup"))}

	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file-write* (require-not (require-any")
	for _, p := range writable {
		if err := writeSubpath(&b, p); err != nil {
			return nil, err
		}
	}
	b.WriteString(")))\n(deny file-write*")
	for _, p := range toolchain {
		if err := writeSubpath(&b, p); err != nil {
			return nil, err
		}
	}
	b.WriteString(")\n(deny file-read* file-write*")
	for _, p := range deny {
		real, err := realPath(p)
		if err != nil {
			return nil, err
		}
		if within(workspace, real) {
			return nil, fmt.Errorf("workspace %s is inside %s, which commands may not read; choose another workspace", workspace, real)
		}
		if err := writeSubpath(&b, real); err != nil {
			return nil, err
		}
	}
	b.WriteString(")\n")
	return &Sandbox{profile: b.String()}, nil
}

// writeSubpath adds a rule argument for p. The sandbox compares real paths, so
// symlinks such as /tmp are resolved first.
func writeSubpath(b *strings.Builder, p string) error {
	real, err := realPath(p)
	if err != nil {
		return fmt.Errorf("sandbox path: %w", err)
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(real)
	fmt.Fprintf(b, "\n  (subpath \"%s\")", quoted)
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func (s *Sandbox) command(name string, args ...string) *exec.Cmd {
	if s == nil {
		return exec.Command(name, args...)
	}
	return exec.Command(sandboxExec, append([]string{"-p", s.profile, name}, args...)...)
}
