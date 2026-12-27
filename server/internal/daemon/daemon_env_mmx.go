package daemon

// Environment, model-discovery, Freebuff runtime, MCP overlay, and opencode
// CodeMode tool-log helpers (fork-owned), extracted verbatim from daemon.go
// into this MMX seam file so upstream daemon.go keeps only minimal hook calls.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// initDshSummaryMMX configures the S3-B1 prompt-cache summary clock so it runs
// summarize calls under the daemon's own lifetime context.
func (d *Daemon) initDshSummaryMMX() {
	d.dshSummary = newDshSummaryClock(d.cfg.DshSummary, d.logger)
	d.dshSummary.ctxFn = func() context.Context {
		if d.rootCtx != nil {
			return d.rootCtx
		}
		return context.Background()
	}
}

// opencodeMCPCallRE matches an opencode CodeMode MCP call inside an
// `execute` code block: "await tools.<server>.<tool>({…})".
var opencodeMCPCallRE = regexp.MustCompile(`tools\.(\w+)\.(\w+)\s*\(`)

// opencodeMCPNamesInCommand extracts MCP tool names from an opencode
// CodeMode `execute` code string. OpenCode CodeMode calls MCP tools as
// "await tools.<server>.<tool>({…})". This function returns the unique
// "<server>.<tool>" names found in the code, in first-seen order.
func opencodeMCPNamesInCommand(code string) []string {
	if code == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var result []string
	for _, m := range opencodeMCPCallRE.FindAllStringSubmatch(code, -1) {
		name := m[1] + "." + m[2]
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			result = append(result, name)
		}
	}
	return result
}

// executeCodeFromInput returns the code an opencode `execute` tool call runs.
// OpenCode 2.x CodeMode sends it as `code`; older/other shapes use
// `command`, so accept that as a fallback.
func executeCodeFromInput(input map[string]any) string {
	if input == nil {
		return ""
	}
	if code, ok := input["code"].(string); ok {
		return code
	}
	if cmd, ok := input["command"].(string); ok {
		return cmd
	}
	return ""
}

// toolUseLogLine renders the daemon log line for one tool call. MCP calls made
// from inside opencode's `execute` are otherwise invisible (logged as plain
// `execute`), so name them as countable `mcp=<server>.<tool>` tokens.
func toolUseLogLine(n int32, tool string, input map[string]any) string {
	line := fmt.Sprintf("tool #%d: %s", n, tool)
	if tool != "execute" {
		return line
	}
	if names := opencodeMCPNamesInCommand(executeCodeFromInput(input)); len(names) > 0 {
		line += " mcp=" + strings.Join(names, ",")
	}
	return line
}

// appendUniqueStr appends v when non-empty and not already present.
func appendUniqueStr(slice []string, v string) []string {
	if v == "" {
		return slice
	}
	for _, s := range slice {
		if s == v {
			return slice
		}
	}
	return append(slice, v)
}

