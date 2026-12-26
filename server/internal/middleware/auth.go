package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func uuidToString(u pgtype.UUID) string { return util.UUIDToString(u) }

// rejectDeniedUser writes the response and returns true when the
// authenticated user's account has been deleted, is temporarily disabled, or
// is outside ACCESS_ALLOWED_EMAILS. email is the credential's own email claim
// when it carries one; otherwise the allowlist resolves it from userID.
func rejectDeniedUser(w http.ResponseWriter, r *http.Request, userID, email, authPath string) bool {
	if err := auth.CheckAccountNotDeleted(r.Context(), userID); err != nil {
		if errors.Is(err, auth.ErrAccountDeleted) {
			slog.Info(
				"auth: deleted account rejected",
				"path", r.URL.Path,
				"user_id", userID,
				"auth_path", authPath,
			)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(auth.AccountDeletedBody))
			return true
		}
		slog.Error("auth: account state check failed", "path", r.URL.Path, "user_id", userID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "failed to verify account access")
		return true
	}
	if auth.IsTemporarilyDisabledUser(userID, email) {
		slog.Warn(
			"auth: temporarily disabled user rejected",
			"path", r.URL.Path,
			"user_id", userID,
			"auth_path", authPath,
		)
		writeError(w, http.StatusForbidden, auth.TemporarilyDisabledUserError)
		return true
	}
	if err := auth.CheckUserAccess(r.Context(), userID, email); err != nil {
		if errors.Is(err, auth.ErrAccessNotAllowed) {
			slog.Warn(
				"auth: user outside access allowlist rejected",
				"path", r.URL.Path,
				"user_id", userID,
				"auth_path", authPath,
			)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(auth.AccessNotAllowedBody))
			return true
		}
		slog.Error("auth: access allowlist check failed", "path", r.URL.Path, "user_id", userID, "error", err)
		writeError(w, http.StatusServiceUnavailable, "failed to verify account access")
		return true
	}
	return false
}

