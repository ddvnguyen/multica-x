package daemon

// Session start, reachability, claim-pause ownership, coworktree seam,
// interrupted-task reporting, delta prompt planning, and init-context tracking
// helpers (fork-owned), extracted verbatim from daemon.go into this MMX seam
// file so upstream daemon.go keeps only minimal hook calls.

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/coworktree"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// coworktreeSeamSetter is the optional capability a repoCacheBackend may
// implement to receive the daemon's coworktree seam. The concrete repocache
// Cache provides it; test doubles that do not are left on the stock path.
type coworktreeSeamSetter interface {
	SetCoworktreeSeam(seam *coworktree.Seam)
}

// attachCoworktreeSeamMMX resolves the coworktree seam once and wires it into
// repoCache when supported.
func (d *Daemon) attachCoworktreeSeamMMX() {
	d.coworktreeSeam = coworktree.NewSeam(d.cfg.Coworktree, nil)
	if setter, ok := d.repoCache.(coworktreeSeamSetter); ok {
		setter.SetCoworktreeSeam(d.coworktreeSeam)
	}
}

// clearClaimPauseIfOwner clears pauseClaims only when it is held by the named
// subsystem. Callers hold claimMu. This is the barrier's ownership guard: an
// auto-update cleanup must never resume claims while a deploy drain lease is
// keeping them paused, and vice versa.
func (d *Daemon) clearClaimPauseIfOwner(owner claimPauseOwner) {
	if d.claimPauseOwner == owner {
		d.pauseClaims = false
		d.claimPauseOwner = claimPauseNone
	}
}

// reportInterruptedTask sends the right post-interrupt report. The interrupt
// fires for BOTH terminal states and the S1-A1 parked state, and the two need
// different fates: a terminal task gets the ordinary cancel ack, while a
// parked (blocked) task gets the park report carrying the session so the
// answer's resume run can continue it. One extra GetTaskStatus on this rare
// path picks the branch; a status that moved again (park → cancelled in the
// window) falls back to the cancel ack, which the server applies by CAS.
func (d *Daemon) reportInterruptedTask(ctx context.Context, taskID string, ack TaskCancelAck, result TaskResult, taskLog *slog.Logger) {
	if status, statusErr := d.client.GetTaskStatus(ctx, taskID); statusErr == nil && isAgentTaskParked(status) {
		taskLog.Info("task parked on human answer, reporting session",
			"session_recorded", result.SessionID != "")
		if parkErr := d.client.ReportTaskBlocked(ctx, taskID, result.SessionID, result.WorkDir, result.ContextCursor); parkErr != nil {
			// Best-effort: an old server without the route answers 404, and a
			// transient failure leaves the parked row without a session. Both
			// degrade to the documented behaviour — the answer run starts
			// fresh — so this must never be fatal.
			taskLog.Warn("park report failed; answer run will start fresh", "error", parkErr)
		}
		// The park report is what marks the plan submittable, so the gate starts
		// after it, never before: a gate that raced the report would read
		// "no plan" and drop a review the agent is already waiting on. It runs
		// in its own goroutine (plan_gate.go) because the wait is a person, not
		// an I/O bound.
		d.startPlanGate(taskID, taskLog)
		return
	}
	if ackErr := d.client.AckTaskCancelled(ctx, taskID, ack); ackErr != nil {
		taskLog.Warn("cancel ack failed; server sweeper will finalize", "error", ackErr)
	}
}

// dshResumeReachable is the single reachability rule for a dsh resume: the
// session's own workdir must still be the directory this run executes in. dsh
// keys its session store per cwd, and gateResumeToReachableSession enforces
// exactly this for every non-Pi/Hermes/Codex-worktree provider — so the
// session-start decision (F3) and the gate ask the same question, and a
// candidate the gate would drop can never be recorded as resumed.
func dshResumeReachable(env *execenv.Environment, envReused bool, workDir string) bool {
	if env == nil || workDir == "" {
		return false
	}
	return sameExistingDir(env.WorkDir, workDir) && sessionHomeReachable("dsh", env, envReused)
}

