package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRejectFlag(t *testing.T) {
	if err := rejectFlag("name", "--privileged"); err == nil {
		t.Fatal("expected rejection of value starting with '-'")
	}
	if err := rejectFlag("name", "web"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateEnvEntry(t *testing.T) {
	t.Setenv("CONTAINER_MCP_ENV_INHERIT", "LANG,PATH")

	if err := validateEnvEntry("FOO=bar"); err != nil {
		t.Fatalf("KEY=VALUE should be accepted: %v", err)
	}
	if err := validateEnvEntry("LANG"); err != nil {
		t.Fatalf("allow-listed bare key should be accepted: %v", err)
	}
	if err := validateEnvEntry("AWS_SECRET_ACCESS_KEY"); err == nil {
		t.Fatal("bare key not in the allow-list must be rejected (host env inheritance)")
	}
	if err := validateEnvEntry("-e FOO"); err == nil {
		t.Fatal("flag-like env entry must be rejected")
	}
	if err := validateEnvEntry("1BAD=x"); err == nil {
		t.Fatal("invalid variable name must be rejected")
	}
}

func TestValidateVolumeSpec(t *testing.T) {
	// Named volumes and anonymous volumes are always fine.
	for _, spec := range []string{"data:/data", "anon-{uuid}:/data", "/data"} {
		if err := validateVolumeSpec(spec); err != nil {
			t.Fatalf("%q should be allowed: %v", spec, err)
		}
	}

	// Host bind mounts are denied by default...
	if err := validateVolumeSpec("/Users/me/project:/work"); err == nil {
		t.Fatal("host bind mount must be denied when CONTAINER_MCP_ALLOWED_MOUNTS is unset")
	}

	// ...allowed under an allowed mount root...
	t.Setenv("CONTAINER_MCP_ALLOWED_MOUNTS", "/Users/me/project")
	if err := validateVolumeSpec("/Users/me/project:/work"); err != nil {
		t.Fatalf("allowed host mount rejected: %v", err)
	}

	// ...but sensitive paths stay denied even inside an allowed root...
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONTAINER_MCP_ALLOWED_MOUNTS", home)
	if err := validateVolumeSpec(home + "/.ssh:/keys"); err == nil {
		t.Fatal("~/.ssh must stay denied even under an allowed mount root")
	}

	// ...and paths outside every allowed root are denied.
	if err := validateVolumeSpec("/etc:/host-etc"); err == nil {
		t.Fatal("path outside allowed mounts must be denied")
	}
}

func TestValidateMountSpec(t *testing.T) {
	t.Setenv("CONTAINER_MCP_ALLOWED_MOUNTS", "/srv/data")

	if err := validateMountSpec("type=tmpfs,target=/scratch"); err != nil {
		t.Fatalf("tmpfs mount should be allowed: %v", err)
	}
	if err := validateMountSpec("type=volume,source=cache,target=/cache"); err != nil {
		t.Fatalf("named volume mount should be allowed: %v", err)
	}
	if err := validateMountSpec("type=bind,source=/srv/data,target=/data"); err != nil {
		t.Fatalf("allowed bind mount should be allowed: %v", err)
	}
	if err := validateMountSpec("type=bind,source=/var/run/docker.sock,target=/sock"); err == nil {
		t.Fatal("docker socket bind must always be denied")
	}
	if err := validateMountSpec("type=nonsense,target=/x"); err == nil {
		t.Fatal("unknown mount type must be rejected")
	}
}

func TestValidateImage(t *testing.T) {
	if err := validateImage("nginx:latest"); err != nil {
		t.Fatalf("image should be allowed by default: %v", err)
	}
	if err := validateImage("--privileged"); err == nil {
		t.Fatal("flag-like image must be rejected")
	}
	t.Setenv("CONTAINER_MCP_ALLOWED_IMAGES", "nginx:,myorg/")
	if err := validateImage("nginx:1.27"); err != nil {
		t.Fatalf("allow-listed prefix should pass: %v", err)
	}
	if err := validateImage("redis:latest"); err == nil {
		t.Fatal("image outside allowed prefixes must be rejected")
	}
}

func TestTranslatePath(t *testing.T) {
	binds = []pathBind{{from: "/workspace", to: "/Users/me/project"}}
	defer func() { binds = nil }()

	if got := translatePath("/workspace/app/main.go"); got != "/Users/me/project/app/main.go" {
		t.Fatalf("unexpected translation: %q", got)
	}
	// Prefix must match a path boundary, not a string prefix.
	if got := translatePath("/workspace2/x"); got != "/workspace2/x" {
		t.Fatalf("non-mount path must pass through: %q", got)
	}
}

func TestRedactEnvJSON(t *testing.T) {
	t.Setenv("CONTAINER_MCP_EXPOSE_ENV", "")
	raw := `[{"Config":{"Env":["PATH=/usr/bin","AWS_SECRET_ACCESS_KEY=abc123","PLAIN=ok"]}}]`
	out := redactEnvJSON(raw)

	var decoded []map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("redacted output is not valid JSON: %v", err)
	}
	env := decoded[0]["Config"].(map[string]any)["Env"].([]any)
	joined := fmt.Sprint(env)
	if !strings.Contains(joined, "AWS_SECRET_ACCESS_KEY=[REDACTED]") {
		t.Fatalf("secret value should be redacted, got: %v", env)
	}
	if strings.Contains(out, "abc123") {
		t.Fatal("secret value leaked into output")
	}
	if !strings.Contains(joined, "PLAIN=ok") {
		t.Fatalf("non-sensitive value should pass through, got: %v", env)
	}

	// Non-JSON output passes through unchanged.
	if got := redactEnvJSON("not json"); got != "not json" {
		t.Fatalf("non-JSON should pass through, got %q", got)
	}

	// CONTAINER_MCP_EXPOSE_ENV disables redaction.
	t.Setenv("CONTAINER_MCP_EXPOSE_ENV", "true")
	if got := redactEnvJSON(raw); !strings.Contains(got, "abc123") {
		t.Fatal("EXPOSE_ENV=true should leave output untouched")
	}
}

func TestCanonicalPath(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	if got := canonicalPath(link); got != real {
		t.Fatalf("canonicalPath(%q) = %q, want %q", link, got, real)
	}
	// A not-yet-existing leaf still resolves through the symlinked ancestor.
	got := canonicalPath(filepath.Join(link, "sub", "ctx"))
	if want := filepath.Join(real, "sub", "ctx"); got != want {
		t.Fatalf("canonicalPath of non-existent leaf = %q, want %q", got, want)
	}
}

// TestSymlinkedPathsConverge pins the fix for the inconsistent/bypassable
// sensitive-path check: the same directory reachable through a symlink must
// produce the same policy verdict under every spelling.
func TestSymlinkedPathsConverge(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "view")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	binds = nil

	// hostPath canonicalizes both spellings onto one path.
	realHost, err := hostPath(real)
	if err != nil {
		t.Fatal(err)
	}
	linkHost, err := hostPath(link)
	if err != nil {
		t.Fatal(err)
	}
	if realHost != linkHost {
		t.Fatalf("spellings must converge: %q vs %q", realHost, linkHost)
	}

	// An allowed root configured through the symlinked spelling also covers
	// the real path, and vice versa.
	t.Setenv("CONTAINER_MCP_ALLOWED_ROOTS", link)
	for _, p := range []string{realHost, linkHost} {
		if err := checkWithinAllowedRoots("ctx", p); err != nil {
			t.Errorf("path %q rejected under symlinked root: %v", p, err)
		}
	}
	t.Setenv("CONTAINER_MCP_ALLOWED_ROOTS", real)
	for _, p := range []string{realHost, linkHost} {
		if err := checkWithinAllowedRoots("ctx", p); err != nil {
			t.Errorf("path %q rejected under real root: %v", p, err)
		}
	}

	// Outside every root, both spellings are rejected identically.
	t.Setenv("CONTAINER_MCP_ALLOWED_ROOTS", filepath.Join(base, "elsewhere"))
	for _, p := range []string{realHost, linkHost} {
		if err := checkWithinAllowedRoots("ctx", p); err == nil {
			t.Errorf("path %q outside all roots must be rejected", p)
		}
	}
}

