package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/integrations/githubapp"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-940 S1: the mmx-agent GitHub credential broker.
//
// A running agent holds only its task-scoped mat_ token. To use GitHub it asks
// this endpoint for a short-lived installation token of the separate
// `mmx-agent` GitHub App, scoped to the repositories of the run's project. The
// App private key stays server-side; a run without a configured App or without
// a matching project repository gets an error, never the Owner's token.

const (
	agentGitHubAuditOutcomeMinted  = "minted"
	agentGitHubAuditOutcomeRefused = "refused"
	agentGitHubAuditOutcomeFailed  = "failed"

	maxAgentGitHubTokenRequestBytes = 64 << 10
)

type agentGitHubTokenRequest struct {
	RepoURL  string   `json:"repo_url,omitempty"`
	RepoURLs []string `json:"repo_urls,omitempty"`
}

type agentGitHubToken struct {
	Owner     string   `json:"owner"`
	Repos     []string `json:"repos"`
	Token     string   `json:"token"`
	ExpiresAt string   `json:"expires_at"`
}

type agentGitHubTokenResponse struct {
	Login  string             `json:"login"`
	Email  string             `json:"email"`
	Tokens []agentGitHubToken `json:"tokens"`
}

// IssueAgentGitHubToken handles POST /api/agent/github/token.
//
// Task-token only: a member session or PAT is refused. The run's project
// repositories are resolved from the task (issue project, chat project,
// autopilot project, quick-create project, with the workspace repo list as
// fallback — the same precedence the claim path uses). A request may name a
// subset of those repositories; anything outside the project is refused.
func (h *Handler) IssueAgentGitHubToken(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent GitHub credentials require an agent task token")
		return
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent GitHub credentials require an agent task token")
		return
	}
	// The auth middleware resolved the task token's bound workspace into
	// X-Workspace-ID; resolveWorkspaceID returns that binding for task tokens.
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeErrorCode(w, http.StatusForbidden, "workspace_mismatch", "task token is not bound to a workspace")
		return
	}
	workspaceUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace id")
		return
	}

	var req agentGitHubTokenRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, maxAgentGitHubTokenRequestBytes)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}

	audit := agentGitHubAudit{
		workspaceID: workspaceUUID,
		task:        task,
		appSlug:     h.mmxAgentSlug(),
	}
	if run, ok := h.taskRun(r); ok {
		audit.userID = run.RuntimeOwnerID
	}

	allowed, err := h.resolveTaskProjectGitHubRepos(r.Context(), task, workspaceUUID)
	if err != nil {
		slog.WarnContext(r.Context(), "agent github token: resolve project repos failed",
			"task_id", uuidToString(task.ID), "workspace_id", workspaceID, "error", err)
		audit.recordRefused(r.Context(), h, "project_repos_unavailable", "could not resolve the run's project repositories")
		writeError(w, http.StatusInternalServerError, "failed to resolve the run's project repositories")
		return
	}
	if len(allowed) == 0 {
		audit.recordRefused(r.Context(), h, "no_project_repos", "the run's project has no GitHub repositories")
		writeErrorCode(w, http.StatusForbidden, "no_project_repos", "the run's project has no GitHub repositories")
		return
	}

	requested, refusal := selectAgentGitHubRepos(allowed, req)
	if refusal != "" {
		audit.recordRefused(r.Context(), h, "repo_not_in_project", refusal)
		writeErrorCode(w, http.StatusForbidden, "repo_not_in_project", refusal)
		return
	}

	if !h.MMXAgent.Enabled() {
		// Fail closed: never fall back to the webhook App, the daemon token or
		// the Owner's gh credentials.
		audit.recordFailed(r.Context(), h, "mmx_agent_app_not_configured", "the mmx-agent GitHub App is not configured on this server")
		writeErrorCode(w, http.StatusServiceUnavailable, "mmx_agent_app_not_configured", "agent GitHub identity is not configured on this server")
		return
	}

	byOwner := map[string][]string{}
	for _, repo := range requested {
		byOwner[repo.owner] = append(byOwner[repo.owner], repo.name)
	}
	// Implicit selection: skip repositories where the mmx-agent GitHub App
	// is not installed, so a project whose repositories span GitHub
	// organizations still mints for the ones it can reach. Explicit
	// selection (repo_url / repo_urls) keeps the fail-closed path below:
	// MintForRepos surfaces ErrNotInstalled and the request is refused
	// with the same app_not_installed result.
	if strings.TrimSpace(req.RepoURL) == "" && len(req.RepoURLs) == 0 {
		installed := map[string][]string{}
		for owner, repos := range byOwner {
			keep := make([]string, 0, len(repos))
			for _, repoName := range repos {
				ok, err := h.MMXAgent.RepoInstalled(r.Context(), owner, repoName)
				if err != nil {
					slog.WarnContext(r.Context(), "agent github token: installation check failed",
						"task_id", uuidToString(task.ID), "workspace_id", workspaceID, "owner", owner, "repo", repoName, "error", err)
					audit.recordFailed(r.Context(), h, "installation_check_failed", "failed to check whether the mmx-agent GitHub App is installed on a project repository")
					writeErrorCode(w, http.StatusBadGateway, "installation_check_failed", "failed to check the GitHub App installation for a project repository")
					return
				}
				if !ok {
					slog.InfoContext(r.Context(), "agent github token: App not installed on project repo, skipping",
						"task_id", uuidToString(task.ID), "workspace_id", workspaceID, "owner", owner, "repo", repoName)
					continue
				}
				keep = append(keep, repoName)
			}
			if len(keep) > 0 {
				installed[owner] = keep
			}
		}
		if len(installed) == 0 {
			reason, code, status := classifyAgentGitHubMintError(githubapp.ErrNotInstalled)
			audit.recordFailed(r.Context(), h, code, reason)
			writeErrorCode(w, status, code, reason)
			return
		}
		byOwner = installed
	}
	owners := make([]string, 0, len(byOwner))
	for owner := range byOwner {
		owners = append(owners, owner)
	}
	sort.Strings(owners)

	login, email := h.MMXAgent.BotIdentity(r.Context())
	resp := agentGitHubTokenResponse{Login: login, Email: email}
	for _, owner := range owners {
		repos := byOwner[owner]
		minted, err := h.MMXAgent.MintForRepos(r.Context(), owner, repos)
		if err != nil {
			reason, code, status := classifyAgentGitHubMintError(err)
			slog.WarnContext(r.Context(), "agent github token: mint failed",
				"task_id", uuidToString(task.ID), "workspace_id", workspaceID, "owner", owner, "repos", repos, "error", err)
			audit.recordFailed(r.Context(), h, code, reason)
			writeErrorCode(w, status, code, reason)
			return
		}
		audit.owner = owner
		audit.installationID = minted.InstallationID
		audit.repos = repos
		audit.permissions = minted.Permissions
		audit.expiresAt = minted.ExpiresAt
		if err := audit.recordMinted(r.Context(), h); err != nil {
			// One audit row per mint is an acceptance requirement: a token
			// whose mint could not be recorded is not handed out.
			slog.ErrorContext(r.Context(), "agent github token: audit insert failed",
				"task_id", uuidToString(task.ID), "workspace_id", workspaceID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to record the credential audit row")
			return
		}
		resp.Tokens = append(resp.Tokens, agentGitHubToken{
			Owner:     owner,
			Repos:     repos,
			Token:     minted.Token,
			ExpiresAt: minted.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

// agentGitHubIdentityEnabled reports whether the per-run mmx-agent GitHub
// identity should be enabled for a claim. It is on only when the mmx-agent
// App is configured and the workspace Git identity mode is not "bot" (the
// managed bot writes its own worktree identity). An empty/unknown mode
// (including a failed workspace read) is treated as non-bot so that, when the
// App is enabled, the run fails closed rather than falling back to the host
// identity.
func agentGitHubIdentityEnabled(mmxEnabled bool, mode string) bool {
	if !mmxEnabled {
		return false
	}
	return mode != AgentGitIdentityModeBot
}

func (h *Handler) mmxAgentSlug() string {
	if slug := h.MMXAgent.Slug(); slug != "" {
		return slug
	}
	return "mmx-agent"
}

type agentGitHubRepo struct {
	owner string
	name  string
}

// selectAgentGitHubRepos intersects the requested repositories with the run's
// project repositories. An empty request selects every project repository; a
// request naming a repository outside the project is refused.
func selectAgentGitHubRepos(allowed []agentGitHubRepo, req agentGitHubTokenRequest) ([]agentGitHubRepo, string) {
	allowedByKey := make(map[string]agentGitHubRepo, len(allowed))
	for _, repo := range allowed {
		allowedByKey[repo.owner+"/"+repo.name] = repo
	}
	raw := make([]string, 0, len(req.RepoURLs)+1)
	if strings.TrimSpace(req.RepoURL) != "" {
		raw = append(raw, req.RepoURL)
	}
	raw = append(raw, req.RepoURLs...)
	if len(raw) == 0 {
		return allowed, ""
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]agentGitHubRepo, 0, len(raw))
	for _, rawURL := range raw {
		owner, name, ok := parseGitHubOwnerRepo(rawURL)
		if !ok {
			return nil, "repository is not a GitHub repository URL"
		}
		key := owner + "/" + name
		repo, ok := allowedByKey[key]
		if !ok {
			return nil, "repository " + key + " is outside the run's project"
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, repo)
	}
	return out, ""
}

// resolveTaskProjectGitHubRepos resolves the GitHub repositories of the run's
// project using the same precedence as the claim path: project github_repo
// resources first, then the workspace repo list.
func (h *Handler) resolveTaskProjectGitHubRepos(ctx context.Context, task db.AgentTaskQueue, workspaceID pgtype.UUID) ([]agentGitHubRepo, error) {
	projectID, err := h.taskProjectID(ctx, task, workspaceID)
	if err != nil {
		return nil, err
	}
	projectCtx, err := h.resolveClaimProjectContext(ctx, projectID, workspaceID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(projectCtx.Repos))
	out := make([]agentGitHubRepo, 0, len(projectCtx.Repos))
	for _, repo := range projectCtx.Repos {
		owner, name, ok := parseGitHubOwnerRepo(repo.URL)
		if !ok {
			continue
		}
		key := owner + "/" + name
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, agentGitHubRepo{owner: owner, name: name})
	}
	return out, nil
}

// taskProjectID returns the project bound to the task's origin (issue, chat
// session, autopilot run or quick-create context). An invalid UUID means "no
// project", which falls back to the workspace repo list.
func (h *Handler) taskProjectID(ctx context.Context, task db.AgentTaskQueue, workspaceID pgtype.UUID) (pgtype.UUID, error) {
	switch {
	case task.IssueID.Valid:
		issue, err := h.Queries.GetIssue(ctx, task.IssueID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		if issue.WorkspaceID != workspaceID {
			return pgtype.UUID{}, nil
		}
		return issue.ProjectID, nil
	case task.ChatSessionID.Valid:
		cs, err := h.Queries.GetChatSession(ctx, task.ChatSessionID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		if cs.WorkspaceID != workspaceID {
			return pgtype.UUID{}, nil
		}
		var agentOwnerID pgtype.UUID
		if agent, err := h.Queries.GetAgent(ctx, task.AgentID); err == nil {
			agentOwnerID = agent.OwnerID
		}
		return h.chatRunProjectID(ctx, cs, task, agentOwnerID)
	case task.AutopilotRunID.Valid:
		run, err := h.Queries.GetAutopilotRun(ctx, task.AutopilotRunID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		ap, err := h.Queries.GetAutopilot(ctx, run.AutopilotID)
		if err != nil {
			return pgtype.UUID{}, err
		}
		if ap.WorkspaceID != workspaceID {
			return pgtype.UUID{}, nil
		}
		return ap.ProjectID, nil
	case task.Context != nil:
		var qc service.QuickCreateContext
		if json.Unmarshal(task.Context, &qc) == nil && qc.Type == service.QuickCreateContextType && strings.TrimSpace(qc.ProjectID) != "" {
			if parsed, err := util.ParseUUID(qc.ProjectID); err == nil {
				return parsed, nil
			}
		}
	}
	return pgtype.UUID{}, nil
}

func classifyAgentGitHubMintError(err error) (reason, code string, status int) {
	var rateLimited *githubapp.RateLimitError
	switch {
	case errors.Is(err, githubapp.ErrNotInstalled):
		return "the mmx-agent GitHub App is not installed on the run's project repository", "app_not_installed", http.StatusForbidden
	case errors.Is(err, githubapp.ErrPermissionsNotGranted):
		return "the mmx-agent GitHub App installation is missing a required permission", "app_permissions_missing", http.StatusBadGateway
	case errors.As(err, &rateLimited):
		return "GitHub rate limited the token request", "github_rate_limited", http.StatusBadGateway
	default:
		return "failed to mint the agent GitHub installation token", "mint_failed", http.StatusBadGateway
	}
}

// agentGitHubAudit accumulates the fields of one broker audit row.
type agentGitHubAudit struct {
	workspaceID    pgtype.UUID
	task           db.AgentTaskQueue
	userID         pgtype.UUID
	appSlug        string
	installationID int64
	owner          string
	repos          []string
	permissions    map[string]string
	expiresAt      time.Time
}

func (a *agentGitHubAudit) insert(ctx context.Context, h *Handler, outcome, reason string) error {
	permissions := a.permissions
	if len(permissions) == 0 {
		permissions = map[string]string{}
	}
	rawPermissions, err := json.Marshal(permissions)
	if err != nil {
		rawPermissions = []byte("{}")
	}
	repos := a.repos
	if repos == nil {
		repos = []string{}
	}
	expiresAt := pgtype.Timestamptz{}
	if !a.expiresAt.IsZero() {
		expiresAt = pgtype.Timestamptz{Time: a.expiresAt, Valid: true}
	}
	_, err = h.Queries.InsertAgentGitHubTokenAudit(ctx, db.InsertAgentGitHubTokenAuditParams{
		WorkspaceID:    a.workspaceID,
		TaskID:         a.task.ID,
		AgentID:        a.task.AgentID,
		UserID:         a.userID,
		AppSlug:        a.appSlug,
		InstallationID: a.installationID,
		Owner:          a.owner,
		Repos:          repos,
		Permissions:    rawPermissions,
		TokenExpiresAt: expiresAt,
		Outcome:        outcome,
		Reason:         reason,
	})
	return err
}

func (a *agentGitHubAudit) recordMinted(ctx context.Context, h *Handler) error {
	return a.insert(ctx, h, agentGitHubAuditOutcomeMinted, "")
}

func (a *agentGitHubAudit) recordRefused(ctx context.Context, h *Handler, code, reason string) {
	if err := a.insert(ctx, h, agentGitHubAuditOutcomeRefused, code+": "+reason); err != nil {
		slog.WarnContext(ctx, "agent github token: refused audit insert failed", "task_id", uuidToString(a.task.ID), "error", err)
	}
}

func (a *agentGitHubAudit) recordFailed(ctx context.Context, h *Handler, code, reason string) {
	if err := a.insert(ctx, h, agentGitHubAuditOutcomeFailed, code+": "+reason); err != nil {
		slog.WarnContext(ctx, "agent github token: failed audit insert failed", "task_id", uuidToString(a.task.ID), "error", err)
	}
}