// sessionStoreReachable reports whether this run can actually continue (or
// fork) a candidate session, using the store the provider resolves it from.
// Extracted from the resume gate so a fork parent — a different session from
// the resume candidate — is judged by exactly the same rules (S3/M-669).
func sessionStoreReachable(provider, sessionID, priorWorkDir, envWorkDir string, sessionHomeReachable, refusesMissingSessionCwd, codexWorktreeResumeEligible, transcriptMigrated bool) bool {
	switch {
	case providerUsesPiSessionFile(provider):
		return piSessionResumable(sessionID, refusesMissingSessionCwd)
	case provider == "hermes":
		return sessionHomeReachable
	case provider == "antigravity":
		// Session metadata is global, but tools keep the original workspace.
		return sessionHomeReachable && sameExistingDir(envWorkDir, priorWorkDir)
	case provider == "codex" && codexWorktreeResumeEligible:
		return sessionHomeReachable
	case transcriptMigrated:
		return sessionHomeReachable
	default:
		// Compare the directories, not the spelling. Reuse runs in the canonical
		// path it validated and locked, which need not be character-identical to
		// the PriorWorkDir the server sent — a symlinked workspaces root is enough
		// to make them differ. A string compare would then silently drop the prior
		// session on every follow-up task in that installation.
		return priorWorkDir != "" && sameExistingDir(envWorkDir, priorWorkDir) && sessionHomeReachable
	}
}

// dshSessionStartPrepMMX carries the pre-brief model, store root, gate config,
// and initial session-start verdict produced before the resume gates run.
type dshSessionStartPrepMMX struct {
	model          string
	gateModel      string
	dshStoreRoot   string
	sessionGateCfg sessionGateConfig
	sessionStart   dshSessionStartPlan
	isDsh          bool
}

