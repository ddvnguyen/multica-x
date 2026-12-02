package main

// M-684 (S2b): read and write the session-management settings from the CLI.
//
// The settings live at two levels — a runtime's defaults and an agent's
// override — and anything neither sets falls back to the built-ins the claim
// merges in. A write therefore has two possible meanings per field, and the
// CLI exposes both: a flag sets it at the level being edited, --unset clears it
// back to inheritance (the next level down), and --reset clears the whole
// level. Reading prints the stored level next to the effective policy so an
// operator can see what a run will actually follow.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

var runtimeSessionPolicyCmd = &cobra.Command{
	Use:   "session-policy <runtime-id>",
	Short: "Read or update a runtime's session-management defaults",
	Long: "Read or update the session-management defaults every agent on this runtime inherits.\n\n" +
		"With no setting flags this prints the stored runtime level and the effective policy (stored level over the built-ins). " +
		"Setting flags replace only the fields they name; every other stored field is kept. " +
		"--unset clears the named fields back to the built-in, and --reset clears the whole runtime level.",
	Args: exactArgs(1),
	RunE: runRuntimeSessionPolicy,
}

var agentSessionPolicyCmd = &cobra.Command{
	Use:   "session-policy <agent-id>",
	Short: "Read or update an agent's session-management override",
	Long: "Read or update this agent's session-management override.\n\n" +
		"With no setting flags this prints the stored override and the effective policy (agent over runtime over built-ins). " +
		"Setting flags replace only the fields they name; every other stored field is kept. " +
		"--unset clears the named fields back to the runtime's value, and --reset clears the whole override so every field inherits.",
	Args: exactArgs(1),
	RunE: runAgentSessionPolicy,
}

// sessionPolicyFieldOrder is the display (and --unset) order of the policy
// fields. It matches the JSON names the API accepts.
var sessionPolicyFieldOrder = []string{
	"policy",
	"scope",
	"resume_max_idle_minutes",
	"cache_write_policy",
	"fork_when_warm",
	"fork_max_idle_minutes",
	"context_ceiling_tokens",
	"auto_compact_tokens",
}

func init() {
	agentCmd.AddCommand(agentSessionPolicyCmd)
	runtimeCmd.AddCommand(runtimeSessionPolicyCmd)
	for _, cmd := range []*cobra.Command{agentSessionPolicyCmd, runtimeSessionPolicyCmd} {
		addSessionPolicyFlags(cmd)
	}
}

func addSessionPolicyFlags(cmd *cobra.Command) {
	cmd.Flags().String("policy", "", "Session policy: always_new, resume_within_window, fork_on_new_thread or always_resume")
	cmd.Flags().String("scope", "", "Session scope: issue or thread")
	cmd.Flags().Int("resume-max-idle-minutes", -1, "How long an idle session may be resumed (0 disables; max 43200)")
	cmd.Flags().String("cache-write-policy", "", "Provider cache-write TTL: provider_default, 5m, 1h or off")
	cmd.Flags().Bool("fork-when-warm", false, "Fork a new thread from a warm session instead of starting cold (only meaningful with fork_on_new_thread)")
	cmd.Flags().Int("fork-max-idle-minutes", -1, "Strict warmth bound for forking (max 43200; default follows the cache-write TTL)")
	cmd.Flags().Int64("context-ceiling-tokens", -1, "Context ceiling that stops resuming a session (max 10000000)")
	cmd.Flags().Int64("auto-compact-tokens", -1, "Auto-compact trigger in tokens, clamped to the context ceiling (max 10000000)")
	cmd.Flags().StringSlice("unset", nil, "Clear these fields back to the next level down (comma-separated): "+strings.Join(sessionPolicyFieldOrder, ","))
	cmd.Flags().Bool("reset", false, "Clear the whole level so every field inherits")
	cmd.Flags().String("output", "table", "Output format: table or json")
}

// sessionPolicyEdits is what the caller asked to change. A nil map with
// reset=false means "read only".
type sessionPolicyEdits struct {
	reset  bool
	fields map[string]any
	unset  map[string]bool
}

func (e sessionPolicyEdits) empty() bool {
	return !e.reset && len(e.fields) == 0 && len(e.unset) == 0
}

