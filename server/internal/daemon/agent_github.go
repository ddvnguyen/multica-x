package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

// M-940 S1: per-run agent GitHub identity.
//
// Every run gets its own GH_CONFIG_DIR and GIT_CONFIG_GLOBAL so it never reads
// the daemon user's ~/.config/gh login or ~/.gitconfig identity/credential
// helpers. When the server's mmx-agent credential broker is configured, the
// daemon mints a 1-hour installation token scoped to the run's project repos,
// writes it to gh's hosts.yml, and refreshes it before expiry. Git fetches and
// pushes go through a credential helper that asks the broker for a fresh token
// on every operation, so a run longer than an hour keeps working. Commits are
// authored as "<Agent name> (mmx)" with a Run-Id trailer naming the task.

const (
	agentGitHubDirName         = "agent-github"
	agentGitHubConfigDirName   = "gh-config"
	agentGitHubGitConfigName   = "gitconfig"
	agentGitHubHelperName      = "mmx-git-credential.sh"
	agentGitHubHooksDirName    = "git-hooks"
	agentGitHubRefreshLead     = 10 * time.Minute
	agentGitHubMinRefreshDelay = time.Minute
	agentGitHubRefreshRetry    = 5 * time.Minute
	agentGitHubDefaultLogin    = "mmx-agent[bot]"
	agentGitHubDefaultEmail    = "mmx-agent[bot]@users.noreply.github.com"
	agentGitHubRunIDTrailerKey = "Run-Id"
)

// agentGitHubIdentity is the per-run GitHub identity state. Close stops the
// token refresher; the files live under the task temp dir and are removed with
// it when the task ends.
type agentGitHubIdentity struct {
	ghConfigDir   string
	gitConfigPath string
	cancel        context.CancelFunc
	done          chan struct{}
}

// Close stops the background token refresher. Safe on a nil receiver.
func (id *agentGitHubIdentity) Close() {
	if id == nil {
		return
	}
	if id.cancel != nil {
		id.cancel()
	}
	if id.done != nil {
		select {
		case <-id.done:
		case <-time.After(2 * time.Second):
		}
	}
}

// prepareAgentGitHubIdentity builds the per-run GitHub environment. It always
// isolates GH_CONFIG_DIR and GIT_CONFIG_GLOBAL (fail closed: with no broker
// token the run simply has no GitHub credentials — never the Owner's). The
// returned env map is layered into the agent environment by the caller.
func (d *Daemon) prepareAgentGitHubIdentity(ctx context.Context, task Task, agentToken, agentName, taskTempDir string) (*agentGitHubIdentity, map[string]string, error) {
	dir := filepath.Join(taskTempDir, agentGitHubDirName)
	ghConfigDir := filepath.Join(dir, agentGitHubConfigDirName)
	gitConfigPath := filepath.Join(dir, agentGitHubGitConfigName)
	helperPath := filepath.Join(dir, agentGitHubHelperName)
	hooksDir := filepath.Join(dir, agentGitHubHooksDirName)
	if err := os.MkdirAll(ghConfigDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create agent gh config dir: %w", err)
	}
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create agent git hooks dir: %w", err)
	}

	binaryPath := "multica"
	if resolved, err := selfexec.Resolve(); err == nil && strings.TrimSpace(resolved) != "" {
		binaryPath = resolved
	}
	if err := writeAgentGitCredentialHelper(helperPath, binaryPath); err != nil {
		return nil, nil, err
	}
	if err := writeAgentGitRunIDHook(hooksDir, task.ID); err != nil {
		return nil, nil, err
	}

	login, email := agentGitHubDefaultLogin, agentGitHubDefaultEmail
	identity := &agentGitHubIdentity{ghConfigDir: ghConfigDir, gitConfigPath: gitConfigPath}

	if d.client != nil && strings.TrimSpace(agentToken) != "" {
		mintCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		resp, err := d.client.IssueAgentGitHubToken(mintCtx, agentToken, nil)
		cancel()
		if err != nil {
			// Fail closed: no token, no hosts.yml. The run keeps an empty
			// GH_CONFIG_DIR and a credential helper that will ask the broker
			// again on the next git operation.
			d.logger.Warn("agent github identity: broker unavailable; run has no GitHub credentials",
				"task_id", task.ID, "error", err)
		} else if resp != nil && len(resp.Tokens) > 0 {
			if strings.TrimSpace(resp.Login) != "" {
				login = resp.Login
			}
			if strings.TrimSpace(resp.Email) != "" {
				email = resp.Email
			}
			first := resp.Tokens[0]
			if err := writeAgentGitHubHostsYAML(ghConfigDir, login, first.Token); err != nil {
				return nil, nil, fmt.Errorf("write agent gh hosts.yml: %w", err)
			}
			if expiresAt, ok := parseAgentGitHubExpiry(first.ExpiresAt); ok {
				refreshCtx, refreshCancel := context.WithCancel(context.Background())
				identity.cancel = refreshCancel
				identity.done = make(chan struct{})
				go d.runAgentGitHubRefreshLoop(refreshCtx, identity, task.ID, agentToken, login, expiresAt)
			}
		}
	}

	commitAuthor := agentGitHubAuthorName(agentName)
	gitConfig := renderAgentGitConfig(commitAuthor, email, hooksDir, helperPath, hostGitCAInfo())
	if err := writeFileAtomic(gitConfigPath, []byte(gitConfig), 0o600); err != nil {
		identity.Close()
		return nil, nil, fmt.Errorf("write agent git config: %w", err)
	}

	env := map[string]string{
		"GH_CONFIG_DIR":        ghConfigDir,
		"GIT_CONFIG_GLOBAL":    gitConfigPath,
		"GIT_TERMINAL_PROMPT":  "0",
		// Env vars outrank every git config scope (including the worktree config
		// that `multica repo checkout` seeds from the daemon host's identity),
		// so commits in managed checkouts are authored/committed as the agent.
		"GIT_AUTHOR_NAME":      commitAuthor,
		"GIT_AUTHOR_EMAIL":     email,
		"GIT_COMMITTER_NAME":   commitAuthor,
		"GIT_COMMITTER_EMAIL":  email,
	}
	return identity, env, nil
}

