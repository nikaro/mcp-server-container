# container-mcp-server

An MCP (Model Context Protocol) server that exposes container management —
build, run, list, logs, exec, start/stop/remove — as tools, written in Go on the
official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

It works with both the **Docker** CLI (`docker`) and **Apple Container** CLI
(`container`). Every operation shells out to the real CLI, so behavior matches
the command line exactly. The backend is selected with `--runtime` /
`CONTAINER_MCP_RUNTIME` (`docker` | `container` | `auto`; `auto` picks the
first of `docker`, `container` found on `PATH`).

Scope is deliberately containers only: no compose, swarm, registry management,
networks or volumes administration.

## Why / threat model

The typical setup: the agent runs inside a container with its file tools
confined to it, while this MCP server runs **on the host**, where the container
service is reachable. That split is what makes the security controls below
necessary: without them, the agent could mount the host root into a container,
or inherit host environment variables into one, and read host secrets back
through logs/exec/inspect.

## Security

All arguments are passed as a real argv (no shell), and `-`-prefixed positionals
(names, images, tags, publish/label specs, ...) are rejected. The command
payload itself is the exception: it is appended after the image or container
name verbatim, with no end-of-options separator (docker CLI >= 29 and the Apple
container CLI both pass `--` through into the guest argv), so compound commands
like `sh -c` work. Paths are canonicalized (symlinks resolved) before every
policy check, so the same directory always gets the same verdict under any
spelling. On top of that:

- **Host bind mounts are denied by default.** `-v /host/path:/x` and
  `--mount type=bind,source=/host/path,...` are rejected unless the source is
  under `CONTAINER_MCP_ALLOWED_MOUNTS` or under a `--bind` target (see
  _Workspace trust_ below). Named volumes (`name:/path`) and anonymous volumes
  are always allowed. On top of the allow-list, sensitive host paths (`/etc`,
  `/var/run` incl. the docker socket, `/dev`, `/proc`, `/System`, `~/.ssh`,
  `~/.gnupg`, `~/.aws`, `~/.docker`, `~/.container`, ...) are **always** denied,
  even inside an allowed root.
- **No host environment inheritance.** A bare `-e KEY` (or `--build-arg KEY`)
  would copy a host variable into the container; it is rejected unless the key
  is explicitly allow-listed in `CONTAINER_MCP_ENV_INHERIT`. Use `KEY=VALUE`.
  `--env-file` paths must be regular files inside `CONTAINER_MCP_ALLOWED_ROOTS`
  (when set) and never under a sensitive path.
- **No host-namespace escape hatches.** The typed argv never emits
  `--privileged`, `--pid/--userns/--ipc=host`, `--cap-add=ALL`,
  `--publish-socket`, `--ssh` or `--virtualization`, and `network: "host"` is
  rejected.
- **Inspect redaction.** `container_inspect` redacts the values of
  secret-looking environment variables (`*password*`, `*secret*`, `*token*`,
  `*credential*`, `*api-key*`, `*auth*`, ...) unless
  `CONTAINER_MCP_EXPOSE_ENV=true` is set on the host.
- **Image allow-list.** With `CONTAINER_MCP_ALLOWED_IMAGES` set, `container_run`
  only accepts images matching one of the prefixes.
- **Read-only mode.** `CONTAINER_MCP_READ_ONLY=true` registers only the
  read-only tools (list, logs, inspect, stats, image list).
- **Build confinement.** Build contexts and Dockerfile paths must stay inside
  `CONTAINER_MCP_ALLOWED_ROOTS` when set (bind targets are exempt, see
  _Workspace trust_ below).
- **Workspace trust.** The host side of every `--bind` mount is treated as the
  agent's own working area: paths under it may be used as build contexts,
  Dockerfiles, env files and bind-mount sources even when they sit under a
  sensitive prefix or outside `CONTAINER_MCP_ALLOWED_ROOTS`. The rationale: the
  agent already owns that data through its own filesystem mount, so the
  container tools add no new capability. The opt-out is simple — don't bind it.
- **Output is capped** (100 KB, `truncated` flag in the result) so a chatty
  container cannot flood the agent's context.

## Prerequisites

- Go >= 1.26 (to build)
- `docker` or `container` (Apple Container) on `PATH` at runtime

## Installation

```bash
git clone <this-repo-url> mcp-server-container
cd mcp-server-container
go build -o container-mcp-server .
```

## Usage

The server speaks MCP over stdio:

```bash
./container-mcp-server --runtime auto
```

Register it in your MCP client:

