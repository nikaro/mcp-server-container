package main

import (
	"encoding/json"
	"fmt"
	"os"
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
