package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeCLI puts echo-style stand-ins for both backend binaries on PATH: they
// exit 0 and print their argv one argument per line, so handlers can be
// exercised without a real container runtime.
func fakeCLI(t *testing.T) {
	t.Helper()
	installFakeCLI(t, "#!/bin/sh\nprintf '%s\\n' \"$@\"\n")
}

// fakeCLIErr installs stand-ins that exit 1 and print the given stderr.
func fakeCLIErr(t *testing.T, stderr string) {
	t.Helper()
	installFakeCLI(t, "#!/bin/sh\nprintf '%s' "+strconv.Quote(stderr)+" >&2\nexit 1\n")
}

func installFakeCLI(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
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
				runIn{runSpec: runSpec{Image: "alpine:latest", Command: []string{"echo", "hi"}}, Rm: true})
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

// TestCommandDashElementsPassthrough pins the passthrough semantics of the
// command payload: dash-prefixed elements like sh's `-c` must reach the CLI
// argv verbatim (docker: after the `--` separator; Apple: the CLI declares
// the command argument with captureForPassthrough), so compound commands
// such as `sh -c` are not blocked at the MCP layer.
func TestCommandDashElementsPassthrough(t *testing.T) {
	fakeCLI(t)

	for _, b := range []backend{backendDocker, backendContainer} {
		t.Run(string(b)+"/run", func(t *testing.T) {
			cli = b
			_, out, err := containerRun(context.Background(), nil,
				runIn{runSpec: runSpec{Image: "alpine:latest", Command: []string{"sh", "-c", "echo hi"}}})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"run", "alpine:latest"}
			if b == backendDocker {
				want = append(want, "--")
			}
			want = append(want, "sh", "-c", "echo hi")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
		t.Run(string(b)+"/exec", func(t *testing.T) {
			cli = b
			_, out, err := containerExec(context.Background(), nil,
				execIn{Name: "c1", Command: []string{"sh", "-c", "echo hi"}})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"exec", "c1"}
			if b == backendDocker {
				want = append(want, "--")
			}
			want = append(want, "sh", "-c", "echo hi")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
	}
}

// TestContainerCreateArgv pins the create subcommand and flag mapping for
// both backends; create never gets -d/--rm/-i/-t.
func TestContainerCreateArgv(t *testing.T) {
	fakeCLI(t)

	for _, b := range []backend{backendDocker, backendContainer} {
		t.Run(string(b), func(t *testing.T) {
			cli = b
			_, out, err := containerCreate(context.Background(), nil,
				createIn{runSpec: runSpec{
					Image: "alpine:latest", Name: "c1", Env: []string{"A=b"},
					ReadOnly: true, Command: []string{"sh", "-c", "echo"},
				}})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"create", "--name", "c1", "-e", "A=b", "--read-only", "alpine:latest"}
			if b == backendDocker {
				want = append(want, "--")
			}
			want = append(want, "sh", "-c", "echo")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
	}
}

// TestImagePullArgv pins the pull subcommand mapping: docker `pull`, Apple
// `image pull`.
func TestImagePullArgv(t *testing.T) {
	fakeCLI(t)

	for _, b := range []backend{backendDocker, backendContainer} {
		t.Run(string(b), func(t *testing.T) {
			cli = b
			_, out, err := imagePull(context.Background(), nil, pullIn{Image: "alpine:latest"})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"pull", "alpine:latest"}
			if b == backendContainer {
				want = []string{"image", "pull", "alpine:latest"}
			}
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
		})
	}
}

// TestContainerRmRunningMessage rewrites the CLI's raw running-removal error
// into an actionable message pointing at force=true.
func TestContainerRmRunningMessage(t *testing.T) {
	for _, stderr := range []string{
		`invalidState: "container is running and can not be deleted"`,                                            // apple
		"You cannot remove a running container c1. Stop the container before attempting removal or force remove", // docker
	} {
		fakeCLIErr(t, stderr)
		_, _, err := containerRm(context.Background(), nil, rmIn{Name: "c1"})
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "force=true") {
			t.Fatalf("error should suggest force=true, got: %v", err)
		}
	}
}

// TestContainerStartAutoRemovedHint explains a not-found start when the
// container was created with rm=true (auto-removed on stop).
func TestContainerStartAutoRemovedHint(t *testing.T) {
	fakeCLIErr(t, `container with ID c1 not found`)
	cli = backendContainer

	rmCreated.Store("c1", struct{}{})
	t.Cleanup(func() { rmCreated.Delete("c1") })

	_, _, err := containerStart(context.Background(), nil, nameIn{Name: "c1"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "created with rm=true") {
		t.Fatalf("error should explain auto-removal, got: %v", err)
	}

	// An untracked name keeps the CLI's own error.
	_, _, err = containerStart(context.Background(), nil, nameIn{Name: "other"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "created with rm=true") {
		t.Fatalf("untracked container must not get the rm=true hint, got: %v", err)
	}
}

// TestImageBuildContextValidated covers the pre-flight stat that replaces
// the raw CLI chdir error for a missing context.
func TestImageBuildContextValidated(t *testing.T) {
	fakeCLI(t)
	cli = backendContainer
	binds = nil

	missing := filepath.Join(t.TempDir(), "missing")
	if _, _, err := imageBuild(context.Background(), nil, buildIn{Context: missing}); err == nil {
		t.Fatal("expected error for missing build context")
	} else if !strings.Contains(err.Error(), "build context") {
		t.Fatalf("error should name the build context, got: %v", err)
	}

	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := imageBuild(context.Background(), nil, buildIn{Context: file}); err == nil {
		t.Fatal("expected error for non-directory build context")
	} else if !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("error should say the context is not a directory, got: %v", err)
	}
}

// setTestBind binds /workspace to a fresh temp dir for one test; paths under
// the bind target are trusted, so no allow-list env is needed.
func setTestBind(t *testing.T) string {
	t.Helper()
	host := t.TempDir()
	binds = []pathBind{{from: "/workspace", to: canonicalPath(host)}}
	t.Cleanup(func() { binds = nil })
	return host
}

// TestVolumeMountTranslation pins the agent→host translation of volume and
// mount sources: what validateBindSource checks must be exactly what the CLI
// receives, or agent-view paths pass validation and then fail at runtime.
func TestVolumeMountTranslation(t *testing.T) {
	fakeCLI(t)
	cli = backendContainer
	host := setTestBind(t)

	_, out, err := containerRun(context.Background(), nil, runIn{runSpec: runSpec{
		Image:   "alpine:latest",
		Volumes: []string{"/workspace:/work", "data:/vol", "/anon", "/workspace/sub:/sub:ro"},
		Mounts:  []string{"type=bind,source=/workspace,target=/work,readonly", "type=tmpfs,target=/scratch"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := argv(t, out.Output)
	want := []string{
		"run",
		"-v", host + ":/work",
		"-v", "data:/vol",
		"-v", "/anon",
		"-v", host + "/sub:/sub:ro",
		"--mount", "type=bind,source=" + host + ",target=/work,readonly",
		"--mount", "type=tmpfs,target=/scratch",
		"alpine:latest",
	}
	if !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// TestImageBuildDockerfileTranslation pins that an absolute dockerfile path
// is translated to the host view before reaching the CLI, while a relative
// one stays relative so the CLI resolves it against the context directory.
func TestImageBuildDockerfileTranslation(t *testing.T) {
	fakeCLI(t)
	cli = backendContainer
	host := setTestBind(t)

	_, out, err := imageBuild(context.Background(), nil, buildIn{
		Context: "/workspace", Dockerfile: "/workspace/docker/Dockerfile",
		Tags: []string{"img:latest"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"build", "-t", "img:latest", "-f", host + "/docker/Dockerfile", host}
	if got := argv(t, out.Output); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}

	_, out, err = imageBuild(context.Background(), nil, buildIn{
		Context: "/workspace", Dockerfile: "docker/Dockerfile",
	})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"build", "-f", "docker/Dockerfile", host}
	if got := argv(t, out.Output); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

// TestPlatformArgv pins the --platform mapping for run, create and pull on
// both backends (docker and the Apple container CLI both spell it
// --platform os/arch[/variant]).
func TestPlatformArgv(t *testing.T) {
	fakeCLI(t)

	for _, b := range []backend{backendDocker, backendContainer} {
		t.Run(string(b), func(t *testing.T) {
			cli = b
			_, out, err := containerRun(context.Background(), nil, runIn{runSpec: runSpec{
				Image: "alpine:latest", Platform: "linux/amd64",
			}})
			if err != nil {
				t.Fatal(err)
			}
			if got := argv(t, out.Output); !slices.Contains(got, "linux/amd64") ||
				!slices.Contains(got, "--platform") {
				t.Errorf("run argv missing --platform: %q", got)
			}

			_, out, err = containerCreate(context.Background(), nil, createIn{runSpec: runSpec{
				Image: "alpine:latest", Platform: "linux/amd64",
			}})
			if err != nil {
				t.Fatal(err)
			}
			if got := argv(t, out.Output); !slices.Contains(got, "linux/amd64") ||
				!slices.Contains(got, "--platform") {
				t.Errorf("create argv missing --platform: %q", got)
			}

			_, out, err = imagePull(context.Background(), nil, pullIn{Image: "alpine:latest", Platform: "linux/amd64"})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"--platform", "linux/amd64"}
			if b == backendContainer {
				want = append([]string{"image", "pull"}, want...)
			} else {
				want = append([]string{"pull"}, want...)
			}
			want = append(want, "alpine:latest")
			if got := argv(t, out.Output); !slices.Equal(got, want) {
				t.Errorf("pull argv = %q, want %q", got, want)
			}

			// A flag-like platform value is rejected before the CLI runs.
			fakeCLIErr(t, "unreachable")
			if _, _, err := imagePull(context.Background(), nil, pullIn{Image: "alpine:latest", Platform: "--privileged"}); err == nil {
				t.Fatal("flag-like platform must be rejected")
			}
		})
	}
}