func collectSessionPolicyEdits(cmd *cobra.Command) (sessionPolicyEdits, error) {
	edits := sessionPolicyEdits{fields: map[string]any{}, unset: map[string]bool{}}
	reset, _ := cmd.Flags().GetBool("reset")
	edits.reset = reset

	set := func(name string, value any) {
		edits.fields[name] = value
	}
	if cmd.Flags().Changed("policy") {
		set("policy", flagString(cmd, "policy"))
	}
	if cmd.Flags().Changed("scope") {
		set("scope", flagString(cmd, "scope"))
	}
	// Integer flags carry -1 as "not set" because cobra's Changed already
	// covers omission; the guard keeps a negative value from being written
	// when a caller passes it explicitly.
	if cmd.Flags().Changed("resume-max-idle-minutes") {
		v, _ := cmd.Flags().GetInt("resume-max-idle-minutes")
		if v < 0 {
			return edits, fmt.Errorf("--resume-max-idle-minutes cannot be negative (use --unset resume_max_idle_minutes to inherit)")
		}
		set("resume_max_idle_minutes", v)
	}
	if cmd.Flags().Changed("cache-write-policy") {
		set("cache_write_policy", flagString(cmd, "cache-write-policy"))
	}
	if cmd.Flags().Changed("fork-when-warm") {
		v, _ := cmd.Flags().GetBool("fork-when-warm")
		set("fork_when_warm", v)
	}
	if cmd.Flags().Changed("fork-max-idle-minutes") {
		v, _ := cmd.Flags().GetInt("fork-max-idle-minutes")
		if v < 0 {
			return edits, fmt.Errorf("--fork-max-idle-minutes cannot be negative (use --unset fork_max_idle_minutes to inherit)")
		}
		set("fork_max_idle_minutes", v)
	}
	if cmd.Flags().Changed("context-ceiling-tokens") {
		v, _ := cmd.Flags().GetInt64("context-ceiling-tokens")
		if v < 0 {
			return edits, fmt.Errorf("--context-ceiling-tokens cannot be negative (use --unset context_ceiling_tokens to inherit)")
		}
		set("context_ceiling_tokens", v)
	}
	if cmd.Flags().Changed("auto-compact-tokens") {
		v, _ := cmd.Flags().GetInt64("auto-compact-tokens")
		if v < 0 {
			return edits, fmt.Errorf("--auto-compact-tokens cannot be negative (use --unset auto_compact_tokens to inherit)")
		}
		set("auto_compact_tokens", v)
	}

	unset, _ := cmd.Flags().GetStringSlice("unset")
	for _, raw := range unset {
		for _, name := range strings.Split(raw, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if !isSessionPolicyField(name) {
				return edits, fmt.Errorf("--unset %q is not one of %s", name, strings.Join(sessionPolicyFieldOrder, ", "))
			}
			if _, both := edits.fields[name]; both {
				return edits, fmt.Errorf("--%s and --unset %s name the same field", strings.ReplaceAll(name, "_", "-"), name)
			}
			edits.unset[name] = true
		}
	}

	if edits.reset {
		if len(edits.fields) > 0 || len(edits.unset) > 0 {
			return edits, fmt.Errorf("--reset clears the whole level and cannot be combined with setting or --unset flags")
		}
		return edits, nil
	}
	if len(edits.fields) == 0 && len(edits.unset) == 0 && len(unset) > 0 {
		// --unset with an empty list is a no-op read, but an explicit empty
		// value is far more likely a shell mistake than intent.
		return edits, fmt.Errorf("--unset needs at least one field name")
	}
	return edits, nil
}

func isSessionPolicyField(name string) bool {
	for _, field := range sessionPolicyFieldOrder {
		if field == name {
			return true
		}
	}
	return false
}

func runRuntimeSessionPolicy(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	edits, err := collectSessionPolicyEdits(cmd)
	if err != nil {
		return err
	}

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	runtimeID := args[0]
	var runtimes []map[string]any
	if err := client.GetJSON(ctx, "/api/runtimes", &runtimes); err != nil {
		return fmt.Errorf("get runtime: %w", err)
	}
	runtime := findByID(runtimes, runtimeID)
	if runtime == nil {
		return fmt.Errorf("runtime %s not found", runtimeID)
	}
	stored, err := sessionPolicyFromJSON(runtime["session_policy"])
	if err != nil {
		return err
	}

	if edits.empty() {
		effective := sessionpolicy.Merge(nil, stored)
		return printSessionPolicy(cmd, stored, &effective, false)
	}

	next, err := applySessionPolicyEdits(stored, edits)
	if err != nil {
		return err
	}
	body := map[string]any{"session_policy": next}
	var updated map[string]any
	if err := client.PatchJSON(ctx, "/api/runtimes/"+runtimeID, body, &updated); err != nil {
		return fmt.Errorf("update runtime session policy: %w", err)
	}
	saved, err := sessionPolicyFromJSON(updated["session_policy"])
	if err != nil {
		return err
	}
	effective := sessionpolicy.Merge(nil, saved)
	return printSessionPolicy(cmd, saved, &effective, true)
}

