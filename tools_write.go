package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type buildIn struct {
	Context    string   `json:"context"` // build context directory
	Dockerfile string   `json:"dockerfile,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	BuildArgs  []string `json:"buildArgs,omitempty" jsonschema:"Build args as KEY=VALUE entries; a bare key would inherit a host variable and is rejected unless allow-listed in CONTAINER_MCP_ENV_INHERIT"`
	NoCache    bool     `json:"noCache,omitempty"`
	Target     string   `json:"target,omitempty"`
	Platform   string   `json:"platform,omitempty"`
	Pull       bool     `json:"pull,omitempty"`
	Quiet      bool     `json:"quiet,omitempty"`
}

func imageBuild(ctx context.Context, req *mcp.CallToolRequest, in buildIn) (*mcp.CallToolResult, textOut, error) {
	if in.Context == "" {
		return nil, textOut{}, errors.New("context is required")
	}
	ctxHost, err := hostPath(in.Context)
	if err != nil {
		return nil, textOut{}, fmt.Errorf("invalid context: %w", err)
	}
	if err := checkNotDenied("build context", ctxHost); err != nil {
		return nil, textOut{}, err
	}
	if err := checkWithinAllowedRoots("build context", ctxHost); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("tag", in.Tags); err != nil {
		return nil, textOut{}, err
	}
	if err := validateEnvList(in.BuildArgs); err != nil {
		return nil, textOut{}, fmt.Errorf("buildArgs: %w", err)
	}
	if err := rejectFlags("target", []string{in.Target}); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("platform", []string{in.Platform}); err != nil {
		return nil, textOut{}, err
	}

	args := []string{"build"}
	for _, t := range in.Tags {
		args = append(args, "-t", t)
	}
	if in.Dockerfile != "" {
		dfHost, err := hostPath(in.Dockerfile)
		if err != nil {
			return nil, textOut{}, fmt.Errorf("invalid dockerfile: %w", err)
		}
		if filepath.IsAbs(in.Dockerfile) {
			if err := checkNotDenied("dockerfile", dfHost); err != nil {
				return nil, textOut{}, err
			}
			if err := checkWithinAllowedRoots("dockerfile", dfHost); err != nil {
				return nil, textOut{}, err
			}
		}
		// A relative dockerfile path is resolved by the CLI against the
		// context directory, which runCLI chdirs into below.
		args = append(args, "-f", in.Dockerfile)
	}
	for _, ba := range in.BuildArgs {
		args = append(args, "--build-arg", ba)
	}
	if in.NoCache {
		args = append(args, "--no-cache")
	}
	if in.Target != "" {
		args = append(args, "--target", in.Target)
	}
	if in.Platform != "" {
		args = append(args, "--platform", in.Platform)
	}
	if in.Pull {
		args = append(args, "--pull")
	}
	if in.Quiet {
		args = append(args, "-q")
	}
	args = append(args, ctxHost)

	out, truncated, err := runCLIInDir(ctx, cli, buildTimeout, ctxHost, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out, Truncated: truncated}, nil
}

type runIn struct {
	Image       string   `json:"image"`
	Name        string   `json:"name,omitempty"`
	Command     []string `json:"command,omitempty"`
	Detach      bool     `json:"detach,omitempty"`
	Rm          bool     `json:"rm,omitempty"`
	Interactive bool     `json:"interactive,omitempty"`
	Tty         bool     `json:"tty,omitempty"`
	Env         []string `json:"env,omitempty" jsonschema:"Environment variables as KEY=VALUE entries; a bare KEY would inherit a host environment variable and is rejected unless the key is allow-listed in CONTAINER_MCP_ENV_INHERIT"`
	EnvFiles    []string `json:"envFiles,omitempty" jsonschema:"host --env-file paths; must be existing regular files inside CONTAINER_MCP_ALLOWED_ROOTS (when set) and never under a sensitive host path"`
	Volumes     []string `json:"volumes,omitempty" jsonschema:"-v specs; named and anonymous volumes are fine, host-path sources must be under CONTAINER_MCP_ALLOWED_MOUNTS (when set) and never under a sensitive host path"`
	Mounts      []string `json:"mounts,omitempty" jsonschema:"--mount specs; bind-mount sources follow the same rules as volumes, tmpfs mounts carry no host data"`
	Publish     []string `json:"publish,omitempty"` // -p specs
	Workdir     string   `json:"workdir,omitempty"`
	User        string   `json:"user,omitempty"`
	Entrypoint  string   `json:"entrypoint,omitempty"`
	Cpus        string   `json:"cpus,omitempty"`
	Memory      string   `json:"memory,omitempty"`
	Network     string   `json:"network,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	ReadOnly    bool     `json:"readOnly,omitempty"`
}

