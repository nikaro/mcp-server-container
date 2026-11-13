// Command container-mcp-server is an MCP server exposing container
// management operations (build, run, list, logs, exec, start/stop/rm) as
// tools, written against the official MCP Go SDK.
//
// Every operation shells out to the real container CLI — either Docker
// (docker) or Apple Container (container) — so behavior matches the command
// line exactly. The backend is chosen with --runtime / CONTAINER_MCP_RUNTIME
// (docker|container|auto; auto picks the first of docker, container found on
// PATH).
//
// Because this server runs on the host while the calling agent runs inside a
// container, it carries guardrails against host data exposure: host bind
// mounts and host-env inheritance are denied unless explicitly allow-listed,
// sensitive host paths (sockets, ~/.ssh, /etc, ...) can never be mounted or
// read, and inspect output redacts secret-looking environment variables. See
// README.md#security for the full model and the CONTAINER_MCP_* knobs.
//
// Setting CONTAINER_MCP_READ_ONLY=true registers only read-only tools.
//
// When the calling agent sees the filesystem under different paths than the
// host (e.g. /workspace vs ~/Developer/myproject), --bind /
// CONTAINER_MCP_BIND translates tool input paths so the agent can always use
// its own view.
package main

import (
	"context"
	"flag"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	serverName    = "container-mcp-server"
	serverVersion = "0.1.0"
)

func readOnly() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true}
}

func destructive() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: &[]bool{true}[0]}
}

func main() {
	runtime := flag.String("runtime", os.Getenv("CONTAINER_MCP_RUNTIME"),
		"container CLI backend: docker|container|auto (auto = first of docker, container on PATH)")
	bind := flag.String("bind", os.Getenv("CONTAINER_MCP_BIND"),
		"translate agent paths to host paths, comma-separated mounts: "+
			"/container/path[:/host/path][,...]; the host side defaults to the "+
			"current working directory")
	flag.Parse()
	if err := setBind(*bind); err != nil {
		log.Fatal(err)
	}
	backend, err := detectBackend(*runtime)
	if err != nil {
		log.Fatal(err)
	}
	cli = backend
	log.Printf("using %s backend (%s)", backend, backend.binary())

	server := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Version: serverVersion,
	}, serverOptions())

	// Read-only tools: always registered.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "container_list",
		Description: "List containers. all=true includes stopped ones. format=table (default)|json.",
		Annotations: readOnly(),
	}, containerList)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "container_logs",
		Description: "Fetch container logs. tail caps lines from the end (default 200); since (e.g. 10m, 1h; docker only) limits by time; follow=true streams for a few seconds and returns what was collected.",
		Annotations: readOnly(),
	}, containerLogs)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "container_inspect",
		Description: "Inspect a container (full JSON). Secret-looking environment variables (passwords, tokens, keys, ...) are redacted unless CONTAINER_MCP_EXPOSE_ENV is set on the host.",
		Annotations: readOnly(),
	}, containerInspect)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "container_stats",
		Description: "One-shot resource usage snapshot (JSON) for a container, or all running containers when name is empty.",
		Annotations: readOnly(),
	}, containerStats)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "image_list",
		Description: "List local images. format=table (default)|json.",
		Annotations: readOnly(),
	}, imageList)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "doctor",
		Description: "Show the backend runtime status (docker info / container system status) and the effective configuration: allowed roots and mounts, image allow-list, env-inherit list, modes, bind mount points.",
		Annotations: readOnly(),
	}, doctor)

	if !readOnlyMode() {
		mcp.AddTool(server, &mcp.Tool{
			Name: "image_build",
			Description: `Build an image from a build context directory (Dockerfile or Containerfile inside it).
context and dockerfile must stay inside CONTAINER_MCP_ALLOWED_ROOTS when set (paths under a --bind mount point are always allowed); paths are translated through --bind first.
dockerfile is either absolute (translated to the host view) or relative to the context directory (default: Dockerfile, then Containerfile, at the context root).
tags (repeatable), buildArgs (key=value; a bare key would inherit a host variable and is rejected unless allow-listed in CONTAINER_MCP_ENV_INHERIT), target, platform (os/arch[/variant]), noCache, pull, quiet.
Builds can take many minutes and may outlive the MCP client's own tool-call timeout (the server waits up to 15); when they do, build a small base image and run the heavy steps inside a detached container (container_run detach=true, then container_exec).`,
		}, imageBuild)
		mcp.AddTool(server, &mcp.Tool{
			Name: "container_run",
			Description: `Run a container from an image, optionally with a command override.
Security guardrails: host bind mounts (volumes/mounts with a host path source) are rejected unless the path is under CONTAINER_MCP_ALLOWED_MOUNTS and never if under a sensitive host path (/, /etc, /var/run, ~/.ssh, ...); named volumes are always fine. Bare env entries (-e KEY, which would inherit a host variable) are rejected unless the key is in CONTAINER_MCP_ENV_INHERIT; use KEY=VALUE. envFiles must be readable files inside CONTAINER_MCP_ALLOWED_ROOTS. network=host is rejected. When CONTAINER_MCP_ALLOWED_IMAGES is set, the image must match one of its prefixes.
platform (os/arch[/variant], e.g. linux/amd64 on an arm64 host) selects the image variant for multi-platform images.
Prefer detach=true for long-running services; a foreground run is bounded by a timeout and the container may keep running detached from the client.`,
		}, containerRun)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "container_exec",
			Description: "Execute a command inside a running container. env entries must be KEY=VALUE; a bare KEY would inherit a host environment variable and is rejected unless the key is allow-listed in CONTAINER_MCP_ENV_INHERIT. A foreground exec is bounded by a timeout and can outlive the MCP client's own tool-call timeout: for long commands, start them in the background writing output to a file under a bind mount (sh -c 'nohup cmd > /work/log 2>&1 &') and poll the file, or use container_logs.",
		}, containerExec)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "container_start",
			Description: "Start a stopped container.",
		}, containerStart)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "container_stop",
			Description: "Stop a running container gracefully; time is the seconds to wait before SIGKILL (default 10 docker / 5 container).",
		}, containerStop)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "container_rm",
			Description: "Remove a container. force=true removes it even while running.",
			Annotations: destructive(),
		}, containerRm)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "image_rm",
			Description: "Remove a local image. force=true removes it even if containers use it.",
			Annotations: destructive(),
		}, imageRm)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "container_create",
			Description: `Create a stopped container from an image without running it (same options as container_run minus detach/rm/interactive/tty, including platform); start it later with container_start. Same guardrails as container_run.`,
		}, containerCreate)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "image_pull",
			Description: `Pull an image into the local store without creating or starting anything, optionally limiting to one platform (os/arch[/variant]) of a multi-platform image. Same image allow-list as container_run (CONTAINER_MCP_ALLOWED_IMAGES).`,
		}, imagePull)
	}

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("server error: %v", err)
		os.Exit(1)
	}
}