```json
{
  "mcpServers": {
    "container": {
      "command": "/path/to/container-mcp-server",
      "args": [
        "--runtime",
        "container",
        "--bind",
        "/workspace:~/Developer/myproject"
      ],
      "env": {
        "CONTAINER_MCP_ALLOWED_MOUNTS": "/Users/me/Developer",
        "CONTAINER_MCP_ALLOWED_ROOTS": "/Users/me/Developer",
        "CONTAINER_MCP_ALLOWED_IMAGES": "nginx:,myorg/"
      }
    }
  }
}
```

### Tools

- **Read**: `container_list` (`all`, `format`), `container_logs` (`name`, `tail`
  default 200, `since` docker-only, `follow`), `container_inspect` (env
  redacted), `container_stats` (`name` optional), `image_list` (`format`),
  `doctor` (backend runtime status + effective configuration)
- **Write**: `image_build` (`context`, `dockerfile` — absolute (translated) or
  relative to the context directory, `tags`, `buildArgs`, `target`, `platform`,
  `noCache`, `pull`, `quiet`), `container_run` (`image`, `name`, `command`,
  `detach`, `rm`, `env`, `envFiles`, `volumes`, `mounts`, `publish`, `workdir`,
  `user`, `entrypoint`, `cpus`, `memory`, `network`, `labels`, `readOnly`,
  `platform`, `interactive`, `tty`), `container_create` (same as `container_run`
  minus `detach`/`rm`/`interactive`/`tty`; creates it stopped), `container_exec`
  (`name`, `command`, `detach`, `env`, `workdir`, `user`, `interactive`, `tty`),
  `container_start`, `container_stop` (`time`), `container_rm` (`force`),
  `image_pull` (`image`, `platform`), `image_rm` (`force`)

Prefer `detach=true` for long-running services; a foreground `container_run` is
bounded by a 2-minute timeout (the container may keep running detached from the
client). Builds get a 15-minute timeout — but note that MCP clients often time
out individual tool calls much sooner; when a build does not fit, build a small
base image and run the heavy steps inside a detached container
(`container_run detach=true`, then `container_exec`).

## Configuration

| Variable                       | Description                                                                                                         | Default                    |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------- | -------------------------- |
| `CONTAINER_MCP_RUNTIME`        | `--runtime` equivalent: `docker` \| `container` \| `auto`                                                           | `auto`                     |
| `CONTAINER_MCP_READ_ONLY`      | `true`/`1`/`yes`: expose only read-only tools                                                                       | unset (all tools)          |
| `CONTAINER_MCP_BIND`           | `--bind` equivalent: `/container/path[:/host/path]` translation, comma-separated, see below                         | unset (no translation)     |
| `CONTAINER_MCP_ALLOWED_ROOTS`  | `os.PathListSeparator`-separated host roots; build contexts, Dockerfiles and env files must stay inside it when set | unset (no confinement)     |
| `CONTAINER_MCP_ALLOWED_MOUNTS` | host path prefixes allowed as bind-mount sources; unset = no host bind mounts at all                                | unset (host mounts denied) |
| `CONTAINER_MCP_ALLOWED_IMAGES` | comma-separated image prefixes accepted by `container_run`                                                          | unset (all images)         |
| `CONTAINER_MCP_ENV_INHERIT`    | comma-separated env keys a bare `-e KEY` / `--build-arg KEY` may inherit from the host                              | unset (inheritance denied) |
| `CONTAINER_MCP_EXPOSE_ENV`     | `true`/`1`: disable env redaction in `container_inspect`                                                            | unset (redaction on)       |

### Path binding

When the calling agent runs in a container that mounts the host filesystem under
a different path (e.g. `/workspace` vs `~/Developer/myproject`), set a binding
so every tool input path is translated transparently — build contexts,
Dockerfiles, env files, and the host side of `volumes`/`mounts` specs:

```bash
container-mcp-server --bind "/workspace:~/Developer/myproject"
```

`CONTAINER_MCP_ALLOWED_ROOTS` / `CONTAINER_MCP_ALLOWED_MOUNTS` are applied
_after_ translation, i.e. they list host-side paths. The host side of a binding
is implicitly trusted (see _Workspace trust_ in the Security section): the
natural `write Dockerfile → image_build .` workflow works without listing the
session directory in any allow-list. When a binding is active, the server
announces the translation (naming only agent-side mount points) in its MCP
`instructions`. The `doctor` tool reports the effective policy — runtime status,
allow-lists, modes — so an agent can inspect it instead of probing with failing
calls.

## Testing

```bash
go test ./...
```

The test suite covers argv pinning for both backends (including dash-prefixed
command passthrough, create and pull), env-inheritance and bind-mount allow/deny
rules (including sensitive host paths), symlink canonicalization, workspace
trust, policy error messages, image allow-listing, path translation, and inspect
env redaction.

## Contributing

Open an issue or a pull request. Keep changes small, run `go vet ./...` and
`go test ./...` before submitting.