// TestWorkspaceBindTargetTrusted covers the implicit trust rule: paths under
// a --bind target are the agent's own working area, so they pass the
// sensitive-path deny and the allowed-roots/allowed-mounts confinement
// regardless of configuration.
func TestWorkspaceBindTargetTrusted(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "session")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	binds = []pathBind{{from: "/workspace", to: canonicalPath(ws)}}
	defer func() { binds = nil }()

	// A root that deliberately excludes the workspace.
	t.Setenv("CONTAINER_MCP_ALLOWED_ROOTS", filepath.Join(base, "allowed"))
	if err := os.MkdirAll(filepath.Join(base, "allowed"), 0o755); err != nil {
		t.Fatal(err)
	}

	// No ALLOWED_MOUNTS: host mounts outside the workspace stay denied.
	t.Setenv("CONTAINER_MCP_ALLOWED_MOUNTS", "")

	wsCtx, err := hostPath("/workspace/ctx")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkNotDenied("build context", wsCtx); err != nil {
		t.Errorf("workspace path must pass the sensitive-path deny: %v", err)
	}
	if err := checkWithinAllowedRoots("build context", wsCtx); err != nil {
		t.Errorf("workspace path must pass allowed-roots: %v", err)
	}
	if err := validateBindSource("/workspace/ctx"); err != nil {
		t.Errorf("workspace mount source must be allowed: %v", err)
	}

	// Outside the workspace the rules still bite.
	other, err := hostPath(filepath.Join(base, "other"))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkWithinAllowedRoots("build context", other); err == nil {
		t.Error("non-workspace path outside allowed roots must be rejected")
	}
	if err := validateBindSource(other); err == nil {
		t.Error("non-workspace mount source without ALLOWED_MOUNTS must be rejected")
	}
}

func TestConfigReport(t *testing.T) {
	cli = backendContainer
	t.Setenv("CONTAINER_MCP_ALLOWED_ROOTS", "/srv/root1:/srv/root2")
	t.Setenv("CONTAINER_MCP_READ_ONLY", "true")
	binds = []pathBind{{from: "/workspace", to: "/tmp/session"}}
	defer func() { binds = nil }()

	out := configReport()
	for _, want := range []string{
		"backend: container",
		"read-only mode: true",
		"bind mounts (agent view): /workspace",
		"allowed roots: /srv/root1:/srv/root2",
		"allowed mounts: (unset)",
		"allowed images: (unset)",
		"expose env: false",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("config report missing %q:\n%s", want, out)
		}
	}
	// Host-side bind paths stay hidden.
	if strings.Contains(out, "/tmp/session") {
		t.Error("config report must not leak host-side bind paths")
	}
}
