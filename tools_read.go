package main

import (
	"context"
	"errors"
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
