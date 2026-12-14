package agent

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MinVersions defines the minimum required CLI version for each agent type.
// Versions below these will be rejected during daemon registration.
//
// Most entries below name a protocol or capability the backend speaks through,
// so an older CLI simply cannot serve a task. The opencode entry is the one
// exception and is explained at its line: that CLI works fine, it damages the
// host it runs on.
var MinVersions = map[string]string{
	"antigravity": "1.1.10", // stream-json usage plus reliable headless --model selection
	"claude":      "2.0.0",
	"codex":       "0.100.0",   // app-server --listen stdio:// added in 0.100.0
	"copilot":     "1.0.0",     // --output-format json envelope stable from 1.0.x
	"grok":        "0.2.89",    // ACP + authenticate/session-load/set_model/MCP and --effort thinking flag
	"qwen":        "0.20.0",    // stream-json protocol captured and verified against Qwen Code 0.20.0
	"droid":       "1.8.0",     // native exec stream-json envelope verified against the official executable
	"dim":         "0.3.10",    // cross-run session/load: per-process lock releases on graceful exit
	"mcode":       "0.1.2",     // ACP v1 session/new, prompt, MCP capability forwarding
	"muse":        "1.4.10",    // MSP stable surface: session/start, turn/start, item stream
	"devin":       "3000.3.22", // devin acp --model was introduced in 3000.3.22
	"zeroclaw":    "0.8.0",     // persistent ACP sessions and session/resume were added in 0.8.0
	"zcode":       "0.16.0",    // native NDJSON app-server protocol
	// opencode: honors TMPDIR/TMP/TEMP from 1.1.54. Earlier builds ignore all
	// three when their embedded Bun runtime extracts a native module, writing
	// into the shared system temp dir whatever the daemon exports — one 4-8 MB
	// module per successful run, under a fresh non-content-addressed name, never
	// removed. The per-task temp dir cannot contain that, and deleting by
	// filename in a shared /tmp is not safe, so refusing the CLI is the only
	// place we can stop it. See #8392: ~2,960 files, 11.16 GiB, root at 99%.
	"opencode": "1.1.54",
	// opencode2 is the 2.x runtime identity. 2.0.0 is the contract it claims
	// (see opencodeUsesV2Contract), so a 1.x binary registered under it is
	// refused rather than launched with argv it does not understand.
	"opencode2": "2.0.0",
}

// MinQuickCreateCLIVersion gates the agent-create (quick-create) flow against
// the multica CLI version reported by the daemon at registration time. The
// quick-create prompt that the agent runs depends on CLI behavior introduced
// after this version (attachment URL handling, quick-create attachment
// binding, no-retry semantics on `multica issue create` failure — see PR
// #1851); older daemons would either double-create issues or mishandle pasted
// screenshot URLs. Treated as a hard requirement: missing / unparsable / below
// this threshold all fail closed.
const MinQuickCreateCLIVersion = "0.2.21"

// MinQuickCreateFieldsCLIVersion is the first daemon release that carries
// explicit quick-create priority and due-date fields from the claim response
// into the generated issue-create prompt. Basic quick-create remains on the
// older floor above; only requests using these optional fields need this gate.
const MinQuickCreateFieldsCLIVersion = "0.4.3"

// MinLocalWorktreeCLIVersion is the release that first shipped
// execution_mode=worktree for local_directory resources (MUL-5707).
//
// NOTHING GATES ON THIS. It is a display value: the number shown in the 422
// payload and the UI hint so a user knows roughly which release to update to.
// The gates themselves read protocol.DaemonCapabilityLocalWorktreeV1, which
// the daemon advertises only when it actually implements the mode.
//
// It stopped being a gate because it could not be one. A daemon without the
// implementation does not lose a field — it runs the task IN PLACE, editing the
// working copy the user asked to isolate. Version strings cannot answer that:
// CheckMinCLIVersionFor exempts git-describe dev builds so `make daemon` stays
// unblocked, and a v0.4.23-era daemon reporting "v0.4.21-24-gcd3c0bb89" sailed
// through the floor and ran two tasks in the user's own directory.
const MinLocalWorktreeCLIVersion = "0.4.24"