func runAgentSessionPolicy(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	edits, err := collectSessionPolicyEdits(cmd)
	if err != nil {
		return err
	}

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	agentID := args[0]
	var agent map[string]any
	if err := client.GetJSON(ctx, "/api/agents/"+agentID, &agent); err != nil {
		return fmt.Errorf("get agent: %w", err)
	}
	stored, err := sessionPolicyFromJSON(agent["session_policy"])
	if err != nil {
		return err
	}

	if edits.empty() {
		runtimeStored, err := loadRuntimeSessionPolicy(ctx, client, strVal(agent, "runtime_id"))
		if err != nil {
			return err
		}
		effective := sessionpolicy.Merge(stored, runtimeStored)
		return printSessionPolicy(cmd, stored, &effective, false)
	}

	next, err := applySessionPolicyEdits(stored, edits)
	if err != nil {
		return err
	}
	// The API takes the tri-state field: null clears the override, an object
	// replaces it. It merges the value into runtime_config server-side, so
	// sibling keys (gateway token and friends) are never round-tripped here.
	body := map[string]any{"session_policy": next}
	var updated map[string]any
	if err := client.PatchJSON(ctx, "/api/agents/"+agentID, body, &updated); err != nil {
		return fmt.Errorf("update agent session policy: %w", err)
	}
	saved, err := sessionPolicyFromJSON(updated["session_policy"])
	if err != nil {
		return err
	}
	runtimeStored, err := loadRuntimeSessionPolicy(ctx, client, strVal(updated, "runtime_id"))
	if err != nil {
		return err
	}
	effective := sessionpolicy.Merge(saved, runtimeStored)
	return printSessionPolicy(cmd, saved, &effective, true)
}

// loadRuntimeSessionPolicy fetches the runtime level of an agent's runtime. A
// missing or unbound runtime reads as no defaults: the CLI must still show the
// agent's own override for an agent that is waiting for a new runtime.
func loadRuntimeSessionPolicy(ctx context.Context, client *cli.APIClient, runtimeID string) (*sessionpolicy.Policy, error) {
	if runtimeID == "" {
		return nil, nil
	}
	var runtimes []map[string]any
	if err := client.GetJSON(ctx, "/api/runtimes", &runtimes); err != nil {
		return nil, fmt.Errorf("get runtime: %w", err)
	}
	runtime := findByID(runtimes, runtimeID)
	if runtime == nil {
		return nil, nil
	}
	return sessionPolicyFromJSON(runtime["session_policy"])
}

func findByID(items []map[string]any, id string) map[string]any {
	for _, item := range items {
		if strVal(item, "id") == id {
			return item
		}
	}
	return nil
}

// sessionPolicyFromJSON decodes the wire form. Absent and null both mean "no
// value at this level".
func sessionPolicyFromJSON(value any) (*sessionpolicy.Policy, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("decode session policy: %w", err)
	}
	return sessionpolicy.Decode(raw)
}

// applySessionPolicyEdits overlays the flags on the stored level and returns
// the object to PATCH, or nil for reset. Fields not named by a flag are kept,
// so one `--cache-write-policy 1h` does not wipe the rest of the level.
func applySessionPolicyEdits(stored *sessionpolicy.Policy, edits sessionPolicyEdits) (*sessionpolicy.Policy, error) {
	if edits.reset {
		return nil, nil
	}
	policy := sessionpolicy.Policy{}
	if stored != nil {
		policy = *stored
	}
	for name, value := range edits.fields {
		if err := setSessionPolicyField(&policy, name, value); err != nil {
			return nil, err
		}
	}
	for name := range edits.unset {
		clearSessionPolicyField(&policy, name)
	}
	if policy.IsZero() {
		return nil, nil
	}
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	return &policy, nil
}

