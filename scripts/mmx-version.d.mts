/** Type surface for mmx-version.mjs — the same pattern as island-property-rules.d.mts. */

/** What one build knows about itself: the stamp plus tooltip material. */
export interface MmxBuild {
  /** The multica version of the fork, from apps/web/package.json. */
  version: string;
  /** Full string: `<x.x.x>-<sha9>-<yyMMMDD>-<HHMM>` on the UTC+7 clock. */
  stamp: string;
  /** The stamp's instant in UTC, minute precision: `2026-11-29T07:59Z`. */
  utc: string;
  /** Nine hex chars of the stamped commit, `unknown` outside a git checkout. */
  sha: string;
}

/** The fork's multica version — single source, apps/web/package.json. */
export function readVersion(root?: string): string;

/** The date part for an instant, read on the UTC+7 clock: `26NOV29`. */
export function datePart(date: Date): string;

/** The time part for an instant, read on the UTC+7 clock: `1459`. */
export function timePart(date: Date): string;

/** One build's suffix without the upstream version: `<sha9>-26NOV29-1459`. */
export const STAMP_PATTERN: RegExp;

/** The suffix for an instant: `<sha9>-26NOV29-1459` on the UTC+7 clock. */
export function stampFor(date: Date, sha9?: string): string;

/** Tooltip line for the same instant, in UTC: `2026-11-29T07:59Z`. */
export function utcLabel(date: Date): string;

/** A revision's committer instant — what makes one SHA produce one string. */
export function committerTime(rev?: string): Date;

/** A revision's full commit SHA. */
export function fullSha(rev?: string): string;

/** Nine hex chars of a full SHA — fixed length, unlike --short which can grow. */
export function shortSha9(sha: string): string;

/**
 * A --sha override to its 9-char slot value: a full SHA shortens, a 9-char
 * sha passes through lowercased. Anything else fails.
 */
export function sha9Of(override: string): string;

/**
 * The full payload. `commit` pins version, stamp and sha to that revision and
 * refuses to continue without git; the wall-clock path degrades to an
 * "unknown" sha so a plain local `vite build` still works outside a repo.
 */
export function collect(options?: {
  fromGit?: boolean;
  commit?: string | null;
  now?: Date;
  sha?: string | null;
}): MmxBuild;

/**
 * The dsh-z multica-be release.json line, carrying "version" beside
 * sha/ref/builtAt. A 40-char sha that is not the stamped commit fails.
 */
export function releaseJson(options: {
  ref: string;
  sha: string;
  commit?: string | null;
  builtAt?: Date;
}): string;