// prepareDshSessionStartMMX resolves the two-tier model early (GH #7300 /
// S3-B2), prepares the dsh store root (S3-B1), qualifies the model for the
// session gate (M-1009), and runs decideSessionStart for dsh runs (M-667 /
// M-138). Non-dsh providers finish their decision in resolveNonDshSessionStartMMX.
func (d *Daemon) prepareDshSessionStartMMX(
	ctx context.Context,
	task *Task,
	taskCtx *execenv.TaskContextForEnv,
	provider string,
	entry AgentEntry,
	profileFixedArgs []string,
	agentEnvOverrides map[string]string,
	env *execenv.Environment,
	envReused bool,
	taskLog *slog.Logger,
) (dshSessionStartPrepMMX, error) {
	model := ""
	if task.Agent != nil && task.Agent.Model != "" {
		model = task.Agent.Model
	}
	if model == "" {
		model = entry.Model
	}

	dshStoreRoot, err := d.prepareDshStoreRoot(*task, provider, taskLog)
	if err != nil {
		return dshSessionStartPrepMMX{}, err
	}

	sessionGateCfg := sessionGateConfigForPolicyModel(task.EffectiveSessionPolicy, provider, model)
	if override, ok := sessionGatePolicyFromEnv(sessionGatePolicyEnv()); ok {
		sessionGateCfg.Policy = override
	}
	gateModel := model
	{
		discoveryCmd := agent.NewCommand(entry.Path, profileFixedArgs)
		if isFreebuffDesktopRuntime(entry.Path, *task) {
			discoveryCmd = freebuffDesktopDiscoveryEnv(agentEnvOverrides, discoveryCmd)
		}
		capabilityChecksPending := task.Agent != nil && (task.Agent.ThinkingLevel != "" || task.Agent.ServiceTier != "")
		gateModel = qualifyTaskModel(provider, model, capabilityChecksPending, func() (agent.Catalog, error) {
			return listModels(ctx, provider, discoveryCmd)
		}, taskLog)
	}

	prep := dshSessionStartPrepMMX{
		model:          model,
		gateModel:      gateModel,
		dshStoreRoot:   dshStoreRoot,
		sessionGateCfg: sessionGateCfg,
		sessionStart:   dshSessionStartPlan{ResumeSessionID: task.PriorSessionID},
	}
	if provider == "dsh" {
		prep.isDsh = true
		prep.sessionStart = decideSessionStart(sessionStartInput{
			Now:                time.Now(),
			Cfg:                sessionGateCfg,
			Provider:           provider,
			Model:              gateModel,
			PriorSessionID:     task.PriorSessionID,
			PriorEndedAt:       task.PriorSessionEndedAt,
			PriorWorkDir:       task.PriorWorkDir,
			PriorPinned:        task.PriorSessionPinned,
			PriorContextTokens: task.PriorSessionContextTokens,
			PriorModel:         task.PriorSessionModel,
			DshSeed: &dshSessionStartInput{
				Now:             time.Now(),
				Cfg:             d.cfg.DshSummary,
				Model:           gateModel,
				StoreRoot:       dshStoreRoot,
				LinkedSessionID: task.LinkedPriorSessionID,
				LinkedIssueID:   task.LinkedPriorSessionIssueID,
				LinkedEndedAt:   task.LinkedPriorSessionEndedAt,
				LinkedWorkDir:   task.LinkedPriorSessionWorkDir,
				Trigger:         dshSessionTrigger(*task),
				ReadSummary: func(candidate dshSessionCandidate) (dshSessionSummaryRecord, bool) {
					return readDshSummarySidecar(dshStoreRoot, candidate.WorkDir, candidate.SessionID)
				},
				ReadClockModel: func(candidate dshSessionCandidate) (string, bool) {
					return readDshSessionClockModel(dshStoreRoot, candidate.WorkDir, candidate.SessionID)
				},
			},
			Reachable: func(candidate dshSessionCandidate) bool {
				return dshResumeReachable(env, envReused, candidate.WorkDir)
			},
		})
		taskLog.Info("dsh session start",
			"verdict", prep.sessionStart.Verdict,
			"session_id", prep.sessionStart.Candidate.SessionID,
			"issue_id", prep.sessionStart.Candidate.IssueID,
			"age", prep.sessionStart.Age.Round(time.Second).String(),
			"ttl", prep.sessionStart.TTL.String(),
			"margin", prep.sessionStart.Margin.String(),
			"seed_tokens", prep.sessionStart.SeedTokens,
			"reason", prep.sessionStart.Reason,
		)
		applyDshSessionStartPlan(task, taskCtx, prep.sessionStart)
	}
	return prep, nil
}