func setSessionPolicyField(policy *sessionpolicy.Policy, name string, value any) error {
	switch name {
	case "policy":
		s, _ := value.(string)
		policy.Policy = &s
	case "scope":
		s, _ := value.(string)
		policy.Scope = &s
	case "resume_max_idle_minutes":
		v, ok := value.(int)
		if !ok {
			return fmt.Errorf("resume_max_idle_minutes must be an integer")
		}
		policy.ResumeMaxIdleMinutes = &v
	case "cache_write_policy":
		s, _ := value.(string)
		policy.CacheWritePolicy = &s
	case "fork_when_warm":
		v, ok := value.(bool)
		if !ok {
			return fmt.Errorf("fork_when_warm must be true or false")
		}
		policy.ForkWhenWarm = &v
	case "fork_max_idle_minutes":
		v, ok := value.(int)
		if !ok {
			return fmt.Errorf("fork_max_idle_minutes must be an integer")
		}
		policy.ForkMaxIdleMinutes = &v
	case "context_ceiling_tokens":
		v, ok := value.(int64)
		if !ok {
			return fmt.Errorf("context_ceiling_tokens must be an integer")
		}
		policy.ContextCeilingTokens = &v
	case "auto_compact_tokens":
		v, ok := value.(int64)
		if !ok {
			return fmt.Errorf("auto_compact_tokens must be an integer")
		}
		policy.AutoCompactTokens = &v
	default:
		return fmt.Errorf("unknown session policy field %q", name)
	}
	return nil
}

func clearSessionPolicyField(policy *sessionpolicy.Policy, name string) {
	switch name {
	case "policy":
		policy.Policy = nil
	case "scope":
		policy.Scope = nil
	case "resume_max_idle_minutes":
		policy.ResumeMaxIdleMinutes = nil
	case "cache_write_policy":
		policy.CacheWritePolicy = nil
	case "fork_when_warm":
		policy.ForkWhenWarm = nil
	case "fork_max_idle_minutes":
		policy.ForkMaxIdleMinutes = nil
	case "context_ceiling_tokens":
		policy.ContextCeilingTokens = nil
	case "auto_compact_tokens":
		policy.AutoCompactTokens = nil
	}
}

// printSessionPolicy writes the stored and effective levels. `wrote` adds a
// one-line confirmation in table mode, where the table alone would not say
// whether the command changed anything.
func printSessionPolicy(cmd *cobra.Command, stored, effective *sessionpolicy.Policy, wrote bool) error {
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		payload := map[string]any{
			"stored":    policyOrNull(stored),
			"effective": policyOrNull(effective),
		}
		return cli.PrintJSON(os.Stdout, payload)
	}

	headers := []string{"FIELD", "STORED", "EFFECTIVE"}
	rows := make([][]string, 0, len(sessionPolicyFieldOrder))
	for _, name := range sessionPolicyFieldOrder {
		rows = append(rows, []string{name, fieldValue(stored, name), fieldValue(effective, name)})
	}
	if wrote {
		fmt.Fprintln(os.Stdout, "Session policy updated.")
	}
	cli.PrintTable(os.Stdout, headers, rows)
	return nil
}

func policyOrNull(policy *sessionpolicy.Policy) any {
	if policy == nil {
		return nil
	}
	return policy
}

// fieldValue renders one field, using "inherit" for a level that does not set
// it. The effective level is always fully populated, so its column never says
// inherit.
func fieldValue(policy *sessionpolicy.Policy, name string) string {
	if policy == nil {
		return "inherit"
	}
	switch name {
	case "policy":
		return strPtr(policy.Policy)
	case "scope":
		return strPtr(policy.Scope)
	case "resume_max_idle_minutes":
		return intPtr(policy.ResumeMaxIdleMinutes)
	case "cache_write_policy":
		return strPtr(policy.CacheWritePolicy)
	case "fork_when_warm":
		if policy.ForkWhenWarm == nil {
			return "inherit"
		}
		return strconv.FormatBool(*policy.ForkWhenWarm)
	case "fork_max_idle_minutes":
		return intPtr(policy.ForkMaxIdleMinutes)
	case "context_ceiling_tokens":
		return int64Ptr(policy.ContextCeilingTokens)
	case "auto_compact_tokens":
		return int64Ptr(policy.AutoCompactTokens)
	}
	return ""
}

func strPtr(v *string) string {
	if v == nil {
		return "inherit"
	}
	return *v
}

func intPtr(v *int) string {
	if v == nil {
		return "inherit"
	}
	return strconv.Itoa(*v)
}

func int64Ptr(v *int64) string {
	if v == nil {
		return "inherit"
	}
	return strconv.FormatInt(*v, 10)
}