// freebuffDesktopDiscoveryEnv copies the run's Freebuff Desktop account knobs
// onto the model-discovery command. The wrapper's `--list-models --json`
// enumerates ONE account — the one FREEBUFF_DESKTOP_URL points at — while the
// bare command would enumerate whichever desktop happens to be the default on
// this host. Carrying the run's env is what makes the stale-model guard check
// the catalog the run will actually launch against (M-634).
//
// These travel on agent.Command.Env, never through os.Setenv: the daemon's
// process env is shared by every concurrent task, and Command.cacheKey folds
// Env into the discovery key so two desktops keep separate catalogs. Keys are
// sorted so repeated runs with the same account share one cache entry.
// FREEBUFF_DESKTOP_SCOPE is excluded: it is per-task transcript identity, not
// account selection, and would fragment the cache on every run.
func freebuffDesktopDiscoveryEnv(runEnv map[string]string, cmd agent.Command) agent.Command {
	keys := make([]string, 0, 3)
	for key := range runEnv {
		switch key {
		case "FREEBUFF_DESKTOP_URL", "FREEBUFF_DESKTOP_CREDENTIAL_REF", freebuffDesktopLaunchIDEnv:
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		cmd = cmd.WithEnv(key + "=" + runEnv[key])
	}
	return cmd
}

// checkCatalogModelExistsMMX implements the M-634 stale-model guard: rejects a
// pinned model that a verified runtime catalog no longer lists so FailTask
// cools that tier member and fails over instead of launching a guaranteed error.
func checkCatalogModelExistsMMX(provider string, runtimeCmd agent.Command, sel taskModelSelection, loadCatalog func() (agent.Catalog, error), taskLog *slog.Logger) error {
	if sel.Model == "" || sel.Model == agent.FreebuffDesktopDefaultModelID || !agent.CatalogDefinesModelIDs(provider, runtimeCmd) {
		return nil
	}
	catalog, err := loadCatalog()
	if err != nil {
		taskLog.Warn("model: catalog lookup failed; using the configured model as-is",
			"provider", provider,
			"model", sel.Model,
			"error", err,
		)
		return nil
	}
	if catalog.Verified() && !catalog.HasModel(sel.Model) {
		return fmt.Errorf("model %q was not found in the runtime catalog", sel.Model)
	}
	return nil
}

// discoverModelCatalogMMX performs single- or per-account (M-153) model catalog
// discovery for handleModelList.
func (d *Daemon) discoverModelCatalogMMX(ctx context.Context, rt Runtime, baseCmd agent.Command, accounts []protocol.DaemonModelAccount) ([]agent.Model, []agent.UnavailableModel, bool, bool, error) {
	if len(accounts) == 0 {
		cat, err := listModels(ctx, rt.Provider, baseCmd)
		if err != nil {
			return nil, nil, false, false, err
		}
		return cat.Models, cat.Unavailable, cat.Fallback, cat.EffortDiscoveryIncomplete, nil
	}
	merged, err := discoverAccountCatalogs(ctx, rt.Provider, baseCmd, accounts)
	if err != nil {
		return nil, nil, false, false, err
	}
	for id, ferr := range merged.Failed {
		d.logger.Warn("model discovery failed for account", "runtime_id", rt.ID, "account", id, "error", ferr)
	}
	return merged.Models, merged.Unavailable, merged.Fallback, merged.EffortDiscoveryIncomplete, nil
}

// restartTargetBinaryFallbackMMX resolves argv[0] when Linux pruned the
// physical release path reported by os.Executable while the daemon kept running.
func (d *Daemon) restartTargetBinaryFallbackMMX(target string) string {
	invocationName := ""
	if len(os.Args) > 0 {
		invocationName = filepath.Base(os.Args[0])
	}
	targetName := strings.TrimSuffix(filepath.Base(target), " (deleted)")
	if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) && len(os.Args) > 0 && filepath.IsAbs(os.Args[0]) && invocationName == targetName {
		if invocationPath, resolveErr := filepath.EvalSymlinks(os.Args[0]); resolveErr == nil {
			if info, statErr := os.Stat(invocationPath); statErr == nil && info.Mode().IsRegular() {
				d.logger.Info("daemon executable release is missing; using invocation path for restart",
					"missing_binary", target, "invocation_binary", invocationPath)
				return invocationPath
			}
		}
	}
	return target
}