// runAgentGitHubRefreshLoop re-mints the installation token before it expires
// and rewrites gh's hosts.yml, so `gh` keeps working in runs longer than the
// token's 1-hour life. Git does not depend on this loop: its credential helper
// asks the broker on every operation.
func (d *Daemon) runAgentGitHubRefreshLoop(ctx context.Context, identity *agentGitHubIdentity, taskID, agentToken, login string, expiresAt time.Time) {
	defer close(identity.done)
	for {
		delay := agentGitHubRefreshDelay(expiresAt, time.Now())
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		mintCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		resp, err := d.client.IssueAgentGitHubToken(mintCtx, agentToken, nil)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			d.logger.Warn("agent github identity: token refresh failed", "task_id", taskID, "error", err)
			expiresAt = time.Now().Add(agentGitHubRefreshLead + agentGitHubRefreshRetry)
			continue
		}
		if resp == nil || len(resp.Tokens) == 0 {
			expiresAt = time.Now().Add(agentGitHubRefreshLead + agentGitHubRefreshRetry)
			continue
		}
		if strings.TrimSpace(resp.Login) != "" {
			login = resp.Login
		}
		first := resp.Tokens[0]
		if err := writeAgentGitHubHostsYAML(identity.ghConfigDir, login, first.Token); err != nil {
			d.logger.Warn("agent github identity: rewrite hosts.yml failed", "task_id", taskID, "error", err)
		}
		if next, ok := parseAgentGitHubExpiry(first.ExpiresAt); ok {
			expiresAt = next
		} else {
			expiresAt = time.Now().Add(time.Hour)
		}
	}
}

func agentGitHubRefreshDelay(expiresAt, now time.Time) time.Duration {
	delay := expiresAt.Sub(now) - agentGitHubRefreshLead
	if delay < agentGitHubMinRefreshDelay {
		delay = agentGitHubMinRefreshDelay
	}
	return delay
}

func parseAgentGitHubExpiry(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// isGitHubTokenEnvKey reports whether key is one of the GitHub credential env
// vars that must never be inherited from the daemon user's environment.
func isGitHubTokenEnvKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	return up == "GH_TOKEN" || up == "GITHUB_TOKEN" || strings.HasSuffix(up, "_ENTERPRISE_TOKEN")
}

// scrubAgentGitHubTokenEnv blanks every GitHub credential env var in env, both
// those already present in the assembled run env and those inherited from
// os.Environ() (which other providers forward via append(os.Environ(), ...)).
// Empty values win over inherited ones in exec's environment handling.
func scrubAgentGitHubTokenEnv(env map[string]string) {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if isGitHubTokenEnvKey(key) {
			env[key] = ""
		}
	}
	for k := range env {
		if isGitHubTokenEnvKey(k) {
			env[k] = ""
		}
	}
}

func agentGitHubAuthorName(agentName string) string {
	name := strings.TrimSpace(agentName)
	if name == "" {
		name = "Multica Agent"
	}
	return name + " (mmx)"
}

