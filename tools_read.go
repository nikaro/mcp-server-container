package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type textOut struct {
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
}

func runText(ctx context.Context, timeoutSeconds int64, args ...string) (textOut, error) {
	timeout := commandTimeout
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}
	out, truncated, err := runCLI(ctx, cli, timeout, args...)
	if err != nil {
		return textOut{}, err
	}
	return textOut{Output: out, Truncated: truncated}, nil
}

type listIn struct {
	All    bool   `json:"all,omitempty"`
	Format string `json:"format,omitempty"` // table (default) | json
}

func containerList(ctx context.Context, req *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, textOut, error) {
	out, err := runText(ctx, 0, cli.listArgs(in.All, in.Format)...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type logsIn struct {
	Name   string `json:"name"`
	Tail   int    `json:"tail,omitempty"` // lines from the end, default 200
	Since  string `json:"since,omitempty"`
	Follow bool   `json:"follow,omitempty"`
}

func containerLogs(ctx context.Context, req *mcp.CallToolRequest, in logsIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	tail := in.Tail
	if tail <= 0 {
		tail = 200
	}
	args, err := cli.logsArgs(tail, in.Follow, in.Since)
	if err != nil {
		return nil, textOut{}, err
	}
	args = append(args, in.Name)
	timeout := int64(0)
	if in.Follow {
		// Following never terminates on its own; bound it and return what
		// was collected.
		timeout = int64(followTimeout / time.Second)
	}
	out, err := runText(ctx, timeout, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type inspectIn struct {
	Name string `json:"name"`
}

func containerInspect(ctx context.Context, req *mcp.CallToolRequest, in inspectIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name == "" {
		return nil, textOut{}, errors.New("name is required")
	}
	if err := rejectFlag("name", in.Name); err != nil {
		return nil, textOut{}, err
	}
	out, err := runText(ctx, 0, "inspect", in.Name)
	if err != nil {
		return nil, textOut{}, err
	}
	out.Output = redactEnvJSON(out.Output)
	return nil, out, nil
}

type statsIn struct {
	Name string `json:"name,omitempty"` // empty = all running containers
}

func containerStats(ctx context.Context, req *mcp.CallToolRequest, in statsIn) (*mcp.CallToolResult, textOut, error) {
	if in.Name != "" {
		if err := rejectFlag("name", in.Name); err != nil {
			return nil, textOut{}, err
		}
	}
	args := []string{"stats", "--no-stream", "--format", "json"}
	if in.Name != "" {
		args = append(args, in.Name)
	}
	out, err := runText(ctx, 0, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

type imageListIn struct {
	Format string `json:"format,omitempty"` // table (default) | json
}

func imageList(ctx context.Context, req *mcp.CallToolRequest, in imageListIn) (*mcp.CallToolResult, textOut, error) {
	out, err := runText(ctx, 0, cli.imageListArgs(in.Format)...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, out, nil
}

// configReport renders the effective security configuration. Bind host sides
// are deliberately omitted (the instructions' rule: agent-side mount points
// only); the allow-lists are shown because policy errors already carry
// translated host paths, so listing them leaks nothing new and saves the
// agent blind probing.
func configReport() string {
	var b strings.Builder
	fmt.Fprintf(&b, "backend: %s\n", cli)
	fmt.Fprintf(&b, "read-only mode: %t\n", readOnlyMode())
	if len(binds) > 0 {
		mounts := make([]string, 0, len(binds))
		for _, bind := range binds {
			mounts = append(mounts, bind.from)
		}
		fmt.Fprintf(&b, "bind mounts (agent view): %s\n", strings.Join(mounts, ", "))
	} else {
		b.WriteString("bind mounts: none\n")
	}
	joinList := func(v string) string {
		if v == "" {
			return "(unset)"
		}
		return v
	}
	fmt.Fprintf(&b, "allowed roots: %s\n", joinList(os.Getenv("CONTAINER_MCP_ALLOWED_ROOTS")))
	fmt.Fprintf(&b, "allowed mounts: %s\n", joinList(os.Getenv("CONTAINER_MCP_ALLOWED_MOUNTS")))
	fmt.Fprintf(&b, "allowed images: %s\n", joinList(os.Getenv("CONTAINER_MCP_ALLOWED_IMAGES")))
	fmt.Fprintf(&b, "env inherit allow-list: %s\n", joinList(os.Getenv("CONTAINER_MCP_ENV_INHERIT")))
	fmt.Fprintf(&b, "expose env: %t\n", strings.EqualFold(strings.TrimSpace(os.Getenv("CONTAINER_MCP_EXPOSE_ENV")), "true") ||
		os.Getenv("CONTAINER_MCP_EXPOSE_ENV") == "1")
	return b.String()
}

// doctor reports the backend runtime status (docker info / container system
// status) plus the effective MCP configuration, so an agent can inspect the
// policy instead of probing it with failing calls.
func doctor(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, textOut, error) {
	var b strings.Builder
	b.WriteString(configReport())
	fmt.Fprintf(&b, "runtime:\n")
	if version, _, err := runCLI(ctx, cli, commandTimeout, "--version"); err == nil {
		fmt.Fprintf(&b, "  version: %s\n", strings.TrimSpace(version))
	}
	if status, _, err := runCLI(ctx, cli, commandTimeout, cli.statusArgs()...); err == nil {
		fmt.Fprintf(&b, "  status: %s", status)
	} else {
		fmt.Fprintf(&b, "  status: unavailable (%v)\n", err)
	}
	return nil, textOut{Output: b.String()}, nil
}