// mergeMMXMCPServersMMX merges the fork-owned PowerContext, MOCT (M-101), and
// ask/plan (S1-A2, M-119) MCP overlay servers, strips unsupported entries, and
// reports whether the durable ask/plan server survived.
func (d *Daemon) mergeMMXMCPServersMMX(effectiveMcpConfig json.RawMessage, task Task, provider, resolvedVersion string, builtinRuntime bool, taskLog *slog.Logger) (json.RawMessage, bool) {
	askPlanMCPMounted := false
	if backend, pcBaseURL, pcToken := memoryBackendFor(d.cfg); backend == memoryBackendPowerContext {
		if pcConfig, ok := powerContextMCPConfig(pcBaseURL, pcToken, task); !ok {
			taskLog.Warn("powercontext: MCP server not added; running without memory tools")
		} else if merged, mergeErr := mergeTaskRemoteMCPConfig(effectiveMcpConfig, pcConfig); mergeErr != nil {
			taskLog.Warn("powercontext: could not merge MCP server; running without memory tools", "error", mergeErr)
		} else {
			effectiveMcpConfig = merged
		}
	}
	if moctConfig, ok := moctMCPConfig(d.cfg.MoctBaseURL, task); !ok {
		if strings.TrimSpace(d.cfg.MoctBaseURL) != "" {
			taskLog.Warn("moct: MCP server not added; running without memory tools")
		}
	} else if merged, mergeErr := mergeTaskRemoteMCPConfig(effectiveMcpConfig, moctConfig); mergeErr != nil {
		taskLog.Warn("moct: could not merge MCP server; running without memory tools", "error", mergeErr)
	} else {
		effectiveMcpConfig = merged
	}
	if askPlanConfig, ok := buildAskPlanMCPConfig(d.cfg.ServerBaseURL, task); !ok {
		if task.IssueID != "" {
			taskLog.Warn("ask/plan: MCP server not added; running without ask/plan tools")
		}
	} else if merged, mergeErr := mergeTaskRemoteMCPConfig(effectiveMcpConfig, askPlanConfig); mergeErr != nil {
		taskLog.Warn("ask/plan: could not merge MCP server; running without ask/plan tools", "error", mergeErr)
	} else {
		effectiveMcpConfig = merged
		askPlanMCPMounted = true
	}
	effectiveMcpConfig = stripUnsupportedMcpConfig(effectiveMcpConfig, provider, resolvedVersion, builtinRuntime, taskLog)
	if !hasMergedMcpServers(effectiveMcpConfig) {
		askPlanMCPMounted = false
	}
	return effectiveMcpConfig, askPlanMCPMounted
}

// applyAgentGitHubIdentityMMX attaches the M-940 S1 per-run GitHub identity
// env when enabled and returns a non-nil cleanup function for defer.
func (d *Daemon) applyAgentGitHubIdentityMMX(ctx context.Context, task Task, agentToken, agentName, taskTempDir string, agentEnv map[string]string) (func(), error) {
	if !task.AgentGitHubIdentity {
		return func() {}, nil
	}
	githubIdentity, githubEnv, err := d.prepareAgentGitHubIdentity(ctx, task, agentToken, agentName, taskTempDir)
	if err != nil {
		return nil, fmt.Errorf("agent github identity: %w", err)
	}
	for k, v := range githubEnv {
		agentEnv[k] = v
	}
	return func() { githubIdentity.Close() }, nil
}

