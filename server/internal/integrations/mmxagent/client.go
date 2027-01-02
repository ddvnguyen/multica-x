// Package mmxagent is the server-side client for the `mmx-agent` GitHub App —
// the App that gives agent runs their own GitHub identity (M-940 S1).
//
// It is deliberately separate from the webhook App used by ghsnapshot: its
// credentials come from MMX_AGENT_GITHUB_* variables, it holds no shared token
// cache, and every call mints a fresh installation token scoped to the
// repositories the caller names. The App private key never leaves the server.
package mmxagent

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/githubapp"
)

const (
	// EnvAppID / EnvAppPrivateKey configure the mmx-agent App. Both unset
	// disables the broker (fail closed); one set without the other is an
	// operator error.
	EnvAppID         = "MMX_AGENT_GITHUB_APP_ID"
	EnvAppPrivateKey = "MMX_AGENT_GITHUB_APP_PRIVATE_KEY"
	// EnvAppSlug is the App's GitHub slug; the bot login is "<slug>[bot]".
	// Defaults to "mmx-agent".
	EnvAppSlug = "MMX_AGENT_GITHUB_APP_SLUG"
	// EnvAPIBase overrides the GitHub REST base URL (tests, GHES).
	EnvAPIBase = "MMX_AGENT_GITHUB_API_BASE"
	// EnvBotUserID optionally pins the bot account's numeric GitHub user ID so
	// the noreply commit email needs no lookup.
	EnvBotUserID = "MMX_AGENT_GITHUB_BOT_USER_ID"

	// DefaultSlug is the App name from the M-940 design.
	DefaultSlug = "mmx-agent"

	installationCacheTTL = 10 * time.Minute
)

// TokenPermissions is the permission set every minted token carries. It is the
// App's configured grant from M-940 (Revision 7): contents, pull requests,
// issues, workflows and actions write. `checks` is requested only when the
// installation actually grants it (preflight on 2026-12-25 showed it absent,
// so it is omitted here); a repo's check runs stay readable via `gh run
// list`/`gh run view`. No administration, environments or deployments.
// metadata:read is implicit on every installation token.
var TokenPermissions = map[string]string{
	"contents":      "write",
	"pull_requests": "write",
	"issues":        "write",
	"workflows":     "write",
	"actions":       "write",
}

// Config is the explicit constructor input (tests use it directly; production
// reads it from the environment with NewClientFromEnv).
type Config struct {
	AppID      string
	PrivateKey string
	APIBase    string
	Slug       string
	BotUserID  int64
	HTTPClient *http.Client
	Now        func() time.Time
}

// Client mints repo-scoped installation tokens for the mmx-agent App.
type Client struct {
	appID      string
	key        *rsa.PrivateKey
	apiBase    string
	slug       string
	botUserID  int64
	httpClient *http.Client
	now        func() time.Time

	mu               sync.Mutex
	installations    map[string]installationEntry
	botUserIDByLogin map[string]int64
}

type installationEntry struct {
	id      int64
	expires time.Time
}

// NewClientFromEnv builds the mmx-agent client from MMX_AGENT_GITHUB_* env.
//
//   - App ID and key both unset → (nil, nil): the broker is not configured and
//     every mint fails closed.
//   - Only one of the two set, or a malformed key → (nil, err): an
//     operator-actionable misconfiguration.
func NewClientFromEnv() (*Client, error) {
	appID := strings.TrimSpace(os.Getenv(EnvAppID))
	pemKey := strings.TrimSpace(os.Getenv(EnvAppPrivateKey))
	if appID == "" && pemKey == "" {
		return nil, nil
	}
	if appID == "" || pemKey == "" {
		return nil, fmt.Errorf("%s and %s must both be set", EnvAppID, EnvAppPrivateKey)
	}
	var botUserID int64
	if raw := strings.TrimSpace(os.Getenv(EnvBotUserID)); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
			botUserID = id
		}
	}
	return NewClient(Config{
		AppID:      appID,
		PrivateKey: pemKey,
		APIBase:    strings.TrimSpace(os.Getenv(EnvAPIBase)),
		Slug:       strings.TrimSpace(os.Getenv(EnvAppSlug)),
		BotUserID:  botUserID,
	})
}

