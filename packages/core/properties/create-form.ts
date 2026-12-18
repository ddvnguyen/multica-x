import type { IssueProperty } from "@multica/core/types";

/** Workspace.settings key holding the configured new-issue form properties. */
export const ISSUE_CREATE_FORM_KEY = "issue_create_form";

export interface IssueCreateFormEntry {
  property_id: string;
  required: boolean;
}

export interface ResolvedIssueCreateFormField {
  property: IssueProperty;
  required: boolean;
}

/**
 * Parse workspace.settings.issue_create_form (M-1007). Returns null when the
 * setting is absent, malformed or empty — that is the default form: every
 * active property lives in the ⋯ "Custom properties" submenu and none are
 * required. Malformed entries are dropped defensively at read time so a
 * hand-edited settings row can never break the create dialog.
 */
export function parseIssueCreateForm(settings: unknown): IssueCreateFormEntry[] | null {
  if (!settings || typeof settings !== "object") return null;
  const raw = (settings as Record<string, unknown>)[ISSUE_CREATE_FORM_KEY];
  if (!Array.isArray(raw)) return null;
  const seen = new Set<string>();
  const entries: IssueCreateFormEntry[] = [];
  for (const item of raw) {
    if (!item || typeof item !== "object") continue;
    const record = item as Record<string, unknown>;
    const propertyId = record.property_id;
    if (typeof propertyId !== "string" || propertyId.length === 0) continue;
    if (seen.has(propertyId)) continue;
    seen.add(propertyId);
    entries.push({ property_id: propertyId, required: record.required === true });
  }
  return entries.length > 0 ? entries : null;
}

/**
 * Resolve configured entries against the active property catalog, preserving
 * config order and dropping ids that no longer name an active property. When
 * nothing resolves, returns null so the caller falls back to the default form.
 */
export function resolveIssueCreateForm(
  entries: IssueCreateFormEntry[] | null,
  properties: IssueProperty[],
): ResolvedIssueCreateFormField[] | null {
  if (!entries || entries.length === 0) return null;
  const byId = new Map(properties.map((property) => [property.id, property]));
  const fields: ResolvedIssueCreateFormField[] = [];
  for (const entry of entries) {
    const property = byId.get(entry.property_id);
    if (!property || property.archived) continue;
    fields.push({ property, required: entry.required });
  }
  return fields.length > 0 ? fields : null;
}

/** A configured property value counts as missing when unset or blank. */
export function isIssuePropertyValueEmpty(value: unknown): boolean {
  if (value === undefined || value === null) return true;
  if (typeof value === "string") return value.trim() === "";
  if (Array.isArray(value)) return value.length === 0;
  return false;
}