// prepareFreebuffTaskEnvMMX re-ensures any managed Freebuff Desktop account
// orchestrator and layers Freebuff Desktop (M-153), Freebuff account (M-165),
// and engine version pin (M-223) knobs under agentCustomEnv.
func (d *Daemon) prepareFreebuffTaskEnvMMX(ctx context.Context, task *Task, provider string, agentCustomEnv map[string]string) (map[string]string, string, func(), error) {
	release := func() {}
	var managedFreebuffLaunchID string
	if task.Agent != nil && task.Agent.AccountDaemonID != "" {
		d.mu.Lock()
		rt, ok := d.runtimeIndex[task.RuntimeID]
		d.mu.Unlock()
		if !ok {
			return agentCustomEnv, "", nil, errors.New("managed Freebuff Desktop runtime is unavailable")
		}
		release = d.reserveFreebuffDesktopAccount(rt.ID, task.Agent.AccountDaemonID)
		accountCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		client, err := d.ensureFreebuffDesktopInstance(accountCtx, rt, task.Agent.AccountDaemonID)
		cancel()
		if err != nil {
			release()
			return agentCustomEnv, "", nil, fmt.Errorf("start managed Freebuff Desktop account: %w", err)
		}
		dir, err := freebuffDesktopAccountDir(rt, task.Agent.AccountDaemonID)
		if err != nil {
			release()
			return agentCustomEnv, "", nil, fmt.Errorf("resolve managed Freebuff Desktop account state: %w", err)
		}
		task.Agent.AccountEndpoint = client.BaseURL()
		task.Agent.AccountCredentialRef = dir
		managedFreebuffLaunchID = client.LaunchID()
		if managedFreebuffLaunchID == "" {
			release()
			return agentCustomEnv, "", nil, errors.New("managed Freebuff Desktop launch credential unavailable")
		}
	}
	if task.Agent != nil && task.Agent.AccountMode != "default" && task.Agent.AccountMode != "" {
		if agentCustomEnv == nil {
			agentCustomEnv = map[string]string{}
		}
		if v := strings.TrimSpace(task.Agent.AccountEndpoint); v != "" {
			if _, ok := agentCustomEnv["FREEBUFF_DESKTOP_URL"]; !ok {
				agentCustomEnv["FREEBUFF_DESKTOP_URL"] = v
			}
		}
		if v := strings.TrimSpace(task.Agent.AccountCredentialRef); v != "" {
			if _, ok := agentCustomEnv["FREEBUFF_DESKTOP_CREDENTIAL_REF"]; !ok {
				ref := v
				if _, err := os.Stat(ref); err != nil {
					if dir, err := agent.FreebuffAccountDir(agent.Config{RuntimeID: task.RuntimeID}, v); err == nil {
						ref = dir
					}
				}
				agentCustomEnv["FREEBUFF_DESKTOP_CREDENTIAL_REF"] = ref
			}
		}
	}
	if task.Agent != nil && provider == freebuffProvider {
		if v := freebuffRuntimeAccount(task.Agent.RuntimeConfig); v != "" {
			if agentCustomEnv == nil {
				agentCustomEnv = map[string]string{}
			}
			if _, ok := agentCustomEnv[agent.FreebuffEnvAccount]; !ok {
				agentCustomEnv[agent.FreebuffEnvAccount] = v
			}
		}
		if v := freebuffEngineVersion(task.RuntimeID); v != "" {
			if _, ok := agentCustomEnv[agent.FreebuffEnvAppVersion]; !ok {
				if agentCustomEnv == nil {
					agentCustomEnv = map[string]string{}
				}
				agentCustomEnv[agent.FreebuffEnvAppVersion] = v
			}
		}
	}
	return agentCustomEnv, managedFreebuffLaunchID, release, nil
}

// applyDshSessionEnvMMX sets the M-102 dsh session root (unless MESSAGE_SINK=dsh
// owns the shared store) and disables dsh telemetry.
func (d *Daemon) applyDshSessionEnvMMX(agentEnv map[string]string, dshStoreRoot string) {
	if d.cfg.MessageSink != "dsh" {
		agentEnv["MULTICA_DSH_SESSION_ROOT"] = dshStoreRoot
	}
	agentEnv["DSH_TELEMETRY_DISABLED"] = "1"
}

// applyPostLayerFreebuffEnvMMX sets the per-task Freebuff Desktop scope and
// managed launch credentials after custom_env layering so callers cannot
// override them.
func applyPostLayerFreebuffEnvMMX(agentEnv map[string]string, entryPath string, task Task, managedFreebuffLaunchID string) {
	if isFreebuffDesktopRuntime(entryPath, task) {
		agentEnv["FREEBUFF_DESKTOP_SCOPE"] = freebuffDesktopScope(task)
	}
	if managedFreebuffLaunchID != "" {
		applyManagedFreebuffDesktopEnv(agentEnv, task.Agent.AccountEndpoint, task.Agent.AccountCredentialRef, managedFreebuffLaunchID)
	}
}
