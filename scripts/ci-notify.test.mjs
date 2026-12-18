import { test } from "node:test";
import assert from "node:assert/strict";
import {
  firstIdentifier,
  prClaimedIdentifiers,
  selectFailedJobs,
  findIssueByIdentifier,
  formatNotifyComment,
} from "./ci-notify.mjs";

test("identifier in title links", () => {
  assert.equal(firstIdentifier("M-892: bind the app", "", "agent/lead/abc"), "M-892");
});

test("identifier in branch links when title has none", () => {
  assert.equal(firstIdentifier("bind the app", "", "m-892-ci-notify"), "M-892");
});

test("bare body mention does not link", () => {
  assert.equal(firstIdentifier("bind the app", "see M-892 for context", "agent/x"), null);
});

test("closing keyword in body links", () => {
  assert.equal(firstIdentifier("bind the app", "Closes M-892", "agent/x"), "M-892");
  assert.equal(firstIdentifier("bind the app", "fixes m-123", "agent/x"), "M-123");
});

test("title wins order, duplicates collapse", () => {
  assert.deepEqual(
    prClaimedIdentifiers("M-892 and M-892", "Closes M-892", "m-892-x"),
    ["M-892"],
  );
});

test("only failure and timed_out jobs notify", () => {
  assert.deepEqual(
    selectFailedJobs([
      { name: "backend-test-db", conclusion: "failure" },
      { name: "frontend", conclusion: "success" },
      { name: "e2e", conclusion: "timed_out" },
      { name: "cancelled-job", conclusion: "cancelled" },
      { name: "skipped-job", conclusion: "skipped" },
    ]),
    ["backend-test-db", "e2e"],
  );
});

test("issue lookup matches identifier case-insensitively", () => {
  const out = { issues: [{ identifier: "M-892", id: "uuid-1" }, { identifier: "M-90", id: "uuid-2" }] };
  assert.equal(findIssueByIdentifier(out, "m-892")?.id, "uuid-1");
  assert.equal(findIssueByIdentifier(out, "M-1"), null);
});

test("comment names failing jobs and the run", () => {
  const body = formatNotifyComment({
    identifier: "M-892",
    prNumber: 521,
    prTitle: "M-892: notify",
    runUrl: "https://github.com/o/r/actions/runs/1",
    headSha: "abc123",
    failedJobs: ["backend-test-db"],
  });
  assert.match(body, /PR #521/);
  assert.match(body, /- backend-test-db/);
  assert.match(body, /actions\/runs\/1/);
});
