// Package githubapp holds the GitHub App authentication primitives shared by
// every App-backed integration in the server: App JWT signing, installation
// lookup, and installation access token minting.
//
// The package is deliberately stateless and credential-agnostic: callers pass
// the App ID, private key and API base they were configured with, so the
// webhook App (ghsnapshot) and the agent identity App (mmxagent) never share a
// token cache or a key. Token material and App keys are treated as opaque
// secrets and never appear in an error message.
package githubapp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// DefaultAPIBase is GitHub's public REST API root.
const DefaultAPIBase = "https://api.github.com"

// ErrNotInstalled reports that the App is not installed on the requested
// repository (GitHub answers 404 for a repo the App cannot see).
var ErrNotInstalled = errors.New("github app is not installed on the repository")

// ErrPermissionsNotGranted reports that the installation has not granted one
// of the permissions the caller asked the token to carry.
var ErrPermissionsNotGranted = errors.New("github app installation has not granted the requested permissions")

// RateLimitError signals that GitHub asked the caller to back off.
// RetryAfter is how long to wait before retrying.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("github rate limited, retry after %s", e.RetryAfter)
}

func isRateLimited(resp *http.Response, body []byte) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" {
		return true
	}
	var failure struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &failure) != nil {
		return false
	}
	message := strings.ToLower(failure.Message)
	return strings.Contains(message, "secondary rate limit") || strings.Contains(message, "abuse detection")
}

// rateLimitFromResponse builds a RateLimitError from GitHub's throttling
// headers. Retry-After (seconds) wins; then X-RateLimit-Reset (unix seconds);
// otherwise a conservative 60s. The wait is clamped to [1s, 5m].
func rateLimitFromResponse(resp *http.Response, now time.Time) *RateLimitError {
	wait := time.Minute
	if v := resp.Header.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs >= 0 {
			wait = time.Duration(secs) * time.Second
		}
	} else if v := resp.Header.Get("X-RateLimit-Reset"); v != "" {
		if unix, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			if d := time.Unix(unix, 0).Sub(now); d > 0 {
				wait = d
			}
		}
	}
	if wait < time.Second {
		wait = time.Second
	}
	if wait > 5*time.Minute {
		wait = 5 * time.Minute
	}
	return &RateLimitError{RetryAfter: wait}
}

// Repository is one repository granted to a minted installation token.
type Repository struct {
	Owner string
	Name  string
}

// Token is the result of minting an installation access token.
type Token struct {
	Token          string
	ExpiresAt      time.Time
	Permissions    map[string]string
	Repositories   []Repository
	InstallationID int64
}

// ParsePrivateKey parses a PEM-encoded RSA private key. The error never
// includes key material.
func ParsePrivateKey(pemKey string) (*rsa.PrivateKey, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(strings.TrimSpace(pemKey)))
	if err != nil {
		return nil, errors.New("parse GitHub App private key: invalid PEM")
	}
	return key, nil
}

// SignAppJWT mints the short-lived RS256 JWT GitHub requires for
// App-authenticated calls. iat is back-dated 60s to absorb clock skew and exp
// is capped at 9 minutes (GitHub's ceiling is 10).
func SignAppJWT(appID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	if strings.TrimSpace(appID) == "" || key == nil {
		return "", errors.New("github app credentials are not configured")
	}
	claims := jwt.MapClaims{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strings.TrimSpace(appID),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signed, err := tok.SignedString(key)
	if err != nil {
		return "", errors.New("sign App JWT failed")
	}
	return signed, nil
}

// MintInstallationToken exchanges an App JWT for an installation access token.
//
// When repositories is non-empty the token is restricted to exactly those
// repository names; when permissions is non-empty the token carries only those
// permissions (GitHub rejects a request for a permission the installation was
// not granted). With both empty the token carries the installation's full
// grant, which is what the webhook App's read-only snapshot client wants.
//
// The response is validated: a token that GitHub scoped to repositories
// outside the requested set is refused rather than returned.
func MintInstallationToken(
	ctx context.Context,
	client *http.Client,
	apiBase string,
	appJWT string,
	installationID int64,
	repositories []string,
	permissions map[string]string,
) (Token, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = DefaultAPIBase
	}
	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimRight(apiBase, "/"), installationID)

	var body io.Reader
	if len(repositories) > 0 || len(permissions) > 0 {
		payload := map[string]any{}
		if len(repositories) > 0 {
			payload["repositories"] = repositories
		}
		if len(permissions) > 0 {
			payload["permissions"] = permissions
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return Token{}, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+appJWT)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return Token{}, errors.New("cannot reach GitHub to mint an installation token")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if isRateLimited(resp, raw) {
		return Token{}, rateLimitFromResponse(resp, time.Now())
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusForbidden {
			var refusal struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(raw, &refusal) == nil && strings.Contains(strings.ToLower(refusal.Message), "permissions requested are not granted") {
				return Token{}, ErrPermissionsNotGranted
			}
		}
		// Never echo the body — a token-mint failure body can contain
		// sensitive hints; the status code is enough to diagnose.
		return Token{}, fmt.Errorf("github installation token: unexpected status %d", resp.StatusCode)
	}
	var parsed struct {
		Token        string            `json:"token"`
		ExpiresAt    string            `json:"expires_at"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Token{}, errors.New("github installation token: malformed response")
	}
	if parsed.Token == "" {
		return Token{}, errors.New("github installation token: empty token")
	}
	expiry := time.Now().Add(time.Hour)
	if parsed.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, parsed.ExpiresAt); err == nil {
			expiry = t
		}
	}
	out := Token{
		Token:          parsed.Token,
		ExpiresAt:      expiry,
		Permissions:    parsed.Permissions,
		InstallationID: installationID,
	}
	for _, repo := range parsed.Repositories {
		out.Repositories = append(out.Repositories, Repository{Owner: repo.Owner.Login, Name: repo.Name})
	}
	if len(repositories) > 0 {
		allowed := make(map[string]struct{}, len(repositories))
		for _, name := range repositories {
			allowed[strings.ToLower(name)] = struct{}{}
		}
		if len(out.Repositories) == 0 || len(out.Repositories) > len(allowed) {
			return Token{}, errors.New("github installation token: repository scope mismatch")
		}
		for _, granted := range out.Repositories {
			if _, ok := allowed[strings.ToLower(granted.Name)]; !ok {
				return Token{}, fmt.Errorf("github installation token: unrequested repository %s/%s", granted.Owner, granted.Name)
			}
		}
	}
	return out, nil
}

// FindInstallationForRepo resolves the installation of the App that covers
// owner/repo. GitHub answers 404 when the App is not installed on the repo.
func FindInstallationForRepo(ctx context.Context, client *http.Client, apiBase, appJWT, owner, repo string) (int64, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = DefaultAPIBase
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/installation",
		strings.TrimRight(apiBase, "/"),
		url.PathEscape(owner),
		url.PathEscape(repo),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+appJWT)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return 0, errors.New("cannot reach GitHub to resolve the app installation")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return 0, ErrNotInstalled
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("github app installation lookup: unexpected status %d", resp.StatusCode)
	}
	var parsed struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.ID <= 0 {
		return 0, errors.New("github app installation lookup: malformed response")
	}
	return parsed.ID, nil
}
