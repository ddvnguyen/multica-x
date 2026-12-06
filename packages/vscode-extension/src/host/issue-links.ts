import * as vscode from "vscode";

/**
 * An `M-123` mention inside an editor document or a terminal line: the key
 * plus its offset on that line.
 */
export interface IssueMention {
  key: string;
  start: number;
  length: number;
}

const ISSUE_KEY_PATTERN = /\b([A-Z][A-Z0-9]*-\d+)\b/g;

/**
 * Every `M-123` mention on one line, in order. A fresh regex per call: a
 * shared global one keeps `lastIndex` across overlapping terminal callbacks.
 * Lowercase (`m-123`) is not an issue key, so it never links.
 */
export function findIssueMentions(line: string): IssueMention[] {
  const mentions: IssueMention[] = [];
  for (const match of line.matchAll(new RegExp(ISSUE_KEY_PATTERN.source, "g"))) {
    const key = match[0];
    mentions.push({ key, start: match.index ?? 0, length: key.length });
  }
  return mentions;
}

export type OpenIssueBeside = (
  route: { view: "issue"; issueId: string },
  options: { beside: boolean; activate: boolean },
) => Promise<unknown>;

/**
 * Open one issue key beside the code, preserving focus where the person was.
 * The manager keys one tab per issue, so an already-open issue focuses
 * instead of duplicating.
 */
export function openIssueBeside(open: OpenIssueBeside, key: string): Promise<unknown> {
  return open({ view: "issue", issueId: key }, { beside: true, activate: false });
}

/**
 * Clickable `M-123` keys in every editor. The link fires an internal
 * `multica.openIssueKey` command with the key, which the host handles by
 * opening the issue beside the code.
 */
export const OPEN_ISSUE_KEY_COMMAND = "multica.openIssueKey";

export function issueKeyDocumentLinkProvider(): vscode.DocumentLinkProvider {
  return {
    provideDocumentLinks(document: vscode.TextDocument): vscode.ProviderResult<vscode.DocumentLink[]> {
      const links: vscode.DocumentLink[] = [];
      for (let line = 0; line < document.lineCount; line += 1) {
        const text = document.lineAt(line).text;
        for (const mention of findIssueMentions(text)) {
          const range = new vscode.Range(line, mention.start, line, mention.start + mention.length);
          const args = encodeURIComponent(JSON.stringify([mention.key]));
          const target = vscode.Uri.parse(`command:${OPEN_ISSUE_KEY_COMMAND}?${args}`);
          const link = new vscode.DocumentLink(range, target);
          link.tooltip = `Open ${mention.key} beside code`;
          links.push(link);
        }
      }
      return links;
    },
  };
}

/**
 * A terminal link that remembers which issue key it was built from. The
 * base `TerminalLink` carries only an offset, so a subclass beats a lookup
 * table that overlapping callbacks could corrupt.
 */
class IssueTerminalLink extends vscode.TerminalLink {
  constructor(startIndex: number, length: number, readonly issueKey: string) {
    super(startIndex, length, `Open ${issueKey} beside code`);
  }
}

/**
 * Clickable `M-123` keys in the terminal. The provider only detects; the
 * handler opens the issue beside the code.
 */
export function issueKeyTerminalLinkProvider(open: OpenIssueBeside): vscode.TerminalLinkProvider {
  return {
    provideTerminalLinks(context: vscode.TerminalLinkContext): vscode.ProviderResult<vscode.TerminalLink[]> {
      return findIssueMentions(context.line).map(
        (mention) => new IssueTerminalLink(mention.start, mention.length, mention.key),
      );
    },
    handleTerminalLink(link: vscode.TerminalLink): vscode.ProviderResult<void> {
      if (!(link instanceof IssueTerminalLink)) return;
      void openIssueBeside(open, link.issueKey);
    },
  };
}

/** Both providers in one registration, so `activate` disposes them together. */
export function registerIssueKeyLinks(open: OpenIssueBeside): vscode.Disposable {
  const document = vscode.languages.registerDocumentLinkProvider({ scheme: "file" }, issueKeyDocumentLinkProvider());
  const terminal = vscode.window.registerTerminalLinkProvider(issueKeyTerminalLinkProvider(open));
  return vscode.Disposable.from(document, terminal);
}
