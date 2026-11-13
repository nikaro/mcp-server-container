package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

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
	if info, err := os.Stat(ctxHost); err != nil {
		return nil, textOut{}, fmt.Errorf("build context %s: %w", ctxHost, err)
	} else if !info.IsDir() {
		return nil, textOut{}, fmt.Errorf("build context %s is not a directory", ctxHost)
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
		// An absolute dockerfile is translated to the host view (the same
		// path the checks below run against); a relative one is resolved by
		// the CLI against the context directory, which runCLI chdirs into.
		df := in.Dockerfile
		if filepath.IsAbs(in.Dockerfile) {
			dfHost, err := hostPath(in.Dockerfile)
			if err != nil {
				return nil, textOut{}, fmt.Errorf("invalid dockerfile: %w", err)
			}
			if err := checkNotDenied("dockerfile", dfHost); err != nil {
				return nil, textOut{}, err
			}
			if err := checkWithinAllowedRoots("dockerfile", dfHost); err != nil {
				return nil, textOut{}, err
			}
			df = dfHost
		}
		args = append(args, "-f", df)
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

// runSpec holds the options shared by container_run and container_create.
type runSpec struct {
	Image      string   `json:"image"`
	Name       string   `json:"name,omitempty"`
	Command    []string `json:"command,omitempty"`
	Env        []string `json:"env,omitempty" jsonschema:"Environment variables as KEY=VALUE entries; a bare KEY would inherit a host environment variable and is rejected unless the key is allow-listed in CONTAINER_MCP_ENV_INHERIT"`
	EnvFiles   []string `json:"envFiles,omitempty" jsonschema:"host --env-file paths; must be existing regular files inside CONTAINER_MCP_ALLOWED_ROOTS (when set) and never under a sensitive host path"`
	Volumes    []string `json:"volumes,omitempty" jsonschema:"-v specs; named and anonymous volumes are fine, host-path sources must be under CONTAINER_MCP_ALLOWED_MOUNTS (when set) or under a --bind mount point, and never under a sensitive host path"`
	Mounts     []string `json:"mounts,omitempty" jsonschema:"--mount specs; bind-mount sources follow the same rules as volumes, tmpfs mounts carry no host data"`
	Publish    []string `json:"publish,omitempty"` // -p specs
	Workdir    string   `json:"workdir,omitempty"`
	User       string   `json:"user,omitempty"`
	Entrypoint string   `json:"entrypoint,omitempty"`
	Cpus       string   `json:"cpus,omitempty"`
	Memory     string   `json:"memory,omitempty"`
	Network    string   `json:"network,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	ReadOnly   bool     `json:"readOnly,omitempty"`
	Platform   string   `json:"platform,omitempty" jsonschema:"--platform value (os/arch[/variant], e.g. linux/amd64) selecting the image variant for multi-platform images"`
}

type runIn struct {
	runSpec
	Detach      bool `json:"detach,omitempty"`
	Rm          bool `json:"rm,omitempty"`
	Interactive bool `json:"interactive,omitempty"`
	Tty         bool `json:"tty,omitempty"`
}

// rmCreated tracks containers this server created with rm=true; the runtime
// removes them when they stop, so a later start on the same name deserves an
// explanation instead of a bare not-found.
var rmCreated sync.Map

// validateRunSpec applies the shared run/create guardrails.
func validateRunSpec(s *runSpec) error {
	if err := validateImage(s.Image); err != nil {
		return err
	}
	if err := rejectFlag("name", s.Name); err != nil {
		return err
	}
	if err := validateEnvList(s.Env); err != nil {
		return fmt.Errorf("env: %w", err)
	}
	for _, f := range s.EnvFiles {
		if err := validateEnvFile(f); err != nil {
			return fmt.Errorf("envFiles: %w", err)
		}
	}
	for _, v := range s.Volumes {
		if err := validateVolumeSpec(v); err != nil {
			return fmt.Errorf("volumes: %w", err)
		}
	}
	for _, m := range s.Mounts {
		if err := validateMountSpec(m); err != nil {
			return fmt.Errorf("mounts: %w", err)
		}
	}
	if err := rejectFlag("platform", s.Platform); err != nil {
		return err
	}
	if err := rejectFlags("publish", s.Publish); err != nil {
		return err
	}
	if err := rejectFlags("label", s.Labels); err != nil {
		return err
	}
	// network=host would expose host services to the container and let it
	// bind host ports; the typed argv below never emits --privileged,
	// --pid/--userns/--ipc=host, --publish-socket or --ssh either.
	if s.Network == "host" {
		return errors.New(`network "host" is not allowed`)
	}
	return nil
}

// optionArgs renders the runSpec as CLI flags (everything between the
// subcommand and the image).
func (s runSpec) optionArgs() ([]string, error) {
	var args []string
	if s.Name != "" {
		args = append(args, "--name", s.Name)
	}
	for _, e := range s.Env {
		args = append(args, "-e", e)
	}
	for _, f := range s.EnvFiles {
		fh, err := hostPath(f)
		if err != nil {
			return nil, err
		}
		args = append(args, "--env-file", fh)
	}
	for _, v := range s.Volumes {
		tv, err := translateVolumeSpec(v)
		if err != nil {
			return nil, err
		}
		args = append(args, "-v", tv)
	}
	for _, m := range s.Mounts {
		tm, err := translateMountSpec(m)
		if err != nil {
			return nil, err
		}
		args = append(args, "--mount", tm)
	}
	for _, p := range s.Publish {
		args = append(args, "-p", p)
	}
	if s.Workdir != "" {
		args = append(args, "-w", s.Workdir)
	}
	if s.User != "" {
		args = append(args, "-u", s.User)
	}
	if s.Entrypoint != "" {
		args = append(args, "--entrypoint", s.Entrypoint)
	}
	if s.Cpus != "" {
		args = append(args, "--cpus", s.Cpus)
	}
	if s.Memory != "" {
		args = append(args, "--memory", s.Memory)
	}
	if s.Network != "" {
		args = append(args, "--network", s.Network)
	}
	for _, l := range s.Labels {
		args = append(args, "-l", l)
	}
	if s.ReadOnly {
		args = append(args, "--read-only")
	}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	return args, nil
}

// appendCommand appends the container command argv. Both backends treat the
// command as passthrough after the image (docker via the `--` end-of-options
// separator; the Apple container CLI declares the command argument with
// .captureForPassthrough, so dash-prefixed elements like sh's `-c` are safe —
// but for that same reason it passes `--` through into the guest argv, where
// the process would then be named `--`).
func appendCommand(args []string, command []string) []string {
	if len(command) == 0 {
		return args
	}
	if cli == backendDocker {
		args = append(args, "--")
	}
	return append(args, command...)
}

func containerRun(ctx context.Context, req *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, textOut, error) {
	if err := validateRunSpec(&in.runSpec); err != nil {
		return nil, textOut{}, err
	}
	opts, err := in.optionArgs()
	if err != nil {
		return nil, textOut{}, err
	}
	args := []string{"run"}
	if in.Detach {
		args = append(args, "-d")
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
	args = append(args, opts...)
	args = append(args, in.Image)
	args = appendCommand(args, in.Command)

	out, truncated, err := runCLI(ctx, cli, commandTimeout, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	if in.Rm && in.Name != "" {
		rmCreated.Store(in.Name, struct{}{})
	}
	return nil, textOut{Output: out, Truncated: truncated}, nil
}

type createIn struct {
	runSpec
}

// containerCreate creates a stopped container (container_run always starts
// it); start it later with container_start.
func containerCreate(ctx context.Context, req *mcp.CallToolRequest, in createIn) (*mcp.CallToolResult, textOut, error) {
	if err := validateRunSpec(&in.runSpec); err != nil {
		return nil, textOut{}, err
	}
	opts, err := in.optionArgs()
	if err != nil {
		return nil, textOut{}, err
	}
	args := append([]string{"create"}, opts...)
	args = append(args, in.Image)
	args = appendCommand(args, in.Command)

	out, truncated, err := runCLI(ctx, cli, commandTimeout, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out, Truncated: truncated}, nil
}

type pullIn struct {
	Image    string `json:"image"`
	Platform string `json:"platform,omitempty" jsonschema:"--platform value (os/arch[/variant]) limiting the pull to one variant of a multi-platform image"`
}

// imagePull pulls an image without creating or starting anything (useful to
// pre-warm the local store; container_run and image_build pull implicitly).
func imagePull(ctx context.Context, req *mcp.CallToolRequest, in pullIn) (*mcp.CallToolResult, textOut, error) {
	if err := validateImage(in.Image); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("platform", in.Platform); err != nil {
		return nil, textOut{}, err
	}
	args := cli.pullArgs()
	if in.Platform != "" {
		args = append(args, "--platform", in.Platform)
	}
	args = append(args, in.Image)
	out, truncated, err := runCLI(ctx, cli, buildTimeout, args...)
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
		if _, tracked := rmCreated.Load(in.Name); tracked && isNotFoundErr(err) {
			return nil, textOut{}, fmt.Errorf("container %s was removed when it stopped (created with rm=true)", in.Name)
		}
		return nil, textOut{}, err
	}
	return nil, out, nil
}

// isNotFoundErr reports whether a CLI error means "no such container".
func isNotFoundErr(err error) bool {
	var ce *cliError
	if !errors.As(err, &ce) {
		return false
	}
	msg := strings.ToLower(ce.stderr)
	return strings.Contains(msg, "not found") || strings.Contains(msg, "no such")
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
		var ce *cliError
		if errors.As(err, &ce) {
			msg := strings.ToLower(ce.stderr)
			if strings.Contains(msg, "running") && (strings.Contains(msg, "remov") || strings.Contains(msg, "delet")) {
				return nil, textOut{}, fmt.Errorf("container %s is running; pass force=true to remove it anyway", in.Name)
			}
		}
		return nil, textOut{}, err
	}
	rmCreated.Delete(in.Name)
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