// resolveNonDshSessionStartMMX runs the unified session gate (M-667 / M-669)
// for every non-dsh provider after the reachability gates have run, and writes
// the shared static prompt layer (S4 / M-668) when enabled.
func (d *Daemon) resolveNonDshSessionStartMMX(
	task *Task,
	taskCtx *execenv.TaskContextForEnv,
	provider string,
	usesCustomProfileCommand bool,
	env *execenv.Environment,
	envReused bool,
	resumeReachable bool,
	forkTranscriptMigrated bool,
	prep *dshSessionStartPrepMMX,
	taskLog *slog.Logger,
) (bool, dshSessionStartPlan) {
	sessionStart := prep.sessionStart
	recorded := false
	if provider != "dsh" {
		forkReachable := forkParentReachableWithTranscript(provider, strings.TrimSpace(task.PriorForkParentSessionID),
			task.PriorForkParentWorkDir, env.WorkDir, env.CodexHome,
			sessionHomeReachable(provider, env, envReused),
			providerRefusesMissingSessionCwd(provider, !usesCustomProfileCommand),
			provider == "codex" && codexWorktreeResumeEligible(env, execenv.CodexSessionStorePath(d.cfg.Profile, *taskCtx)),
			forkTranscriptMigrated)
		forkSupported := !usesCustomProfileCommand && agent.SessionForkSupported(provider)
		sessionStart = decideSessionStart(sessionStartInput{
			Now:                     time.Now(),
			Cfg:                     prep.sessionGateCfg,
			Provider:                provider,
			Model:                   prep.gateModel,
			PriorSessionID:          task.PriorSessionID,
			PriorEndedAt:            task.PriorSessionEndedAt,
			PriorWorkDir:            task.PriorWorkDir,
			PriorPinned:             task.PriorSessionPinned,
			PriorContextTokens:      task.PriorSessionContextTokens,
			PriorModel:              task.PriorSessionModel,
			ForkParentSessionID:     task.PriorForkParentSessionID,
			ForkParentEndedAt:       task.PriorForkParentEndedAt,
			ForkParentWorkDir:       task.PriorForkParentWorkDir,
			ForkParentContextTokens: task.PriorForkParentContextTokens,
			ForkParentModel:         task.PriorForkParentModel,
			ForkSupported:           forkSupported,
			ForkReachable:           forkReachable,
			Reachable: func(dshSessionCandidate) bool {
				return resumeReachable
			},
		})
		taskLog.Info("session start",
			"provider", provider,
			"verdict", sessionStart.Verdict,
			"session_id", sessionStart.Candidate.SessionID,
			"reason", sessionStart.Reason,
		)
		applyDshSessionStartPlan(task, taskCtx, sessionStart)
		recorded = true
	}

	if execenv.StaticLayerProvider(provider) && !execenv.StaticLayerDisabled() && env.RootDir != "" {
		layerInput := execenv.StaticLayerInputForTask(*taskCtx)
		layerPath, layerErr := execenv.WriteStaticLayer(env.RootDir, layerInput)
		if layerErr != nil {
			taskLog.Warn("execenv: write static layer failed (using single-file brief)", "error", layerErr)
		} else if layerPath != "" {
			env.StaticLayerPath = layerPath
			taskCtx.StaticLayer = true
			taskLog.Info("static layer",
				"path", layerPath,
				"sha256", execenv.StaticLayerSHA256(layerInput))
		}
	}
	return recorded, sessionStart
}

// applySessionStartResultMMX stamps the final session-start verdict onto the
// task result when the run's session gate ran.
func applySessionStartResultMMX(taskResult *TaskResult, sessionStart *dshSessionStartPlan) {
	taskResult.SessionStart = sessionStart.Verdict
	taskResult.SessionStartReason = sessionStart.Reason
}

// turnPromptContextMMX holds the claim-scoped prompt injections, delta
// omission state, and shadow backend handle for a single runTask execution.
type turnPromptContextMMX struct {
	memoryBlock            string
	memoryPart             initctx.PartReport
	ownerStatus            ownerStatusInject
	ownerStatusBlock       string
	ownerStatusPart        initctx.PartReport
	machineStatus          machineStatusInject
	machineStatusBlock     string
	machineStatusPart      initctx.PartReport
	commitDelta            bool
	memoryOptionIdx        int
	memoryOmit             bool
	ownerStatusOptionIdx   int
	ownerStatusOmit        bool
	machineStatusOptionIdx int
	machineStatusOmit      bool
	shadow                 *memoryShadow
}

