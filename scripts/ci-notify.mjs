// Helpers for the CI-notify workflow (.github/workflows/ci-notify.yml).
//
// The GitHub App webhook (server/internal/handler/github.go) links a PR to an
// issue when the PR title or branch name contains a PREFIX-NUMBER identifier,
// or the title/body contains one after a closing keyword. When the App is not
// bound, those links never form and `--until-pr` wakeups sit idle (M-892), so
// this fallback reads the same shapes off the completed CI run and posts the
// red-CI summary to the issue directly. The regexes below mirror
// identifierRe / closingIdentifierRe in github.go; keep them in sync.

export const IDENTIFIER_RE = /\b([a-z][a-z0-9]{0,9})-(\d+)\b/i;
export const IDENTIFIER_GLOBAL_RE = /\b([a-z][a-z0-9]{0,9})-(\d+)\b/gi;
export const CLOSING_GLOBAL_RE =
  /\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)[:\s]+([a-z][a-z0-9]{0,9})-(\d+)\b/gi;

function collect(re, ...parts) {
  re.lastIndex = 0;
  const seen = new Set();
  const out = [];
  for (const src of parts) {
    if (!src) continue;
    re.lastIndex = 0;
    for (const m of String(src).matchAll(re)) {
      const ident = `${m[1].toUpperCase()}-${m[2]}`;
      if (!seen.has(ident)) {
        seen.add(ident);
        out.push(ident);
      }
    }
  }
  return out;
}

// Identifiers a PR claims, in server priority order: title and branch link on
// a bare mention, the body only after a closing keyword.
export function prClaimedIdentifiers(title, body, branch) {
  const idents = collect(new RegExp(IDENTIFIER_GLOBAL_RE.source, "gi"), title, branch);
  for (const id of collect(new RegExp(CLOSING_GLOBAL_RE.source, "gi"), title, body)) {
    if (!idents.includes(id)) idents.push(id);
  }
  return idents;
}

// First claimed identifier, or null when the PR names no issue.
export function firstIdentifier(title, body, branch) {
  return prClaimedIdentifiers(title, body, branch)[0] ?? null;
}

// Jobs worth waking the author for: real failures, not skipped/cancelled.
export function selectFailedJobs(jobs) {
  return (jobs ?? [])
    .filter((j) => j.conclusion === "failure" || j.conclusion === "timed_out")
    .map((j) => j.name);
}

// Pick the issue row matching an identifier from `multica issue search --output json`.
export function findIssueByIdentifier(searchOutput, identifier) {
  const want = String(identifier).toUpperCase();
  const issues = searchOutput?.issues ?? [];
  return issues.find((i) => String(i.identifier ?? "").toUpperCase() === want) ?? null;
}

export function formatNotifyComment({ identifier, prNumber, prTitle, runUrl, headSha, failedJobs }) {
  const lines = [
    `CI is red for PR #${prNumber} (${prTitle || "untitled"}) on ${identifier}.`,
    ``,
    `Failing jobs:`,
    ...failedJobs.map((n) => `- ${n}`),
    ``,
    `Run: ${runUrl}`,
    `Head SHA: ${headSha}`,
  ];
  return lines.join("\n");
}
