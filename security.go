package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// Path binding (--bind / CONTAINER_MCP_BIND)
// ---------------------------------------------------------------------------

// binds holds the path translations: the server runs on the host, while the
// calling agent may see the filesystem under different, container-mounted
// paths. Tool input paths (build contexts, mount sources, env files) are
// mapped container→host before any CLI invocation. Tool output is never
// rewritten.
var binds []pathBind

type pathBind struct{ from, to string }

// setBind adds path translations from a comma-separated list of mounts,
// each "/container[:/host]"; when the host side is omitted it defaults to the
// server's working directory.
func setBind(specs string) error {
	for spec := range strings.SplitSeq(specs, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		container, host, hasHost := strings.Cut(spec, ":")
		if container == "" {
			return fmt.Errorf("invalid --bind %q: empty container path", spec)
		}
		container, err := expandHome(container)
		if err != nil {
			return fmt.Errorf("invalid --bind %q: %w", spec, err)
		}
		if !filepath.IsAbs(container) {
			return fmt.Errorf("invalid --bind %q: container path must be absolute", spec)
		}
		if container, err = filepath.Abs(container); err != nil {
			return fmt.Errorf("invalid --bind %q: %w", spec, err)
		}
		switch {
		case hasHost && host != "":
			if host, err = expandHome(host); err != nil {
				return fmt.Errorf("invalid --bind %q: %w", spec, err)
			}
			if host, err = filepath.Abs(host); err != nil {
				return fmt.Errorf("invalid --bind %q: %w", spec, err)
			}
		default:
			host, _ = os.Getwd()
		}
		binds = append(binds, pathBind{from: container, to: canonicalPath(host)})
	}
	return nil
}

// canonicalPath resolves symlinks in p. The path may not exist yet (e.g. a
// fresh build context): the deepest existing ancestor is resolved and the
// non-existent tail appended verbatim. Paths are canonicalized before every
// policy check so that spellings like /var vs /private/var (macOS) cannot
// produce different verdicts or bypass a sensitive-path deny.
func canonicalPath(p string) string {
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	dir, file := filepath.Split(p)
	if dir == p || file == "" {
		return p
	}
	return filepath.Join(canonicalPath(dir), file)
}

// serverOptions announces active path translation in the MCP instructions.
// Only agent-side mount points are named: the instructions reach the agent's
// context and must not leak host-side paths.
func serverOptions() *mcp.ServerOptions {
	opts := &mcp.ServerOptions{}
	if len(binds) > 0 {
		roots := make([]string, 0, len(binds))
		for _, b := range binds {
			roots = append(roots, b.from)
		}
		// Multi-line on purpose: clients like pi render the first line alone
		// as the server summary in their system prompt.
		opts.Instructions = "Container MCP server; tool path arguments are transparently translated from the agent's view of the filesystem to the host view.\n" +
			"Mount points: " + strings.Join(roots, ", ") +
			". Always pass paths as you see them — build contexts, Dockerfiles, volume and mount sources, env files are all translated; you never need to construct host-side paths.\n" +
			"Paths under a mount point are trusted as build contexts, Dockerfiles, env files and bind-mount sources."
	}
	return opts
}

// translatePath maps an absolute path from the agent's view onto the host
// view. Paths outside every bound mount pass through unchanged.
func translatePath(abs string) string {
	for _, b := range binds {
		if abs == b.from || strings.HasPrefix(abs, b.from+string(filepath.Separator)) {
			return b.to + abs[len(b.from):]
		}
	}
	return abs
}

// hostPath resolves an input path to an absolute, canonical host-side path:
// expand ~, make absolute, translate through the binds, then resolve
// symlinks so every policy check sees one spelling of the same directory.
func hostPath(p string) (string, error) {
	p, err := expandHome(p)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return canonicalPath(translatePath(abs)), nil
}

func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p, nil
}

// ---------------------------------------------------------------------------
// Modes and allow-lists
// ---------------------------------------------------------------------------

// readOnlyMode reports whether CONTAINER_MCP_READ_ONLY restricts the server
// to read-only operations. When set, the write tools are not registered.
func readOnlyMode() bool {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_MCP_READ_ONLY"))); v {
	case "1", "true", "yes":
		return true
	}
	return false
}

// rejectFlag guards against flag injection: a value the caller intends as a
// positional (name, image, tag, ...) must never start with '-'.
func rejectFlag(name, value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s %q must not start with '-'", name, value)
	}
	return nil
}