// prepareTurnPromptContextMMX fetches memory/owner/machine injections once per
// claim, computes M-830/M-831 delta omission flags without removing options
// from the shared slice (cold rebuilds stay in init mode), and starts the
// optional MEMORY_SHADOW backend read (M-616).
func (d *Daemon) prepareTurnPromptContextMMX(
	ctx context.Context,
	task Task,
	taskCtx execenv.TaskContextForEnv,
	promptOptions *[]PromptOption,
	taskLog *slog.Logger,
) *turnPromptContextMMX {
	if taskCtx.IsFreebuffDesktop {
		*promptOptions = append(*promptOptions, WithFreebuffDesktop())
	}
	memoryBlock, memoryPart := memoryInjectPrompt(ctx, d.cfg, task, taskLog)
	ownerStatus := ownerStatusInjectPrompt(ctx, d.cfg.MoctBaseURL, task, taskLog)
	ownerStatusBlock, ownerStatusPart := ownerStatus.Block, ownerStatus.Part
	machineStatus := machineStatusInjectPrompt(ctx, task, taskLog)
	machineStatusBlock, machineStatusPart := machineStatus.Block, machineStatus.Part

	deltaMode := composerDeltaMode(task)
	*promptOptions = append(*promptOptions, WithComposerDeltaMode(deltaMode))
	if deltaMode {
		memoryPart.Mode = "delta"
		if memoryBlock != "" && task.ContextCursor["memory"] == initctx.Hash(memoryBlock) {
			memoryPart.Reused = true
		}
	} else {
		memoryPart.Mode = "init"
	}
	ownerPlan := planOwnerStatusPart(task, ownerStatusBlock, ownerStatus.State, deltaMode)
	ownerStatusPart.Mode = ownerPlan.Mode
	machinePlan := planMachineStatusPart(task, machineStatusBlock, machineStatus.IssuesHash, deltaMode)
	machineStatusPart.Mode = machinePlan.Mode

	memoryOptionIdx := -1
	memoryOmit := false
	if memoryBlock != "" {
		memoryOptionIdx = len(*promptOptions)
		*promptOptions = append(*promptOptions, WithMoctInject(memoryBlock))
		memoryOmit = deltaMode && task.ContextCursor["memory"] == initctx.Hash(memoryBlock)
	}
	ownerStatusOptionIdx := -1
	ownerStatusOmit := false
	if ownerStatusBlock != "" {
		ownerStatusOptionIdx = len(*promptOptions)
		*promptOptions = append(*promptOptions, WithOwnerStatus(ownerStatusBlock))
		ownerStatusOmit = ownerPlan.Omit
		ownerStatusPart.Reused = ownerPlan.Reused
	}
	machineStatusOptionIdx := -1
	machineStatusOmit := false
	if machineStatusBlock != "" {
		machineStatusOptionIdx = len(*promptOptions)
		*promptOptions = append(*promptOptions, WithMachineStatus(machineStatusBlock))
		machineStatusOmit = machinePlan.Omit
		machineStatusPart.Reused = machinePlan.Reused
	}

	shadow, shadowNote := newMemoryShadow(d.cfg, task, taskLog)
	if shadow != nil {
		shadow.start(ctx)
	} else if shadowNote != "" {
		memoryPart.Shadow = &initctx.MemoryShadowReport{Backend: memoryShadowPowerContext, Note: shadowNote}
	}

	return &turnPromptContextMMX{
		memoryBlock:            memoryBlock,
		memoryPart:             memoryPart,
		ownerStatus:            ownerStatus,
		ownerStatusBlock:       ownerStatusBlock,
		ownerStatusPart:        ownerStatusPart,
		machineStatus:          machineStatus,
		machineStatusBlock:     machineStatusBlock,
		machineStatusPart:      machineStatusPart,
		commitDelta:            deltaMode,
		memoryOptionIdx:        memoryOptionIdx,
		memoryOmit:             memoryOmit,
		ownerStatusOptionIdx:   ownerStatusOptionIdx,
		ownerStatusOmit:        ownerStatusOmit,
		machineStatusOptionIdx: machineStatusOptionIdx,
		machineStatusOmit:      machineStatusOmit,
		shadow:                 shadow,
	}
}

// filterDeltaPromptOptionsMMX drops unchanged delta options by captured index
// from the main prompt build while keeping the shared slice intact for cold
// rebuilds (M-830/M-831).
func (p *turnPromptContextMMX) filterDeltaPromptOptionsMMX(promptOptions []PromptOption) []PromptOption {
	dropped := map[int]bool{}
	if p.memoryOmit && p.memoryOptionIdx >= 0 {
		dropped[p.memoryOptionIdx] = true
	}
	if p.ownerStatusOmit && p.ownerStatusOptionIdx >= 0 {
		dropped[p.ownerStatusOptionIdx] = true
	}
	if p.machineStatusOmit && p.machineStatusOptionIdx >= 0 {
		dropped[p.machineStatusOptionIdx] = true
	}
	if len(dropped) == 0 {
		return promptOptions
	}
	mainOptions := make([]PromptOption, 0, len(promptOptions)-len(dropped))
	for i, opt := range promptOptions {
		if dropped[i] {
			continue
		}
		mainOptions = append(mainOptions, opt)
	}
	return mainOptions
}

