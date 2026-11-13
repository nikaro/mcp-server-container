package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Timeouts bound a single CLI invocation. Builds can legitimately take a
// long time; log following is intentionally short so the tool returns.
const (
	commandTimeout = 2 * time.Minute
	buildTimeout   = 15 * time.Minute
	followTimeout  = 10 * time.Second
)

// maxOutput bounds tool output so a chatty container cannot flood the agent's
// context; the truncated flag in the result says when it kicked in.
const maxOutput = 100_000

// backend is the container CLI the server shells out to. Apple's
// `container` CLI deliberately mirrors the docker CLI, so almost every
// subcommand and flag is identical; only the ones listed in the arg*
// helpers below differ.
type backend string

const (
	backendDocker    backend = "docker"
	backendContainer backend = "container"
)

// cli is the backend resolved at startup; all tools shell out through it.
var cli backend

func (b backend) binary() string { return string(b) }

// detectBackend resolves the --runtime / CONTAINER_MCP_RUNTIME value.
// "auto" picks the first of docker, container found on PATH.
func detectBackend(v string) (backend, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "docker":
		return backendDocker, nil
	case "container", "apple":
		return backendContainer, nil
	case "", "auto":
		for _, b := range []backend{backendDocker, backendContainer} {
			if _, err := exec.LookPath(b.binary()); err == nil {
				return b, nil
			}
		}
		return "", errors.New("no container CLI found on PATH (looked for docker, container); set CONTAINER_MCP_RUNTIME")
	default:
		return "", fmt.Errorf("unknown runtime %q: want docker|container|auto", v)
	}
}

// cliError is a CLI invocation that exited non-zero. The message carries
// stderr so the model sees the CLI's own explanation.
type cliError struct {
	bin    string
	args   []string
	exit   int
	stderr string
}

func (e *cliError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if msg == "" {
		msg = "no output"
	}
	return fmt.Sprintf("%s %s: exit %d: %s", e.bin, strings.Join(e.args, " "), e.exit, msg)
}

// runCLI executes the backend binary with args (no shell, so no injection
// through metacharacters) and returns stdout, capped at maxOutput with the
// truncated flag set when capped.
func runCLI(ctx context.Context, b backend, timeout time.Duration, args ...string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, b.binary(), args...)
	cmd.Env = os.Environ()

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	out, truncated := capString(outBuf.String())
	if err == nil {
		return out, truncated, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return out, truncated, &cliError{bin: b.binary(), args: args, exit: exitErr.ExitCode(), stderr: errBuf.String()}
	}
	return out, truncated, fmt.Errorf("%s %s: %w", b.binary(), strings.Join(args, " "), err)
}

// runCLIInDir is runCLI with a working directory (used so a relative -f
// dockerfile path resolves against the build context).
func runCLIInDir(ctx context.Context, b backend, timeout time.Duration, dir string, args ...string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, b.binary(), args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	out, truncated := capString(outBuf.String())
	if err == nil {
		return out, truncated, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return out, truncated, &cliError{bin: b.binary(), args: args, exit: exitErr.ExitCode(), stderr: errBuf.String()}
	}
	return out, truncated, fmt.Errorf("%s %s: %w", b.binary(), strings.Join(args, " "), err)
}

// capString caps output at maxOutput and reports whether it truncated.
func capString(s string) (string, bool) {
	if len(s) <= maxOutput {
		return s, false
	}
	return s[:maxOutput] + "\n... [truncated]", true
}

// listArgs maps the container listing: docker uses `ps`, Apple uses `ls`.
// Both accept -a and --format.
func (b backend) listArgs(all bool, format string) []string {
	cmd := "ps"
	if b == backendContainer {
		cmd = "ls"
	}
	args := []string{cmd}
	if all {
		args = append(args, "-a")
	}
	if format != "" && format != "table" {
		args = append(args, "--format", format)
	}
	return args
}

// imageListArgs: docker `images`, Apple `image ls`.
func (b backend) imageListArgs(format string) []string {
	args := []string{"images"}
	if b == backendContainer {
		args = []string{"image", "ls"}
	}
	if format != "" && format != "table" {
		args = append(args, "--format", format)
	}
	return args
}

// logsArgs: docker caps with --tail, Apple with -n. Apple has no --since.
func (b backend) logsArgs(tail int, follow bool, since string) ([]string, error) {
	args := []string{"logs"}
	if tail > 0 {
		if b == backendContainer {
			args = append(args, "-n", fmt.Sprint(tail))
		} else {
			args = append(args, "--tail", fmt.Sprint(tail))
		}
	}
	if since != "" {
		if b == backendContainer {
			return nil, errors.New("since is not supported by the Apple container backend")
		}
		args = append(args, "--since", since)
	}
	if follow {
		args = append(args, "-f")
	}
	return args, nil
}

// removeArgs maps container removal: Apple's `delete` is aliased `rm`, so
// both accept `rm`; long flags keep it unambiguous.
func (b backend) rmContainerArgs(force bool) []string {
	args := []string{"rm"}
	if force {
		args = append(args, "--force")
	}
	return args
}

// statusArgs maps the runtime status command: docker `info`, Apple
// `container system status`.
func (b backend) statusArgs() []string {
	if b == backendContainer {
		return []string{"system", "status"}
	}
	return []string{"info"}
}

// pullArgs maps image pulling: docker `pull`, Apple `image pull`.
func (b backend) pullArgs() []string {
	if b == backendContainer {
		return []string{"image", "pull"}
	}
	return []string{"pull"}
}

// imageRmArgs: docker `rmi`, Apple `image rm`.
func (b backend) imageRmArgs(force bool) []string {
	args := []string{"rmi"}
	if b == backendContainer {
		args = []string{"image", "rm"}
	}
	if force {
		args = append(args, "--force")
	}
	return args
}

// stopArgs: both accept --time (seconds) in long form.
func (b backend) stopArgs(timeSec int) []string {
	args := []string{"stop"}
	if timeSec > 0 {
		args = append(args, "--time", fmt.Sprint(timeSec))
	}
	return args
}