// Errors returned by CheckMinCLIVersion. Callers branch on these to surface
// "needs upgrade" vs "version not reported" with the right user message.
var (
	ErrCLIVersionMissing = errors.New("multica CLI version not reported by daemon")
	ErrCLIVersionTooOld  = errors.New("multica CLI version is below required minimum")
)

// devDescribeRe matches the `git describe --tags --always --dirty` output for
// a build past the latest tag, e.g. `v0.2.15-235-gdaf0e935` (optionally with a
// trailing `-dirty`). Daemons built from source (Makefile `make build` / `make
// daemon`) report this shape; tagged releases are bare semver. Treating dev-
// described daemons as OK keeps `make daemon` unblocked without weakening the
// gate for staging or production users running stale stable releases.
var devDescribeRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+-\d+-g[0-9a-fA-F]+`)

// CheckMinCLIVersion returns nil when `detected` parses as ≥ minimum. Returns
// ErrCLIVersionMissing for empty or unparsable input, and ErrCLIVersionTooOld
// when parsable but below the minimum. The caller can check for these
// sentinel errors with errors.Is to drive the response shape.
//
// Dev-built daemons (git-describe shape) always pass — the version string
// itself is the shared signal, so the modal pre-check and this server gate
// agree by construction without needing to compare separate env flags.
func CheckMinCLIVersion(detected string) error {
	return CheckMinCLIVersionFor(detected, MinQuickCreateCLIVersion)
}

// CheckMinCLIVersionFor applies the quick-create version policy against a
// caller-provided capability floor. It preserves the dev-build exemption so
// feature-specific server and frontend gates agree with the base gate.
func CheckMinCLIVersionFor(detected, minimum string) error {
	d := strings.TrimSpace(detected)
	if d == "" {
		return ErrCLIVersionMissing
	}
	if devDescribeRe.MatchString(d) {
		return nil
	}
	parsed, err := parseSemver(d)
	if err != nil {
		return ErrCLIVersionMissing
	}
	min, err := parseSemver(minimum)
	if err != nil {
		// Misconfiguration in the constant itself — fail closed as missing.
		return ErrCLIVersionMissing
	}
	if parsed.lessThan(min) {
		return ErrCLIVersionTooOld
	}
	return nil
}

// semver holds a parsed semantic version (major.minor.patch).
type semver struct {
	Major, Minor, Patch int
}

// SupportsTaskSupplement gates the resolved executable, including custom
// commands. Unknown versions must not advertise a capability they may lack.
func SupportsTaskSupplement(provider, version string) bool {
	var minimum string
	switch provider {
	case "pi":
		// Pi 1.4 RPC reports authoritative prompt/steer dispositions.
		minimum = "1.4.0"
	case "codex":
		// v0.100.0 exposes turn/steer with the expectedTurnId precondition.
		minimum = "0.100.0"
	case "claude":
		// 2.1.110 fixes PreToolUse additionalContext being lost on tool failure.
		// https://github.com/anthropics/claude-code/blob/main/CHANGELOG.md
		minimum = "2.1.110"
	case "grok":
		// Grok Build 1.0.14 supports atomic delivery of in-turn interjections
		// through its x.ai/interject ACP extension.
		minimum = "1.0.14"
	case "kiro":
		// 2.33.0 is the oldest kiro-cli verified to fold `_session/steer`
		// into the running ACP turn (queued, then injected at the next
		// tool/message boundary of the same session/prompt).
		minimum = "2.33.0"
	case "antigravity":
		// 1.4.8 is the oldest agy verified to append PreInvocation injectSteps
		// userMessage entries to the running turn and to report each as a
		// user_input step on the stream-json output.
		minimum = "1.4.8"
	case "cursor":
		// 2026.10.14 is the oldest build verified to forward postToolUse
		// additional_context into the model turn in --print mode.
		minimum = "2026.10.14"
	case "dsh":
		// 0.2.1 is the floor the private Multica runtime bridge itself demands
		// (its engines field), so a dsh below it cannot carry the bridge that
		// implements answer delivery. The bridge version, not the CLI version,
		// decides at runtime whether answers are actually writable: an older
		// bridge never advertises `questions` in its ready frame and the dsh
		// backend refuses the supplement without touching stdin (M-109).
		minimum = "0.2.1"
	case "hermes":
		// 0.22.3 is the oldest Hermes Agent whose gateway ACP answers `/steer`
		// with an acknowledgement and keeps late guidance inside the running
		// admission. The backend also requires the session to advertise the
		// command; jcode shares this provider and is gated out by the daemon.
		minimum = "0.22.3"
	case "mcode":
		// 0.7.4 is the oldest MCode verified to advertise `mcode/session/steer`
		// in initialize and to fold it into the admitted prompt turn: a real run
		// steered mid-turn answered {"mode": "steered"} and the turn's reply
		// carried the steered instruction.
		minimum = "0.7.4"
	default:
		return false
	}
	detected, err := parseSemver(version)
	floor, _ := parseSemver(minimum)
	return err == nil && !detected.lessThan(floor)
}

// taskMCPUnsupportedProviders names the providers that cannot carry
// daemon-injected MCP servers (the per-task overlay: saved agent config,
// remote broker, moct, ask/plan) and why. Unknown providers default to false
// (unsupported): a backend that neither consumes ExecOptions.McpConfig nor
// materialises it via an execenv preparer fails closed rather than silently
// dropping the run's tools.
//
//   - amp, droid reject managed MCP configuration outright (their Execute
//     fails closed on a non-null McpConfig).
//   - freebuff's only MCP path is the orchestrator's shared user config
//     ($HOME/.agents/mcp.json plus $HOME/.freebuff/mcp.json approvals);
//     overriding HOME would change git/ssh/tool behaviour, so per-run
//     delivery is unsupported until the orchestrator gains a per-profile or
//     per-thread option.
//   - copilot and muse never read McpConfig; a value saved for them would be
//     silently ignored.
//   - deveco reads no MCP yet (DEVECO_CONFIG_CONTENT plumbing deferred); the
//     UI hides its MCP tab in the meantime (mcp-support.ts).
//   - zeroclaw's ACP server never reads params.mcpServers; MCP lives in its
//     own config-dir. Its Execute warns and continues.
//   - museapp drives a remote worker whose wire protocol has no MCP channel;
//     its Execute logs and continues.
var taskMCPUnsupportedProviders = map[string]string{
	"amp":      "amp rejects managed MCP configuration",
	"droid":    "droid rejects managed MCP configuration",
	"freebuff": "freebuff MCP comes only from the shared user config ($HOME/.agents/mcp.json); per-run delivery is unsupported",
	"copilot":  "copilot never reads the managed MCP configuration",
	"muse":     "muse never reads the managed MCP configuration",
	"deveco":   "deveco does not inject managed MCP configuration yet",
	"zeroclaw": "zeroclaw reads MCP only from its own config-dir, not the managed configuration",
	"museapp":  "museapp drives a remote worker with no MCP channel",
}

// SupportsTaskMCP reports whether this provider can carry daemon-injected MCP
// servers (the per-task overlay: saved agent config, remote broker, moct,
// ask/plan) into a launch without failing it. Every provider outside
// taskMCPUnsupportedProviders consumes the overlay — directly through
// ExecOptions.McpConfig (claude, codex, ACP families, …) or via an execenv
// preparer (cursor, openclaw, omp) — with one version floor: builtin pi,
// whose gate lives in pi.go (preparePiMcpExtension refuses to start when the
// MCP extension needs a Pi newer than piMcpMinVersion, and an unparseable
// version fails closed there). Pre-checking the same floor lets the daemon
// skip the overlay entry and run the task without tools instead of failing
// the launch — and a custom profile skips the floor entirely
// (validatePiMcpVersion), so only builtin pi is gated.
func SupportsTaskMCP(provider, version string, builtinRuntime bool) bool {
	family := Family(provider)
	if _, unsupported := taskMCPUnsupportedProviders[family]; unsupported {
		return false
	}
	// Closed world: unknown providers fail closed so a new backend that
	// ignores McpConfig cannot silently drop the run's tools.
	if !IsSupportedType(provider) && !IsBuiltinRuntime(provider) {
		return false
	}
	// omp (oh-my-pi) keeps its own project mcp.json and never loads the pi
	// MCP extension — preparePiMcpExtension returns early for it — so the
	// pi version floor must not apply. Only builtin pi is gated.
	if family != "pi" || provider == "omp" || !builtinRuntime {
		return true
	}
	detected, err := parseSemver(version)
	if err != nil {
		return false
	}
	floor, _ := parseSemver(piMcpMinVersion)
	return !detected.lessThan(floor)
}

// TaskMCPUnsupportedReason returns the human-readable reason a provider
// cannot carry managed MCP servers, or "" when it can. Used by the daemon
// warning and the brief fallback so all three name the same cause.
func TaskMCPUnsupportedReason(provider string) string {
	return taskMCPUnsupportedProviders[Family(provider)]
}

// versionRe matches version strings like "2.1.100", "v2.0.0", or
// "2.1.100 (Claude Code)" — it extracts the first three numeric components.
var versionRe = regexp.MustCompile(`v?(\d+)\.(\d+)\.(\d+)`)

// parseSemver extracts a semver from a version string.
func parseSemver(raw string) (semver, error) {
	m := versionRe.FindStringSubmatch(raw)
	if m == nil {
		return semver{}, fmt.Errorf("cannot parse version %q", raw)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	patch, _ := strconv.Atoi(m[3])
	return semver{Major: major, Minor: minor, Patch: patch}, nil
}

// lessThan returns true if v < other.
func (v semver) lessThan(other semver) bool {
	if v.Major != other.Major {
		return v.Major < other.Major
	}
	if v.Minor != other.Minor {
		return v.Minor < other.Minor
	}
	return v.Patch < other.Patch
}

// BelowMinimumError reports a version that parsed successfully and is below
// the configured minimum. It is a distinct type so callers can tell a
// CONFIRMED too-old verdict apart from "could not parse the version": only
// the former is evidence strong enough to act on (taking a runtime offline),
// while an unreadable version must be treated like any other failed
// detection and leave working runtimes alone.
type BelowMinimumError struct {
	AgentType string
	Detected  string
	Minimum   string
}

func (e *BelowMinimumError) Error() string {
	return fmt.Sprintf("%s version %s is below minimum required %s — please upgrade", e.AgentType, e.Detected, e.Minimum)
}

// CheckMinVersion validates that detectedVersion meets the minimum for agentType.
// Returns nil if the version is acceptable or no minimum is defined, a
// *BelowMinimumError when the version parsed and is confirmed too old, and a
// plain error when the version could not be parsed at all.
func CheckMinVersion(agentType, detectedVersion string) error {
	minRaw, ok := MinVersions[agentType]
	if !ok {
		return nil
	}
	min, err := parseSemver(minRaw)
	if err != nil {
		return fmt.Errorf("invalid minimum version %q for %s: %w", minRaw, agentType, err)
	}
	detected, err := parseSemver(detectedVersion)
	if err != nil {
		return fmt.Errorf("cannot parse detected %s version %q: %w", agentType, detectedVersion, err)
	}
	if detected.lessThan(min) {
		return &BelowMinimumError{AgentType: agentType, Detected: detectedVersion, Minimum: minRaw}
	}
	return nil
}