func rejectFlags(name string, values []string) error {
	for _, v := range values {
		if err := rejectFlag(name, v); err != nil {
			return err
		}
	}
	return nil
}

// allowedRoots returns CONTAINER_MCP_ALLOWED_ROOTS as canonical absolute
// paths, or nil when unset (no confinement).
func allowedRoots() []string {
	v := os.Getenv("CONTAINER_MCP_ALLOWED_ROOTS")
	if v == "" {
		return nil
	}
	var roots []string
	for _, a := range filepath.SplitList(v) {
		if aAbs, err := filepath.Abs(a); err == nil {
			roots = append(roots, canonicalPath(aAbs))
		}
	}
	return roots
}

// isWorkspaceRoot reports whether abs lies under a bind target. Bind targets
// are explicitly configured by the operator as the agent's working area: the
// agent already owns that host data through its own mount, so paths there are
// trusted as build contexts, Dockerfiles, env files and bind-mount sources
// even when they fall under a sensitive prefix or outside CONTAINER_MCP_ALLOWED_ROOTS.
func isWorkspaceRoot(abs string) bool {
	for _, b := range binds {
		if abs == b.to || strings.HasPrefix(abs, b.to+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// checkWithinAllowedRoots requires an absolute host path to lie inside
// CONTAINER_MCP_ALLOWED_ROOTS when that variable is set. Applied to build
// contexts, Dockerfile paths and env files — the inputs that read host data.
// Bind targets are implicitly allowed: the operator pointed the agent there.
func checkWithinAllowedRoots(kind, abs string) error {
	if isWorkspaceRoot(abs) {
		return nil
	}
	roots := allowedRoots()
	if len(roots) == 0 {
		return nil
	}
	for _, r := range roots {
		if abs == r || strings.HasPrefix(abs, r+string(os.PathSeparator)) {
			return nil
		}
	}
	return fmt.Errorf("%s %s is outside CONTAINER_MCP_ALLOWED_ROOTS (configured roots: %s)", kind, abs, strings.Join(roots, string(os.PathListSeparator)))
}

// allowedMounts returns CONTAINER_MCP_ALLOWED_MOUNTS as canonical absolute
// host prefixes that may be used as bind-mount sources. When unset, host bind
// mounts are denied entirely (named volumes stay allowed): an agent running
// in a container must not be able to mount arbitrary host directories
// through this server.
func allowedMounts() []string {
	v := os.Getenv("CONTAINER_MCP_ALLOWED_MOUNTS")
	if v == "" {
		return nil
	}
	var roots []string
	for _, a := range filepath.SplitList(v) {
		if aAbs, err := filepath.Abs(a); err == nil {
			roots = append(roots, canonicalPath(aAbs))
		}
	}
	return roots
}

// deniedHostPaths are host prefixes that must never be mounted into a
// container or read as env files, even when they sit under an allowed mount
// root: they contain credentials, sockets or the whole system. Entries are
// canonicalized (e.g. /var/run → /private/var/run on macOS) so they match the
// canonical check paths. Home-relative entries are resolved against the
// server's home at startup.
func deniedHostPaths() []string {
	list := []string{
		"/etc", "/var/run", "/run", "/dev", "/proc", "/sys", "/boot",
		"/System", "/Library", "/private", "/opt",
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, rel := range []string{
			".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker",
			".container", ".config", ".local/share/keychains",
		} {
			list = append(list, filepath.Join(home, rel))
		}
	}
	for i, d := range list {
		list[i] = canonicalPath(d)
	}
	return list
}

// checkNotDenied rejects absolute host paths under a sensitive prefix.
// Bind targets are exempt: the operator explicitly designated them as the
// agent's working area.
func checkNotDenied(kind, abs string) error {
	if isWorkspaceRoot(abs) {
		return nil
	}
	for _, d := range deniedHostPaths() {
		if abs == d || strings.HasPrefix(abs, d+string(os.PathSeparator)) {
			return fmt.Errorf("%s %s is a sensitive host path and is always denied", kind, abs)
		}
	}
	return nil
}

// validateBindSource validates a host path used as a bind-mount source:
// never under a sensitive prefix, and only under CONTAINER_MCP_ALLOWED_MOUNTS
// when that variable is set (when unset, host bind mounts are refused).
func validateBindSource(raw string) error {
	abs, err := hostPath(raw)
	if err != nil {
		return fmt.Errorf("invalid mount source %q: %w", raw, err)
	}
	if isWorkspaceRoot(abs) {
		return nil
	}
	if err := checkNotDenied("mount source", abs); err != nil {
		return err
	}
	allowed := allowedMounts()
	if len(allowed) == 0 {
		return fmt.Errorf("host bind mount %s is denied: set CONTAINER_MCP_ALLOWED_MOUNTS to allow host paths (named volumes like name:/path are always allowed)", abs)
	}
	for _, r := range allowed {
		if abs == r || strings.HasPrefix(abs, r+string(os.PathSeparator)) {
			return nil
		}
	}
	return fmt.Errorf("mount source %s is outside CONTAINER_MCP_ALLOWED_MOUNTS (configured mounts: %s)", abs, strings.Join(allowed, string(os.PathListSeparator)))
}

// isHostPathLike reports whether a volume/mount source refers to a host path
// (absolute, relative or ~) rather than a named volume.
func isHostPathLike(s string) bool {
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "~")
}

// translateVolumeSpec rewrites the host-path source of a -v/--volume spec
// from the agent's view to the host view; named and anonymous volumes pass
// through unchanged. validateVolumeSpec checks the source through the same
// hostPath mapping, so what is validated is what the CLI receives.
func translateVolumeSpec(spec string) (string, error) {
	source, rest, ok := strings.Cut(spec, ":")
	if !ok || !isHostPathLike(source) {
		return spec, nil
	}
	host, err := hostPath(source)
	if err != nil {
		return "", fmt.Errorf("invalid volume source %q: %w", source, err)
	}
	return host + ":" + rest, nil
}

// translateMountSpec rewrites the source= field of a --mount spec from the
// agent's view to the host view; tmpfs and named-volume mounts pass through
// unchanged. Pairs other than source= are preserved verbatim.
func translateMountSpec(spec string) (string, error) {
	pairs := strings.Split(spec, ",")
	for i, pair := range pairs {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k != "source" || !isHostPathLike(v) {
			continue
		}
		host, err := hostPath(v)
		if err != nil {
			return "", fmt.Errorf("invalid mount source %q: %w", v, err)
		}
		pairs[i] = "source=" + host
	}
	return strings.Join(pairs, ","), nil
}

// validateVolumeSpec validates a -v/--volume spec. Named volumes
// (name:/dest) pass; host paths go through validateBindSource; an anonymous
// volume (/dest) is a container path and passes.
func validateVolumeSpec(spec string) error {
	if err := rejectFlag("volume", spec); err != nil {
		return err
	}
	parts := strings.Split(spec, ":")
	if len(parts) < 2 {
		// Anonymous volume: /dest only, nothing mounted from the host.
		return nil
	}
	source := parts[0]
	if !isHostPathLike(source) {
		// Named volume.
		return rejectFlag("volume name", source)
	}
	return validateBindSource(source)
}

// validateMountSpec validates a --mount spec (type=...,source=...,target=...).
// bind mounts and named-volume mounts with a path-like source are checked;
// tmpfs mounts carry no host data.
func validateMountSpec(spec string) error {
	if err := rejectFlag("mount", spec); err != nil {
		return err
	}
	kv := map[string]string{}
	for pair := range strings.SplitSeq(spec, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			// Both CLIs spell the read-only toggle as a bare `readonly` field.
			if pair == "readonly" {
				kv["readonly"] = ""
				continue
			}
			return fmt.Errorf("invalid mount spec %q: expected key=value pairs", spec)
		}
		kv[k] = v
	}
	switch kv["type"] {
	case "tmpfs":
		return nil
	case "bind", "volume", "":
		src := kv["source"]
		if src == "" || !isHostPathLike(src) {
			return nil
		}
		return validateBindSource(src)
	default:
		return fmt.Errorf("unsupported mount type %q", kv["type"])
	}
}

// envKeyPattern is the shape a valid environment variable name must have.
var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envInheritAllowList returns CONTAINER_MCP_ENV_INHERIT: the keys a bare
// `-e KEY` entry may name. A bare key makes the container inherit that
// variable from the *host* environment, which is the main secret-leak vector
// of this server, so the list is empty by default.
func envInheritAllowList() map[string]bool {
	v := os.Getenv("CONTAINER_MCP_ENV_INHERIT")
	out := map[string]bool{}
	for k := range strings.SplitSeq(v, ",") {
		if k = strings.TrimSpace(k); k != "" {
			out[k] = true
		}
	}
	return out
}

// validateEnvEntry validates one -e entry. KEY=VALUE is explicit data from
// the caller and always fine; a bare KEY would inherit a host variable and
// is only accepted when allow-listed in CONTAINER_MCP_ENV_INHERIT.
func validateEnvEntry(entry string) error {
	if err := rejectFlag("env", entry); err != nil {
		return err
	}
	key, _, hasValue := strings.Cut(entry, "=")
	if !envKeyPattern.MatchString(key) {
		return fmt.Errorf("invalid env entry %q: bad variable name", entry)
	}
	if !hasValue && !envInheritAllowList()[key] {
		return fmt.Errorf("env entry %q would inherit a host environment variable; pass KEY=VALUE instead (or allow-list the key in CONTAINER_MCP_ENV_INHERIT)", entry)
	}
	return nil
}

func validateEnvList(entries []string) error {
	for _, e := range entries {
		if err := validateEnvEntry(e); err != nil {
			return err
		}
	}
	return nil
}

// validateEnvFile validates an --env-file path: it reads host data, so it
// must be an existing regular file inside CONTAINER_MCP_ALLOWED_ROOTS (when
// set) and never under a sensitive host path.
func validateEnvFile(raw string) error {
	abs, err := hostPath(raw)
	if err != nil {
		return fmt.Errorf("invalid env file %q: %w", raw, err)
	}
	if err := checkNotDenied("env file", abs); err != nil {
		return err
	}
	if err := checkWithinAllowedRoots("env file", abs); err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("env file %s: %w", abs, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("env file %s is not a regular file", abs)
	}
	return nil
}

// allowedImagePrefixes returns CONTAINER_MCP_ALLOWED_IMAGES: when set, the
// image passed to container_run must start with one of these prefixes.
func allowedImagePrefixes() []string {
	v := os.Getenv("CONTAINER_MCP_ALLOWED_IMAGES")
	if v == "" {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// validateImage validates the image reference for container_run.
func validateImage(image string) error {
	if image == "" {
		return errors.New("image is required")
	}
	if err := rejectFlag("image", image); err != nil {
		return err
	}
	for _, p := range allowedImagePrefixes() {
		if strings.HasPrefix(image, p) {
			return nil
		}
	}
	if prefixes := allowedImagePrefixes(); len(prefixes) > 0 {
		return fmt.Errorf("image %q does not match any CONTAINER_MCP_ALLOWED_IMAGES prefix", image)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Output redaction
// ---------------------------------------------------------------------------

// sensitiveEnvKey matches environment variable names whose values must not
// be echoed back to the agent (inspect output, ...).
var sensitiveEnvKey = regexp.MustCompile(`(?i)(passw|secret|token|credential|api[_-]?key|private[_-]?key|access[_-]?key|auth)`)

// redactEnv walks decoded JSON and redacts the values of secret-looking
// entries in any "Env" list (docker and Apple inspect both expose the
// container environment under Config.Env). Enabled unless
// CONTAINER_MCP_EXPOSE_ENV is set.
func redactEnv(node any) {
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			if k == "Env" {
				if list, ok := v.([]any); ok {
					for i, item := range list {
						s, ok := item.(string)
						if !ok {
							continue
						}
						key, _, _ := strings.Cut(s, "=")
						if sensitiveEnvKey.MatchString(key) {
							list[i] = key + "=[REDACTED]"
						}
					}
				}
				continue
			}
			redactEnv(v)
		}
	case []any:
		for _, item := range n {
			redactEnv(item)
		}
	}
}

// redactEnvJSON redacts sensitive env values in raw inspect JSON. If the
// output is not JSON it is returned unchanged.
func redactEnvJSON(raw string) string {
	if strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_MCP_EXPOSE_ENV"))) == "1" ||
		strings.EqualFold(os.Getenv("CONTAINER_MCP_EXPOSE_ENV"), "true") {
		return raw
	}
	var node any
	if err := json.Unmarshal([]byte(raw), &node); err != nil {
		return raw
	}
	redactEnv(node)
	out, err := json.Marshal(node)
	if err != nil {
		return raw
	}
	return string(out)
}