// recomputeDeltaModeMMX recomputes delta mode and part flags after a task
// mutation clears the resume pointer (OpenCode clock check or fresh retry).
func (p *turnPromptContextMMX) recomputeDeltaModeMMX(task Task, promptOptions *[]PromptOption) {
	delta := composerDeltaMode(task)
	*promptOptions = append(*promptOptions, WithComposerDeltaMode(delta))
	p.commitDelta = delta
	if delta {
		p.memoryPart.Mode = "delta"
		p.memoryPart.Reused = p.memoryBlock != "" && task.ContextCursor["memory"] == initctx.Hash(p.memoryBlock)
	} else {
		p.memoryPart.Mode = "init"
		p.memoryPart.Reused = false
	}
	ownerPlan := planOwnerStatusPart(task, p.ownerStatusBlock, p.ownerStatus.State, delta)
	p.ownerStatusPart.Mode = ownerPlan.Mode
	p.ownerStatusPart.Reused = ownerPlan.Reused
	machinePlan := planMachineStatusPart(task, p.machineStatusBlock, p.machineStatus.IssuesHash, delta)
	p.machineStatusPart.Mode = machinePlan.Mode
	p.machineStatusPart.Reused = machinePlan.Reused
}

// includedBlocksMMX returns only the blocks present in the main prompt so
// omitted delta parts are not subtracted from the task part.
func (p *turnPromptContextMMX) includedBlocksMMX() (memory, ownerStatus, machineStatus string) {
	memory, ownerStatus, machineStatus = p.memoryBlock, p.ownerStatusBlock, p.machineStatusBlock
	if p.memoryOmit {
		memory = ""
	}
	if p.ownerStatusOmit {
		ownerStatus = ""
	}
	if p.machineStatusOmit {
		machineStatus = ""
	}
	return memory, ownerStatus, machineStatus
}

// newInitContextForRunMMX builds the initial M-140 init-context report,
// including the optional S3-B2 seed part. When cold is true (fresh-session
// retry), the full option set was sent so all claim-scoped blocks are
// subtracted rather than only non-omitted delta blocks.
func (p *turnPromptContextMMX) newInitContextForRunMMX(
	provider string,
	runtimeBrief execenv.RuntimeBrief,
	prompt string,
	task Task,
	sessionStart dshSessionStartPlan,
	cold bool,
) *initctx.Report {
	seedPart := initctx.SeedPart()
	if sessionStart.Seed != "" {
		seedPart = initctx.SeedPartFor(sessionStart.SeedTokens, sessionStart.SeedTrimmed, sessionStart.SeedDropped,
			"summary of "+sessionStart.Candidate.SessionID+" plus this run's trigger; capped at 32K tokens")
	}
	includedMemory, includedOwnerStatus, includedMachineStatus := p.memoryBlock, p.ownerStatusBlock, p.machineStatusBlock
	if !cold {
		includedMemory, includedOwnerStatus, includedMachineStatus = p.includedBlocksMMX()
	}
	return newInitContext(provider, runtimeBrief, p.memoryPart, p.ownerStatusPart, p.machineStatusPart, prompt, includedMemory, includedOwnerStatus, includedMachineStatus, task, seedPart)
}