// NewClient validates the config and builds a client. A nil HTTPClient gets a
// bounded default; an empty APIBase or Slug gets the GitHub default.
func NewClient(cfg Config) (*Client, error) {
	appID := strings.TrimSpace(cfg.AppID)
	if appID == "" {
		return nil, fmt.Errorf("%s is required", EnvAppID)
	}
	key, err := githubapp.ParsePrivateKey(cfg.PrivateKey)
	if err != nil {
		return nil, err
	}
	apiBase := strings.TrimSpace(cfg.APIBase)
	if apiBase == "" {
		apiBase = githubapp.DefaultAPIBase
	}
	slug := strings.TrimSpace(cfg.Slug)
	if slug == "" {
		slug = DefaultSlug
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Client{
		appID:            appID,
		key:              key,
		apiBase:          apiBase,
		slug:             slug,
		botUserID:        cfg.BotUserID,
		httpClient:       httpClient,
		now:              now,
		installations:    map[string]installationEntry{},
		botUserIDByLogin: map[string]int64{},
	}, nil
}

// Enabled reports whether the client is configured. A nil client is disabled.
func (c *Client) Enabled() bool { return c != nil && c.key != nil }

// Slug returns the App slug (e.g. "mmx-agent").
func (c *Client) Slug() string {
	if c == nil {
		return ""
	}
	return c.slug
}

// MintForRepos mints a fresh 1-hour installation token for owner/repos. Every
// repository must belong to the same installation; the token is requested with
// exactly the named repositories and TokenPermissions, and a response that
// grants anything else is refused.
func (c *Client) MintForRepos(ctx context.Context, owner string, repos []string) (githubapp.Token, error) {
	if !c.Enabled() {
		return githubapp.Token{}, errors.New("mmx-agent GitHub App is not configured")
	}
	owner = strings.ToLower(strings.TrimSpace(owner))
	if owner == "" {
		return githubapp.Token{}, errors.New("repository owner is required")
	}
	normalized := normalizeRepos(repos)
	if len(normalized) == 0 {
		return githubapp.Token{}, errors.New("at least one repository is required")
	}
	appJWT, err := githubapp.SignAppJWT(c.appID, c.key, c.now())
	if err != nil {
		return githubapp.Token{}, err
	}
	var installationID int64
	for _, repo := range normalized {
		id, err := c.installationForRepo(ctx, appJWT, owner, repo)
		if err != nil {
			return githubapp.Token{}, err
		}
		if installationID == 0 {
			installationID = id
		} else if installationID != id {
			return githubapp.Token{}, fmt.Errorf("repositories %s/%s span multiple GitHub App installations", owner, repo)
		}
	}
	minted, err := githubapp.MintInstallationToken(ctx, c.httpClient, c.apiBase, appJWT, installationID, normalized, TokenPermissions)
	if err != nil {
		return githubapp.Token{}, err
	}
	for _, granted := range minted.Repositories {
		if !strings.EqualFold(granted.Owner, owner) {
			return githubapp.Token{}, fmt.Errorf("github installation token: owner mismatch for %s/%s", granted.Owner, granted.Name)
		}
	}
	return minted, nil
}

// RepoInstalled reports whether the mmx-agent GitHub App is installed on
// owner/repo. It returns (true, nil) when installed, (false, nil) when the
// App is not installed, and (false, err) for other failures (network, auth,
// rate limit). Lookups share the installation cache with MintForRepos.
func (c *Client) RepoInstalled(ctx context.Context, owner, repo string) (bool, error) {
	if !c.Enabled() {
		return false, errors.New("mmx-agent GitHub App is not configured")
	}
	owner = strings.ToLower(strings.TrimSpace(owner))
	repo = strings.TrimSpace(repo)
	if owner == "" || repo == "" {
		return false, errors.New("repository owner and name are required")
	}
	appJWT, err := githubapp.SignAppJWT(c.appID, c.key, c.now())
	if err != nil {
		return false, err
	}
	_, err = c.installationForRepo(ctx, appJWT, owner, repo)
	if err != nil {
		if errors.Is(err, githubapp.ErrNotInstalled) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (c *Client) installationForRepo(ctx context.Context, appJWT, owner, repo string) (int64, error) {
	key := owner + "/" + repo
	now := c.now()
	c.mu.Lock()
	if entry, ok := c.installations[key]; ok && now.Before(entry.expires) {
		c.mu.Unlock()
		return entry.id, nil
	}
	c.mu.Unlock()
	id, err := githubapp.FindInstallationForRepo(ctx, c.httpClient, c.apiBase, appJWT, owner, repo)
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.installations[key] = installationEntry{id: id, expires: now.Add(installationCacheTTL)}
	c.mu.Unlock()
	return id, nil
}

// BotIdentity returns the App bot's GitHub login and noreply commit email.
// GitHub requires the bot account's numeric user ID in
// `<id>+<slug>[bot]@users.noreply.github.com`; when it cannot be resolved the
// login-based noreply address is used so commits still carry a stable bot
// identity.
func (c *Client) BotIdentity(ctx context.Context) (login, email string) {
	if c == nil {
		return "", ""
	}
	login = c.slug + "[bot]"
	id := c.botUserID
	if id <= 0 {
		id = c.lookupBotUserID(ctx, login)
	}
	if id > 0 {
		return login, fmt.Sprintf("%d+%s@users.noreply.github.com", id, login)
	}
	return login, login + "@users.noreply.github.com"
}

func (c *Client) lookupBotUserID(ctx context.Context, login string) int64 {
	key := strings.ToLower(login)
	c.mu.Lock()
	if id, ok := c.botUserIDByLogin[key]; ok {
		c.mu.Unlock()
		return id
	}
	c.mu.Unlock()
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(c.apiBase, "/") + "/users/" + url.PathEscape(login)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "multica")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return 0
	}
	var payload struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil || payload.ID <= 0 {
		return 0
	}
	c.mu.Lock()
	c.botUserIDByLogin[key] = payload.ID
	c.mu.Unlock()
	return payload.ID
}

func normalizeRepos(repos []string) []string {
	seen := make(map[string]struct{}, len(repos))
	out := make([]string, 0, len(repos))
	for _, raw := range repos {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}