// writeAgentGitCredentialHelper writes the git credential helper script. It
// delegates to the multica CLI, which reads the git-credential request on
// stdin, asks the broker with MULTICA_TOKEN, and prints username/password.
func writeAgentGitCredentialHelper(path, binaryPath string) error {
	script := "#!/bin/sh\n" +
		"# MMX agent git credential helper (M-940 S1). Installed by the Multica daemon.\n" +
		"# Fetches a short-lived mmx-agent installation token from the Multica broker\n" +
		"# using MULTICA_TOKEN; no token is stored on disk.\n" +
		"[ \"$1\" = \"get\" ] || exit 0\n" +
		"exec " + shellSingleQuoted(binaryPath) + " agent github-credential\n"
	return writeFileAtomic(path, []byte(script), 0o700)
}

// writeAgentGitRunIDHook writes the prepare-commit-msg hook that appends the
// Run-Id trailer. It chains to the repository's own prepare-commit-msg hook
// (for example the daemon-installed Co-authored-by hook) when one exists.
func writeAgentGitRunIDHook(hooksDir, taskID string) error {
	trailer := agentGitHubRunIDTrailerKey + ": " + strings.TrimSpace(taskID)
	script := `#!/bin/sh
# MMX agent run-id trailer (M-940 S1). Installed by the Multica daemon.
COMMIT_MSG_FILE="$1"
COMMIT_SOURCE="$2"

# Skip merge and squash commits.
case "$COMMIT_SOURCE" in
  merge|squash) exit 0 ;;
esac

# Chain to the repository's own prepare-commit-msg hook when present.
COMMON_DIR="$(git rev-parse --git-common-dir 2>/dev/null)"
if [ -n "$COMMON_DIR" ]; then
  case "$COMMON_DIR" in
    /*) ;;
    *) COMMON_DIR="$(pwd)/$COMMON_DIR" ;;
  esac
  if [ -x "$COMMON_DIR/hooks/prepare-commit-msg" ]; then
    "$COMMON_DIR/hooks/prepare-commit-msg" "$@" || exit $?
  fi
fi

TRAILER=` + shellSingleQuoted(trailer) + `
if grep -qF "$TRAILER" "$COMMIT_MSG_FILE"; then
  exit 0
fi
git interpret-trailers --in-place --trailer "$TRAILER" "$COMMIT_MSG_FILE"
`
	return writeFileAtomic(filepath.Join(hooksDir, "prepare-commit-msg"), []byte(script), 0o755)
}

// renderAgentGitConfig renders the per-run global git config: the mmx commit
// identity, signing off, the run-id hook path, GitHub HTTPS credential helper,
// and SSH→HTTPS rewrites so GitHub remotes never fall back to the host's SSH
// keys. The host's CA bundle setting is preserved when one is configured.
func renderAgentGitConfig(authorName, authorEmail, hooksDir, helperPath, caInfo string) string {
	var b strings.Builder
	quote := func(v string) string {
		replacer := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\t", "\\t")
		return "\"" + replacer.Replace(v) + "\""
	}
	fmt.Fprintf(&b, "[user]\n\tname = %s\n\temail = %s\n", quote(authorName), quote(authorEmail))
	fmt.Fprintf(&b, "[author]\n\tname = %s\n\temail = %s\n", quote(authorName), quote(authorEmail))
	fmt.Fprintf(&b, "[committer]\n\tname = %s\n\temail = %s\n", quote(authorName), quote(authorEmail))
	b.WriteString("[commit]\n\tgpgsign = false\n[tag]\n\tgpgsign = false\n")
	fmt.Fprintf(&b, "[core]\n\thooksPath = %s\n", quote(hooksDir))
	fmt.Fprintf(&b, "[credential \"https://github.com\"]\n\tuseHttpPath = true\n\thelper = \n\thelper = %s\n", quote("!"+shellSingleQuoted(helperPath)))
	b.WriteString("[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n\tinsteadOf = ssh://git@github.com/\n")
	if strings.TrimSpace(caInfo) != "" {
		fmt.Fprintf(&b, "[http]\n\tsslCAInfo = %s\n", quote(caInfo))
	}
	return b.String()
}

// hostGitCAInfo returns the host's configured http.sslCAInfo, if any, so the
// per-run git config keeps trusting the same CA bundle the daemon does.
func hostGitCAInfo() string {
	out, err := exec.Command("git", "config", "--type=path", "--get", "http.sslCAInfo").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// writeAgentGitHubHostsYAML writes gh's hosts.yml for github.com with the
// minted token. The file is replaced atomically so a concurrent gh invocation
// never reads a half-written config.
func writeAgentGitHubHostsYAML(ghConfigDir, login, token string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("empty GitHub token")
	}
	if strings.TrimSpace(login) == "" {
		login = agentGitHubDefaultLogin
	}
	content := fmt.Sprintf("github.com:\n    oauth_token: %s\n    user: %s\n    git_protocol: https\n", token, login)
	return writeFileAtomic(filepath.Join(ghConfigDir, "hosts.yml"), []byte(content), 0o600)
}

// shellSingleQuoted renders s as a POSIX shell single-quoted literal.
func shellSingleQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