// finalizeInitContextAndCursorMMX attaches the shadow result, marshals the
// init-context report, and commits the M-830/M-831 turn-prompt cursor on
// taskResult.
func (p *turnPromptContextMMX) finalizeInitContextAndCursorMMX(task Task, initContext *initctx.Report, taskResult *TaskResult) {
	applyMemoryShadow(initContext, p.shadow)
	taskResult.InitContext = marshalInitContext(initContext)
	if !task.ContextComposerDelta {
		return
	}
	cursor := map[string]string{}
	if p.memoryBlock != "" {
		cursor["memory"] = initctx.Hash(p.memoryBlock)
	}
	if p.ownerStatus.State != "" {
		cursor[ownerStatusCursorKey] = p.ownerStatus.State
	}
	if p.machineStatus.IssuesHash != "" {
		cursor[machineStatusCursorKey] = p.machineStatus.IssuesHash
	}
	if b := buildProjectWorkflowBlock(task); b != "" {
		cursor["workflow"] = initctx.Hash(b)
	}
	if b := buildIssueDecisionRecordsBlock(task); b != "" {
		cursor["decision_records"] = initctx.Hash(b)
	}
	if b := buildParentIssueBlock(task); b != "" {
		cursor["parent"] = initctx.Hash(b)
	}
	deltaTurns, sessionStartCursor := nextDeltaCursorMeta(task.ContextCursor, p.commitDelta, time.Now())
	cursor[deltaTurnsCursorKey] = deltaTurns
	cursor[sessionStartCursorKey] = sessionStartCursor
	if len(cursor) > 0 {
		taskResult.ContextCursor = cursor
	}
}

// reconcileDshForkFallbackMMX handles the S3-B2 fallback when a dsh bridge does
// not advertise fork and resumed the candidate session instead.
func reconcileDshForkFallbackMMX(
	provider string,
	result agent.Result,
	sessionStart *dshSessionStartPlan,
	initContext **initctx.Report,
	promptCtx *turnPromptContextMMX,
	runtimeBrief execenv.RuntimeBrief,
	prompt string,
	task Task,
	taskLog *slog.Logger,
) {
	if provider != "dsh" || sessionStart.ForkParent == "" || result.DshForkUsed {
		return
	}
	taskLog.Warn("dsh seed dropped: the run resumed the candidate session instead of forking",
		"session_id", sessionStart.ForkParent)
	*sessionStart = dshSessionStartPlan{
		Verdict:         dshSessionStartResumed,
		Candidate:       sessionStart.Candidate,
		ResumeSessionID: sessionStart.ForkParent,
		Reason:          "bridge did not fork",
	}
	*initContext = promptCtx.newInitContextForRunMMX(provider, runtimeBrief, prompt, task, *sessionStart, true)
}

// classifyPolicyRefusedCompletionMMX handles M-729: re-routes a provider usage
// policy refusal returned as a clean completion to the blocked path with
// prompt_policy_refused and retires the session.
func classifyPolicyRefusedCompletionMMX(
	result agent.Result,
	task Task,
	env *execenv.Environment,
	usageEntries []TaskUsageEntry,
	retiredSessionID *string,
	taskLog *slog.Logger,
) (TaskResult, bool) {
	if !taskfailure.PromptPolicyRefusedCompletion(result.Output) {
		return TaskResult{}, false
	}
	taskLog.Warn("agent turn refused under provider usage policy, classifying as blocked",
		"failure_reason", taskfailure.ReasonPromptPolicyRefused,
	)
	if *retiredSessionID == "" {
		*retiredSessionID = result.SessionID
		if *retiredSessionID == "" {
			*retiredSessionID = task.PriorSessionID
		}
	}
	return TaskResult{
		Status:        "blocked",
		Comment:       result.Output,
		SessionID:     result.SessionID,
		WorkDir:       env.WorkDir,
		EnvRoot:       env.RootDir,
		Usage:         usageEntries,
		FailureReason: string(taskfailure.ReasonPromptPolicyRefused),
	}, true
}

// shouldRetryContextOverflowMMX is the M-1008 fresh-retry check for a resumed
// session rejected for context overflow.
func shouldRetryContextOverflowMMX(errMsg string) bool {
	return taskfailure.Classify(errMsg) == taskfailure.ReasonAgentContextOverflow
}
