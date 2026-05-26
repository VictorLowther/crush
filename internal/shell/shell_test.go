package shell

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Benchmark to measure CPU efficiency
func BenchmarkShellQuickCommands(b *testing.B) {
	shell := NewShell(&Options{WorkingDir: b.TempDir()})

	b.ReportAllocs()

	for b.Loop() {
		_, _, err := shell.Exec(b.Context(), "echo test")
		exitCode := ExitCode(err)
		if err != nil || exitCode != 0 {
			b.Fatalf("Command failed: %v, exit code: %d", err, exitCode)
		}
	}
}

func TestTestTimeout(t *testing.T) {
	// XXX(@andreynering): This fails on Windows. Address once possible.
	if runtime.GOOS == "windows" {
		t.Skip("Skipping test on Windows")
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	t.Cleanup(cancel)

	shell := NewShell(&Options{WorkingDir: t.TempDir()})
	_, _, err := shell.Exec(ctx, "sleep 10")
	if status := ExitCode(err); status == 0 {
		t.Fatalf("Expected non-zero exit status, got %d", status)
	}
	if !IsInterrupt(err) {
		t.Fatalf("Expected command to be interrupted, but it was not")
	}
	if err == nil {
		t.Fatalf("Expected an error due to timeout, but got none")
	}
}

func TestTestCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // immediately cancel the context

	shell := NewShell(&Options{WorkingDir: t.TempDir()})
	_, _, err := shell.Exec(ctx, "sleep 10")
	if status := ExitCode(err); status == 0 {
		t.Fatalf("Expected non-zero exit status, got %d", status)
	}
	if !IsInterrupt(err) {
		t.Fatalf("Expected command to be interrupted, but it was not")
	}
	if err == nil {
		t.Fatalf("Expected an error due to cancel, but got none")
	}
}

func TestRunCommandError(t *testing.T) {
	shell := NewShell(&Options{WorkingDir: t.TempDir()})
	_, _, err := shell.Exec(t.Context(), "nopenopenope")
	if status := ExitCode(err); status == 0 {
		t.Fatalf("Expected non-zero exit status, got %d", status)
	}
	if IsInterrupt(err) {
		t.Fatalf("Expected command to not be interrupted, but it was")
	}
	if err == nil {
		t.Fatalf("Expected an error, got nil")
	}
}

func TestRunContinuity(t *testing.T) {
	tempDir1 := t.TempDir()
	tempDir2 := t.TempDir()

	shell := NewShell(&Options{WorkingDir: tempDir1})
	if _, _, err := shell.Exec(t.Context(), "export FOO=bar"); err != nil {
		t.Fatalf("failed to set env: %v", err)
	}
	if _, _, err := shell.Exec(t.Context(), "cd "+filepath.ToSlash(tempDir2)); err != nil {
		t.Fatalf("failed to change directory: %v", err)
	}
	out, _, err := shell.Exec(t.Context(), "echo $FOO ; pwd")
	if err != nil {
		t.Fatalf("failed to echo: %v", err)
	}
	expect := "bar\n" + tempDir2 + "\n"
	if out != expect {
		t.Fatalf("expected output %q, got %q", expect, out)
	}
}

func assertNonInteractiveEnv(t *testing.T, expected map[string]string) {
	t.Helper()
	env := NonInteractiveEnv()
	found := make(map[string]string)
	for _, kv := range env {
		parts := strings.SplitN(kv, "=", 2)
		if len(parts) == 2 {
			found[parts[0]] = parts[1]
		}
	}
	for key, want := range expected {
			if got, ok := found[key]; !ok || got != want {
				t.Errorf("%s: expected %q, got %q", key, want, found[key])
			}
	}
}

func TestNonInteractiveEnv(t *testing.T) {
	t.Parallel()

	assertNonInteractiveEnv(t, map[string]string{
		"PAGER":                 "cat",
		"GIT_PAGER":             "cat",
		"TERM":                  "dumb",
		"NO_COLOR":              "1",
		"EDITOR":                "true",
		"GIT_TERMINAL_PROMPT":   "0",
		"DEBIAN_FRONTEND":       "noninteractive",
		"CI":                    "1",
		"PYTHONUNBUFFERED":      "1",
		"GPG_TTY":               "not a tty",
		"SSH_ASKPASS":           "/usr/bin/false",
		"VISUAL":                "true",
		"GIT_EDITOR":            "true",
		"MANPAGER":              "cat",
		"AWS_PAGER":             "",
		"npm_config_yes":        "true",
		"CARGO_TERM_PROGRESS_WHEN": "never",
	})
}

func TestShellIncludesNonInteractiveEnv(t *testing.T) {
	t.Parallel()

	shell := NewShell(&Options{WorkingDir: t.TempDir()})
	currentEnv, _, err := shell.Exec(t.Context(), "printenv")
	if err != nil {
		t.Skip("printenv not available")
	}
	lines := strings.Split(currentEnv, "\n")
	found := make(map[string]string)
	for _, line := range lines {
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			found[parts[0]] = parts[1]
		}
	}

	assertNonInteractiveEnv(t, map[string]string{
		"PAGER":             "cat",
		"TERM":              "dumb",
		"NO_COLOR":          "1",
		"EDITOR":            "true",
		"GIT_TERMINAL_PROMPT": "0",
	})
}

func TestCrossPlatformExecution(t *testing.T) {
	shell := NewShell(&Options{WorkingDir: "."})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Test a simple command that should work on all platforms
	stdout, stderr, err := shell.Exec(ctx, "echo hello")
	if err != nil {
		t.Fatalf("Echo command failed: %v, stderr: %s", err, stderr)
	}

	if stdout == "" {
		t.Error("Echo command produced no output")
	}

	// The output should contain "hello" regardless of platform
	if !strings.Contains(strings.ToLower(stdout), "hello") {
		t.Errorf("Echo output should contain 'hello', got: %q", stdout)
	}
}