// Auth middleware validates JWT tokens or Personal Access Tokens.
// Token sources (in priority order):
//  1. Authorization: Bearer <token> header (PAT or JWT)
//  2. multica_auth HttpOnly cookie (JWT) — requires valid CSRF token for state-changing requests
//
// Sets X-User-ID and X-User-Email headers on the request for downstream handlers.
//
// patCache is optional; when non-nil, PAT lookups are cached with a short
// TTL (auth.AuthCacheTTL). On cache hit the middleware skips both the DB
// SELECT and the last_used_at UPDATE — last_used_at is therefore refreshed
// at most once per TTL window per token, not per request.
//
// cfSigner is optional; when non-nil, a session renewed here also gets fresh
// CloudFront cookies. It is wired into THIS middleware rather than left to
// RefreshCloudFrontCookies because renewal is what makes the two clocks
// diverge: every route group that can renew must re-sign, and only the
// renewer knows it renewed. A group that mounts Auth without the CDN
// middleware (the plugin bridge) would otherwise slide the session forward
// while leaving the CDN policy pinned to the original login.
//
// cloudPAT is optional; when non-nil, tokens with the mcn_ prefix are
// validated by calling the Multica Cloud Fleet service rather than the
// local DB. When nil (Fleet URL unset) mcn_ tokens are rejected at the
// prefix branch — we don't fall through to the mul_ / JWT paths, since
// an mcn_ string is by construction not a valid mul_ PAT or JWT.
func Auth(queries *db.Queries, patCache *auth.PATCache, cloudPAT *auth.CloudPATVerifier, cfSigner *auth.CloudFrontSigner) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// X-Actor-Source is server-set only — any value supplied by
			// the client is untrusted and discarded before the auth
			// branches run. Only the mat_ branch below re-sets it. This
			// is what prevents a client from sending a normal mul_ PAT
			// plus a forged `X-Actor-Source: member` (or anything else)
			// to convince a downstream handler that its request came
			// from a non-task-token path.
			r.Header.Del("X-Actor-Source")
			// X-Actor-Scope is server-set for the same reason (M-1145): only
			// the mag_ branch below re-sets it, from the token row's
			// admin_scope, so a client cannot claim admin scope.
			r.Header.Del("X-Actor-Scope")

			// Agent identity is server-set for exactly the same reason,
			// and the rest of the codebase already assumes it (see
			// resolveActor, actor_guards.go, CreateIssue). Only the mat_
			// branch below re-stamps these from the token row.
			//
			// Without the strip, resolveActor's pair requirement was not a
			// boundary: BOTH ids are readable by any workspace member
			// (GET /api/issues/{id}/task-runs returns agent_id + task_id),
			// so a member could replay a live pair on their own JWT/PAT and
			// be resolved as that agent — and, since MUL-6951, act with the
			// authority of that run's originator. MUL-3428, reported and
			// fixed in #4313.
			r.Header.Del("X-Agent-ID")
			r.Header.Del("X-Task-ID")
			// X-MMX-Acting-For-User-ID is server-set only: a client may send
			// X-MMX-Owner-Request, but never the resolved acting user.
			r.Header.Del("X-MMX-Acting-For-User-ID")

			tokenString, fromCookie := extractToken(r)
			if tokenString == "" {
				slog.Debug("auth: no token found", "path", r.URL.Path)
				http.Error(w, `{"error":"missing authorization"}`, http.StatusUnauthorized)
				return
			}

			// Cookie-based auth requires CSRF validation for state-changing methods.
			if fromCookie && !auth.ValidateCSRF(r) {
				slog.Debug("auth: CSRF validation failed", "path", r.URL.Path)
				http.Error(w, `{"error":"CSRF validation failed"}`, http.StatusForbidden)
				return
			}

			// Agent task token: "mat_" prefix. Minted by the server at
			// task-claim time and injected by the daemon into the agent
			// process. Authoritative for actor identity — the bound
			// (user_id, agent_id, task_id, workspace_id) triple is
			// written into request headers here, OVERRIDING whatever the
			// client sent, so a downstream actor-resolver cannot be
			// tricked by a client that strips or forges X-Agent-ID /
			// X-Task-ID. Human-only endpoints (e.g. agent env
			// management) reject requests authenticated this way; see
			// `actorSourceFromRequest`. MUL-2600.
			if strings.HasPrefix(tokenString, "mat_") {
				if queries == nil {
					http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
					return
				}
				hash := auth.HashToken(tokenString)
				tt, err := queries.GetTaskTokenByHash(r.Context(), hash)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						slog.Warn("auth: invalid task token", "path", r.URL.Path, "error", err)
						http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
						return
					}
					if r.Context().Err() == context.Canceled && errors.Is(err, context.Canceled) {
						w.WriteHeader(StatusClientClosedRequest)
						return
					}
					slog.Warn("auth: task token lookup unavailable", "path", r.URL.Path, "error", err)
					http.Error(w, `{"error":"task token lookup unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				userID := uuidToString(tt.UserID)
				if rejectDeniedUser(w, r, userID, "", "task_token") {
					return
				}
				// A workspace selector the run may not target is rejected here, BEFORE the overwrite
				// below erases what the client asked for. Silently
				// swapping the target let a request for workspace B run
				// against A (GitHub #9403).
				run := NewTaskRun(tt.UserID, tt.AgentOwnerID, tt.OriginatorUserID, tt.AccountableUserID)
				run.TaskID = tt.TaskID
				run.BoundWorkspaceID = tt.WorkspaceID
				run.AllowHumanTriggeredAdmin = tt.AllowHumanTriggeredAdmin
				run.AllowCrossWorkspace = tt.AllowCrossWorkspace
				targetWorkspaceID, explicit, ok := checkTaskTokenWorkspaceTarget(w, r, queries, run)
				if !ok {
					return
				}
				run.explicitWorkspace = explicit
				r.Header.Set("X-User-ID", userID)
				r.Header.Set("X-Agent-ID", uuidToString(tt.AgentID))
				r.Header.Set("X-Task-ID", uuidToString(tt.TaskID))
				r.Header.Set("X-Workspace-ID", targetWorkspaceID)
				// X-Actor-Source flags the auth path so resolveActor and
				// any owner-only handler can deny without re-querying the
				// token table. The value "task_token" is the only signal
				// this header is allowed to carry — strip anything else a
				// client tried to send.
				r.Header.Set("X-Actor-Source", "task_token")
				next.ServeHTTP(w, r.WithContext(WithTaskRun(r.Context(), run)))
				return
			}

			// Agent API token: "mag_" prefix. Minted by a human at
			// POST /api/agents/{id}/tokens and bound to one agent and one
			// workspace; meant for headless automation scripts (CI
			// notifiers, sweeps, screenshot jobs) that must act AS the
			// agent, not as the human. The lookup only resolves rows that
			// are active (revoked = FALSE AND expires_at > now()), so
			// revoked or expired tokens fall through to the 401 below.
			// The bound (agent_id, workspace_id, user_id) triple is
			// stamped into request headers here, OVERRIDING whatever the
			// client sent, and X-Actor-Source: agent_token marks the
			// request as a machine credential so human-only route groups
			// (see RequireHumanActor) reject it.
			if strings.HasPrefix(tokenString, "mag_") {
				if queries == nil {
					http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
					return
				}
				hash := auth.HashToken(tokenString)
				at, err := queries.GetAgentTokenByHash(r.Context(), hash)
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						slog.Warn("auth: invalid agent token", "path", r.URL.Path, "error", err)
						http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
						return
					}
					if r.Context().Err() == context.Canceled && errors.Is(err, context.Canceled) {
						w.WriteHeader(StatusClientClosedRequest)
						return
					}
					slog.Warn("auth: agent token lookup unavailable", "path", r.URL.Path, "error", err)
					http.Error(w, `{"error":"agent token lookup unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				userID := uuidToString(at.UserID)
				if rejectDeniedUser(w, r, userID, "", "agent_token") {
					return
				}
				// An agent token is bound to one agent and one workspace, and it
				// has no cross-workspace opt-in or originator to authorize a
				// retarget: every selector must name the bound workspace, or the
				// request is refused. This is the same resolver the task-token
				// branch uses (checkTaskTokenWorkspaceTarget, GitHub #9403),
				// so a workspace named in one form and not another — a duplicated
				// parameter, a mixed header/query pair, a non-canonical UUID —
				// is caught in both paths instead of only the first value each.
				// A mag_ run is never a trusted run, so it never retargets.
				run := NewTaskRun(at.UserID, at.AgentID, pgtype.UUID{}, pgtype.UUID{})
				run.BoundWorkspaceID = at.WorkspaceID
				targetWorkspaceID, _, ok := checkTaskTokenWorkspaceTarget(w, r, queries, run)
				if !ok {
					return
				}
				r.Header.Set("X-User-ID", userID)
				r.Header.Set("X-Agent-ID", uuidToString(at.AgentID))
				r.Header.Set("X-Workspace-ID", targetWorkspaceID)
				r.Header.Set("X-Actor-Source", "agent_token")
				// An admin-scoped token (minted by the workspace owner, M-1145)
				// carries X-Actor-Scope: admin; the trusted-agent guards admit
				// it with an audit log line. Ordinary tokens never get it.
				if at.AdminScope {
					r.Header.Set("X-Actor-Scope", "admin")
				}
				// M-1195: honour an Owner-requested mark only when the token has
				// the switch on and its creator is still a workspace owner.
				actingFor := ""
				if at.ActForCreator && r.Header.Get("X-MMX-Owner-Request") == "1" {
					member, merr := queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
						UserID:      at.UserID,
						WorkspaceID: at.WorkspaceID,
					})
					if merr == nil && member.Role == "owner" {
						actingFor = userID
					}
				}
				if actingFor != "" {
					r.Header.Set("X-MMX-Acting-For-User-ID", actingFor)
				}
				go queries.UpdateAgentTokenLastUsed(context.Background(), at.ID)
				ctx := r.Context()
				if actingFor != "" {
					ctx = context.WithValue(ctx, actingForUserKey{}, actingFor)
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			// Cloud Node PAT: "mcn_" prefix. Verified by calling the
			// Multica Cloud Fleet service — Cloud (not us) is the
			// authoritative owner of the token's status and owner_id
			// binding. We never look at the local
			// personal_access_tokens table for this prefix; an mcn_
			// string is not a valid mul_ value, so falling through
			// would just be a redundant DB miss. When the verifier
			// is unconfigured (no MULTICA_CLOUD_URL) we reject
			// at this branch rather than treating the token as a
			// JWT/PAT — failing closed avoids a misconfigured prod
			// silently downgrading auth.
			//
			// After Cloud confirms the token, we also confirm that
			// the returned owner_id maps to a real local user. The
			// Cloud `owner_id` and our `users.id` share the same UUID
			// space by contract, so this is a defense in depth: a
			// missing user means the local row was deleted out from
			// under a still-active node, or something is forging
			// owner_ids — either way we must not let the request
			// pass with a phantom X-User-ID.
			if strings.HasPrefix(tokenString, auth.CloudPATPrefix) {
				if cloudPAT == nil {
					slog.Warn("auth: mcn_ token presented but cloud verifier not configured", "path", r.URL.Path)
					http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
					return
				}
				identity, err := cloudPAT.Verify(r.Context(), tokenString, ownerLookupFor(queries))
				if err != nil {
					if errors.Is(err, auth.ErrCloudPATInvalid) {
						slog.Warn("auth: cloud rejected mcn_ token", "path", r.URL.Path, "error", err)
						http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
						return
					}
					// Cloud unreachable / 5xx / decode error. We surface
					// 503 so callers (CLI / daemon) can retry — a 401
					// here would tell them to throw out a valid token.
					slog.Warn("auth: cloud pat verify unavailable", "path", r.URL.Path, "error", err)
					http.Error(w, `{"error":"cloud pat verifier unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				if rejectDeniedUser(w, r, identity.OwnerID, "", "cloud_pat") {
					return
				}
				r.Header.Set("X-User-ID", identity.OwnerID)
				// Tag the auth path so account-level guards (e.g.
				// handler.RequireHumanActor on /api/cloud-billing/*)
				// can distinguish a cloud-node machine credential
				// from a human PAT/JWT. Mirrors the mat_ branch's
				// stamp of "task_token" — both are server-set,
				// authoritative, and stripped from any client-
				// supplied value at the top of this middleware. Same
				// rationale as MUL-2600: a machine credential
				// (running agent or running cloud node) must not be
				// treated as the owner having approved an account-
				// level action.
				r.Header.Set("X-Actor-Source", "cloud_pat")
				next.ServeHTTP(w, r)
				return
			}

			// PAT: tokens starting with "mul_"
			if strings.HasPrefix(tokenString, "mul_") {
				patAuth, ok := resolvePAT(w, r, queries, patCache, tokenString, "pat")
				if !ok {
					return
				}
				if !auth.PATAllowsREST(patAuth.Scopes) {
					slog.Warn("auth: scoped PAT rejected on REST API", "path", r.URL.Path, "user_id", patAuth.UserID)
					writeError(w, http.StatusForbidden, "token scope does not allow REST API access")
					return
				}
				r.Header.Set("X-User-ID", patAuth.UserID)
				next.ServeHTTP(w, r.WithContext(withPersonalAccessToken(r.Context(), patAuth)))
				return
			}

			// JWT
			token, err := jwt.Parse(tokenString, func(token *jwt.Token) (any, error) {
				if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
					return nil, jwt.ErrSignatureInvalid
				}
				return auth.JWTSecret(), nil
			})
			if err != nil || !token.Valid {
				slog.Warn("auth: invalid token", "path", r.URL.Path, "error", err)
				http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
				return
			}

			claims, ok := token.Claims.(jwt.MapClaims)
			if !ok {
				slog.Warn("auth: invalid claims", "path", r.URL.Path)
				http.Error(w, `{"error":"invalid claims"}`, http.StatusUnauthorized)
				return
			}

			sub, ok := claims["sub"].(string)
			if !ok || strings.TrimSpace(sub) == "" {
				slog.Warn("auth: invalid claims", "path", r.URL.Path)
				http.Error(w, `{"error":"invalid claims"}`, http.StatusUnauthorized)
				return
			}
			email, _ := claims["email"].(string)
			if rejectDeniedUser(w, r, sub, email, "jwt") {
				return
			}
			r.Header.Set("X-User-ID", sub)
			if email != "" {
				r.Header.Set("X-User-Email", email)
			}

			// Sliding session: a browser that keeps using the app keeps its
			// cookie, instead of being logged out on the anniversary of its
			// login. No-op until the session drops below half its TTL
			// (MUL-7436).
			r = renewCookieSession(w, r, claims, fromCookie, cfSigner)

			next.ServeHTTP(w, r)
		})
	}
}

// extractToken returns the bearer token and whether it came from a cookie.
// Priority: Authorization header > multica_auth cookie.
func extractToken(r *http.Request) (token string, fromCookie bool) {
	if authHeader := r.Header.Get("Authorization"); authHeader != "" {
		tokenString := strings.TrimPrefix(authHeader, "Bearer ")
		if tokenString != authHeader {
			return tokenString, false
		}
	}

	if cookie, err := r.Cookie(auth.AuthCookieName); err == nil && cookie.Value != "" {
		return cookie.Value, true
	}

	return "", false
}

// resolvePAT validates a raw mul_ Personal Access Token against patCache and
// Postgres, applies deleted/disabled/allowlist checks, and returns its verified
// authorization metadata. Writes an HTTP error and returns ok=false on failure.
func resolvePAT(w http.ResponseWriter, r *http.Request, queries *db.Queries, patCache *auth.PATCache, tokenString, authPath string) (PATAuth, bool) {
	hash := auth.HashToken(tokenString)

	if entry, ok := patCache.GetEntry(r.Context(), hash); ok {
		if rejectDeniedUser(w, r, entry.UserID, "", authPath+"_cache") {
			return PATAuth{}, false
		}
		return PATAuth{
			UserID:      entry.UserID,
			TokenID:     entry.TokenID,
			TokenName:   entry.TokenName,
			TokenPrefix: entry.TokenPrefix,
			Scopes:      entry.Scopes,
			WorkspaceID: entry.WorkspaceID,
		}, true
	}

	if queries == nil {
		http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
		return PATAuth{}, false
	}
	pat, err := queries.GetPersonalAccessTokenByHash(r.Context(), hash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("auth: invalid PAT", "path", r.URL.Path, "error", err)
			http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
			return PATAuth{}, false
		}
		if r.Context().Err() == context.Canceled && errors.Is(err, context.Canceled) {
			w.WriteHeader(StatusClientClosedRequest)
			return PATAuth{}, false
		}
		slog.Warn("auth: PAT lookup unavailable", "path", r.URL.Path, "error", err)
		http.Error(w, `{"error":"pat lookup unavailable"}`, http.StatusServiceUnavailable)
		return PATAuth{}, false
	}

	userID := uuidToString(pat.UserID)
	if rejectDeniedUser(w, r, userID, "", authPath) {
		return PATAuth{}, false
	}

	wsID := ""
	if pat.WorkspaceID.Valid {
		wsID = uuidToString(pat.WorkspaceID)
	}
	entry := auth.CachedPAT{
		UserID:      userID,
		TokenID:     uuidToString(pat.ID),
		TokenName:   pat.Name,
		TokenPrefix: pat.TokenPrefix,
		Scopes:      pat.Scopes,
		WorkspaceID: wsID,
	}

	var expiresAt time.Time
	if pat.ExpiresAt.Valid {
		expiresAt = pat.ExpiresAt.Time
	}
	patCache.SetEntry(r.Context(), hash, entry, auth.TTLForExpiry(time.Now(), expiresAt))

	// Cache miss = TTL expired (or first use after revoke / process restart).
	// Refresh last_used_at; subsequent hits within the TTL window skip this write.
	go queries.UpdatePersonalAccessTokenLastUsed(context.Background(), pat.ID)

	return PATAuth{
		UserID:      userID,
		TokenID:     entry.TokenID,
		TokenName:   pat.Name,
		TokenPrefix: pat.TokenPrefix,
		Scopes:      pat.Scopes,
		WorkspaceID: wsID,
	}, true
}

// MCPAuth authenticates external callers to the public MCP gateway (/mcp and
// /w/{slug}/mcp). It accepts Bearer OAuth 2.1 access tokens (moa_) and Personal
// Access Tokens (mul_), refusing browser cookies (no CSRF surface), JWTs, and
// mat_ agent task tokens. Every authenticated request is stamped with
// X-Actor-Source: mcp so downstream handlers always classify it as a machine
// credential and deny human-only routes.
func MCPAuth(queries *db.Queries, patCache *auth.PATCache) func(http.Handler) http.Handler {
	return MCPAuthWithPublicURL(queries, patCache, "")
}

// MCPAuthWithPublicURL is like MCPAuth but uses publicAPIURL (when non-empty)
// to emit RFC 9728 resource_metadata URLs in WWW-Authenticate challenge headers.
func MCPAuthWithPublicURL(queries *db.Queries, patCache *auth.PATCache, publicAPIURL string) func(http.Handler) http.Handler {
	trimmedPublic := strings.TrimRight(strings.TrimSpace(publicAPIURL), "/")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Del("X-Actor-Source")
			r.Header.Del("X-Actor-Scope")
			r.Header.Del("X-Agent-ID")
			r.Header.Del("X-Task-ID")
			// X-MMX-Acting-For-User-ID is server-set only: a client may send
			// X-MMX-Owner-Request, but never the resolved acting user.
			r.Header.Del("X-MMX-Acting-For-User-ID")
			r.Header.Del("X-User-ID")
			r.Header.Del("X-User-Email")

			wwwChallenge := func(errCode string) string {
				metaURL := mcpResourceMetadataURL(trimmedPublic, r)
				parts := []string{`Bearer realm="multica-mcp"`}
				if metaURL != "" {
					parts = append(parts, `resource_metadata="`+metaURL+`"`)
				}
				if errCode != "" {
					parts = append(parts, `error="`+errCode+`"`)
				}
				return strings.Join(parts, ", ")
			}

			authHeader := r.Header.Get("Authorization")
			tokenString, ok := strings.CutPrefix(authHeader, "Bearer ")
			tokenString = strings.TrimSpace(tokenString)
			if !ok || tokenString == "" {
				w.Header().Set("WWW-Authenticate", wwwChallenge(""))
				writeError(w, http.StatusUnauthorized, "missing bearer token")
				return
			}

			var patAuth PATAuth
			switch {
			case strings.HasPrefix(tokenString, "moa_"):
				resolved, resolvedOK := resolveMCPOAuthAccessToken(w, r, queries, tokenString, wwwChallenge("invalid_token"))
				if !resolvedOK {
					return
				}
				patAuth = resolved
			case strings.HasPrefix(tokenString, "mul_"):
				w.Header().Set("WWW-Authenticate", wwwChallenge("invalid_token"))
				resolved, resolvedOK := resolvePAT(w, r, queries, patCache, tokenString, "mcp_pat")
				if !resolvedOK {
					return
				}
				w.Header().Del("WWW-Authenticate")
				resolved.AuthType = "pat"
				patAuth = resolved
			default:
				w.Header().Set("WWW-Authenticate", wwwChallenge("invalid_token"))
				writeError(w, http.StatusUnauthorized, "MCP requires an OAuth access token (moa_) or personal access token (mul_)")
				return
			}

			if !auth.PATAllowsMCPRead(patAuth.Scopes) {
				writeError(w, http.StatusForbidden, "token scope does not allow MCP access")
				return
			}

			r.Header.Set("X-User-ID", patAuth.UserID)
			r.Header.Set("X-Actor-Source", "mcp")
			next.ServeHTTP(w, r.WithContext(withPersonalAccessToken(r.Context(), patAuth)))
		})
	}
}

func resolveMCPOAuthAccessToken(w http.ResponseWriter, r *http.Request, queries *db.Queries, rawToken, wwwAuthenticate string) (PATAuth, bool) {
	if queries == nil {
		w.Header().Set("WWW-Authenticate", wwwAuthenticate)
		writeError(w, http.StatusUnauthorized, "invalid or expired token")
		return PATAuth{}, false
	}
	hash := auth.HashToken(rawToken)
	row, err := queries.GetActiveMCPOAuthAccessTokenByHash(r.Context(), hash)
	if err != nil {
		w.Header().Set("WWW-Authenticate", wwwAuthenticate)
		writeError(w, http.StatusUnauthorized, "invalid or expired token")
		return PATAuth{}, false
	}
	userID := uuidToString(row.UserID)
	if rejectDeniedUser(w, r, userID, "", "mcp_oauth") {
		return PATAuth{}, false
	}
	go func(grantID pgtype.UUID) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = queries.TouchMCPOAuthGrantLastUsed(ctx, grantID)
	}(row.GrantID)

	return PATAuth{
		UserID:      userID,
		TokenPrefix: row.TokenPrefix,
		Scopes:      row.Scopes,
		WorkspaceID: uuidToString(row.WorkspaceID),
		AuthType:    "oauth",
		GrantID:     uuidToString(row.GrantID),
		ClientName:  row.ClientName,
	}, true
}

func mcpResourceMetadataURL(publicAPIURL string, r *http.Request) string {
	origin := publicAPIURL
	if origin == "" && r != nil {
		proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
		if proto != "http" && proto != "https" {
			if r.TLS != nil {
				proto = "https"
			} else {
				proto = "http"
			}
		}
		host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if host != "" {
			origin = proto + "://" + host
		}
	}
	reqPath := "/mcp"
	if r != nil && strings.TrimSpace(r.URL.Path) != "" {
		reqPath = strings.TrimRight(r.URL.Path, "/")
		if reqPath == "" {
			reqPath = "/mcp"
		}
	}
	if origin == "" {
		return "/.well-known/oauth-protected-resource" + reqPath
	}
	return origin + "/.well-known/oauth-protected-resource" + reqPath
}

// Acting-for-user context helpers (M-1195). The auth middleware sets these
// when an approved mag_ token carries a valid Owner-request mark.
type actingForUserKey struct{}

func WithActingForUser(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, actingForUserKey{}, userID)
}

func ActingForUserIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(actingForUserKey{}).(string); ok {
		return v
	}
	return ""
}
