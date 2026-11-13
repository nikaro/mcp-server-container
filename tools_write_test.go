package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeCLI puts echo-style stand-ins for both backend binaries on PATH: they
// exit 0 and print their argv one argument per line, so handlers can be
// exercised without a real container runtime.
func fakeCLI(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	for _, name := range []string{backendDocker.binary(), backendContainer.binary()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func argv(t *testing.T, out string) []string {
	t.Helper()
	var args []string
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line != "" {
			args = append(args, line)
		}
	}
	if len(args) == 0 {
		t.Fatal("fake CLI printed no argv")
	}
	return args
}

// TestCommandSeparator pins the argv shape around the command. Docker needs
// the `--` end-of-options separator; the Apple container CLI must not get
// one, because it passes `--` through into the guest argv and the guest-side
// executor then fails with "failed to find target executable --".
func TestCommandSeparator(t *testing.T) {
	fakeCLI(t)

	for _, b := range []backend{backendDocker, backendContainer} {
		t.Run(string(b)+"/run", func(t *testing.T) {
			cli = b
			_, out, err := containerRun(context.Background(), nil,
				runIn{Image: "alpine:latest", Rm: true, Command: []string{"echo", "hi"}})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"run", "--rm", "alpine:latest"}
			if b == backendDocker {
				want = append(want, "--")
			}
			want = append(want, "echo", "hi")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
		t.Run(string(b)+"/exec", func(t *testing.T) {
			cli = b
			_, out, err := containerExec(context.Background(), nil,
				execIn{Name: "c1", Command: []string{"echo", "hi"}})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"exec", "c1"}
			if b == backendDocker {
				want = append(want, "--")
			}
			want = append(want, "echo", "hi")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
	}
}

// TestCommandFlagInjectionRejected covers the validation that backs the
// README claim that positional values starting with '-' are rejected: the
// command array is the one positional that reaches the CLI as-is.
func TestCommandFlagInjectionRejected(t *testing.T) {
	if _, _, err := containerRun(context.Background(), nil,
		runIn{Image: "alpine:latest", Command: []string{"--privileged"}}); err == nil {
		t.Error("containerRun: expected command element starting with '-' to be rejected")
	}
	if _, _, err := containerExec(context.Background(), nil,
		execIn{Name: "c1", Command: []string{"--privileged"}}); err == nil {
		t.Error("containerExec: expected command element starting with '-' to be rejected")
	}
}