func containerRun(ctx context.Context, req *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, textOut, error) {
	if err := validateImage(in.Image); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	if err := validateEnvList(in.Env); err != nil {
		return nil, textOut{}, fmt.Errorf("env: %w", err)
	}
	for _, f := range in.EnvFiles {
		if err := validateEnvFile(f); err != nil {
			return nil, textOut{}, fmt.Errorf("envFiles: %w", err)
		}
	}
	for _, v := range in.Volumes {
		if err := validateVolumeSpec(v); err != nil {
			return nil, textOut{}, fmt.Errorf("volumes: %w", err)
		}
	}
	for _, m := range in.Mounts {
		if err := validateMountSpec(m); err != nil {
			return nil, textOut{}, fmt.Errorf("mounts: %w", err)
		}
	}
	if err := rejectFlags("publish", in.Publish); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("label", in.Labels); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("command", in.Command); err != nil {
		return nil, textOut{}, err
	}
	// network=host would expose host services to the container and let it
	// bind host ports; the typed argv below never emits --privileged,
	// --pid/--userns/--ipc=host, --publish-socket or --ssh either.
	if in.Network == "host" {
		return nil, textOut{}, errors.New(`network "host" is not allowed`)
	}

	args := []string{"run"}
	if in.Detach {
		args = append(args, "-d")
	}
	if in.Name != "" {
		args = append(args, "--name", in.Name)
	}
	if in.Rm {
		args = append(args, "--rm")
	}
	if in.Interactive {
		args = append(args, "-i")
	}
	if in.Tty {
		args = append(args, "-t")
	}
	for _, e := range in.Env {
		args = append(args, "-e", e)
	}
	for _, f := range in.EnvFiles {
		fh, err := hostPath(f)
		if err != nil {
			return nil, textOut{}, err
		}
		args = append(args, "--env-file", fh)
	}
	for _, v := range in.Volumes {
		args = append(args, "-v", v)
	}
	for _, m := range in.Mounts {
		args = append(args, "--mount", m)
	}
	for _, p := range in.Publish {
		args = append(args, "-p", p)
	}
	if in.Workdir != "" {
		args = append(args, "-w", in.Workdir)
	}
	if in.User != "" {
		args = append(args, "-u", in.User)
	}
	if in.Entrypoint != "" {
		args = append(args, "--entrypoint", in.Entrypoint)
	}
	if in.Cpus != "" {
		args = append(args, "--cpus", in.Cpus)
	}
	if in.Memory != "" {
		args = append(args, "--memory", in.Memory)
	}
	if in.Network != "" {
		args = append(args, "--network", in.Network)
	}
	for _, l := range in.Labels {
		args = append(args, "-l", l)
	}
	if in.ReadOnly {
		args = append(args, "--read-only")
	}
	args = append(args, in.Image)
	if len(in.Command) > 0 {
		// Docker consumes `--` as end-of-options, so command arguments that
		// start with '-' reach the container instead of the CLI flag parser.
		// The Apple container CLI passes `--` through into the guest argv,
		// where the process would then be named `--`, so it is only emitted
		// for Docker.
		if cli == backendDocker {
			args = append(args, "--")
		}
		args = append(args, in.Command...)
	}

	out, truncated, err := runCLI(ctx, cli, commandTimeout, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out, Truncated: truncated}, nil
}

type execIn struct {
	Name        string   `json:"name"`
	Command     []string `json:"command"`
	Detach      bool     `json:"detach,omitempty"`
	Env         []string `json:"env,omitempty" jsonschema:"Environment variables as KEY=VALUE entries; a bare KEY would inherit a host environment variable and is rejected unless the key is allow-listed in CONTAINER_MCP_ENV_INHERIT"`
	Workdir     string   `json:"workdir,omitempty"`
	User        string   `json:"user,omitempty"`
	Interactive bool     `json:"interactive,omitempty"`
	Tty         bool     `json:"tty,omitempty"`
}

func containerExec(ctx context.Context, req *mcp.CallToolRequest, in execIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if len(in.Command) == 0 {
		return nil, textOut{}, errors.New("command is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	if err := validateEnvList(in.Env); err != nil {
		return nil, textOut{}, fmt.Errorf("env: %w", err)
	}
	if err := rejectFlags("command", in.Command); err != nil {
		return nil, textOut{}, err
	}

	args := []string{"exec"}
	if in.Detach {
		args = append(args, "--detach")
	}
	for _, e := range in.Env {
		args = append(args, "--env", e)
	}
	if in.Workdir != "" {
		args = append(args, "--workdir", in.Workdir)
	}
	if in.User != "" {
		args = append(args, "--user", in.User)
	}
	if in.Interactive {
		args = append(args, "-i")
	}
	if in.Tty {
		args = append(args, "-t")
	}
	args = append(args, in.Name)
	// Only Docker consumes the `--` separator; see containerRun.
	if cli == backendDocker {
		args = append(args, "--")
	}
	args = append(args, in.Command...)

	out, err := runText(ctx, 0, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type nameIn struct {
	Name string `json:"name"`
}

func containerStart(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	out, err := runText(ctx, 0, "start", in.Name)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type stopIn struct {
	Name string `json:"name"`
	Time int    `json:"time,omitempty"` // seconds before SIGKILL; 0 = CLI default
}

func containerStop(ctx context.Context, req *mcp.CallToolRequest, in stopIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	args := append(cli.stopArgs(in.Time), in.Name)
	out, err := runText(ctx, 0, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type rmIn struct {
	Name  string `json:"name"`
	Force bool   `json:"force,omitempty"`
}

func containerRm(ctx context.Context, req *mcp.CallToolRequest, in rmIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	args := append(cli.rmContainerArgs(in.Force), in.Name)
	out, err := runText(ctx, 0, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type imageRmIn struct {
	Image string `json:"image"`
	Force bool   `json:"force,omitempty"`
}

func imageRm(ctx context.Context, req *mcp.CallToolRequest, in imageRmIn) (*mcp.CallToolResult, textOut, error) {
	if err := validateImage(in.Image); err != nil {
		return nil, textOut{}, err
	}
	args := append(cli.imageRmArgs(in.Force), in.Image)
	out, err := runText(ctx, 0, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}
