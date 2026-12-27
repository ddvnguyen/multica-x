package handler

import (
	"encoding/json"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
)

// M-1167: human credentials for the MOCT proxy.
//
// MOCT_HUMAN_TOKENS is a JSON object mapping a member ref
// ("multica:user:<uuid>") to the raw bearer token moct-be binds to that human
// in its own MOCT_TEAM_TOKENS registry:
//
//	{"multica:user:<uuid>": "<32+-char token>"}
//
// MOCT_HUMAN_TOKENS_FILE names a 0600 file holding that JSON; when set it is
// the only source, so raw JSON never has to survive a systemd EnvironmentFile
// line. The registry is parsed once per process and fails closed: unset,
// unreadable or malformed yields an empty map, so human write routes answer
// 403 until provisioned while reads keep working. No token or member id is
// ever logged.
const (
	moctHumanTokensEnv     = "MOCT_HUMAN_TOKENS"
	moctHumanTokensFileEnv = "MOCT_HUMAN_TOKENS_FILE"
	moctMinTokenLength     = 32
)

var moctHumanRefPattern = regexp.MustCompile(`^multica:user:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var (
	moctHumanTokensOnce  sync.Once
	moctHumanTokensCache map[string]string
)

// moctHumanTokens returns the process-wide registry the MOCT proxy attaches
// to human write routes.
func moctHumanTokens() map[string]string {
	moctHumanTokensOnce.Do(func() {
		moctHumanTokensCache = loadMoctHumanTokens(os.Getenv(moctHumanTokensFileEnv), os.Getenv(moctHumanTokensEnv))
	})
	return moctHumanTokensCache
}

// loadMoctHumanTokens prefers the 0600 file when its path is set; a set but
// unreadable file fails closed instead of silently falling back to inline env.
func loadMoctHumanTokens(file, inline string) map[string]string {
	if path := strings.TrimSpace(file); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("moct: MOCT_HUMAN_TOKENS_FILE is not readable; human memory writes will answer 403 until provisioned")
			return map[string]string{}
		}
		return parseMoctHumanTokens(string(data))
	}
	return parseMoctHumanTokens(inline)
}

// parseMoctHumanTokens decodes the registry. Malformed entries are ignored
// with one warning that names no token and no member id.
func parseMoctHumanTokens(raw string) map[string]string {
	out := map[string]string{}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		slog.Warn("moct: ignoring MOCT_HUMAN_TOKENS: not a valid JSON object")
		return out
	}
	rejected := 0
	for ref, value := range parsed {
		token, ok := value.(string)
		if !ok || !moctHumanRefPattern.MatchString(ref) || len(token) < moctMinTokenLength || strings.ContainsAny(token, " \t\r\n") {
			rejected++
			continue
		}
		out[ref] = token
	}
	if rejected > 0 {
		slog.Warn("moct: ignoring malformed MOCT_HUMAN_TOKENS entries", "count", rejected)
	}
	return out
}
