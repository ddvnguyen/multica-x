"use client";

import { useEffect, useState } from "react";
import type { SessionPolicy } from "@multica/core/types";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { Input } from "@multica/ui/components/ui/input";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../i18n";
import {
  CACHE_WRITE_POLICIES,
  SESSION_BINDINGS,
  SESSION_POLICY_IDLE_MAX,
  SESSION_POLICY_MODES,
  SESSION_POLICY_TOKENS_MAX,
  resolveSessionPolicy,
  sessionCapabilities,
  sessionPolicyForWrite,
  setPolicyField,
} from "./model";

const selectClass =
  "h-8 w-full rounded-md border border-input bg-transparent px-2 text-caption focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";

type Save = (next: SessionPolicy | null) => Promise<void> | void;

/**
 * Editor for one session-policy level. The level is the runtime's defaults or
 * an agent's override; `inherited` is the value the level falls back to, shown
 * in every empty field so an override is visibly different from an
 * inheritance. Clearing a field (or the whole level) is how a value goes back
 * to the next level down.
 */
export function SessionPolicyEditor({
  level,
  inherited,
  provider,
  canEdit,
  isAgentLevel = false,
  onSave,
}: {
  level: SessionPolicy | null | undefined;
  inherited: SessionPolicy | null | undefined;
  provider: string | null | undefined;
  canEdit: boolean;
  isAgentLevel?: boolean;
  onSave: Save;
}) {
  const { t } = useT("moct");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const capabilities = sessionCapabilities(provider);
  const overrideCount = Object.keys(level ?? {}).length;

  const commit = async (next: SessionPolicy | null) => {
    setError(null);
    setSaving(true);
    try {
      const payload =
        next === null || Object.keys(next).length === 0
          ? null
          : sessionPolicyForWrite(next);
      await onSave(payload);
    } catch (err) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : t(($) => $.runtimes.session_policy.save_failed),
      );
    } finally {
      setSaving(false);
    }
  };

  const set = <K extends keyof SessionPolicy>(field: K, value: SessionPolicy[K] | null) =>
    commit(setPolicyField(level, field, value));

  return (
    <div className="space-y-4">
      <p className="text-caption text-muted-foreground">
        {isAgentLevel
          ? t(($) => $.runtimes.session_policy.agent_hint)
          : t(($) => $.runtimes.session_policy.runtime_hint)}
      </p>

      <div className="flex flex-wrap gap-1.5">
        {(["resume", "cache_write", "auto_compact", "fork"] as const).map((capability) => (
          <span
            key={capability}
            title={
              capabilities[capability]
                ? t(($) => $.runtimes.session_policy.capability_wired)
                : t(($) => $.runtimes.session_policy.capability_not_wired)
            }
            className={cn(
              "inline-flex items-center rounded-full border px-2 py-0.5 text-micro",
              capabilities[capability]
                ? "border-border text-foreground"
                : "border-dashed border-border text-muted-foreground",
            )}
          >
            {t(($) => $.runtimes.session_policy.capability[capability])}
          </span>
        ))}
      </div>

      <div className="divide-y divide-border rounded-lg border">
        <SelectRow
          label={t(($) => $.runtimes.session_policy.field.policy)}
          hint={t(($) => $.runtimes.session_policy.field.policy_hint)}
          value={level?.policy ?? ""}
          inherited={resolveSessionPolicy(setPolicyField(level, "policy", null), inherited).policy}
          inheritedLabel={t(($) => $.runtimes.session_policy.modes[resolveSessionPolicy(setPolicyField(level, "policy", null), inherited).policy])}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("policy", null)}
          onChange={(value) => set("policy", value as SessionPolicy["policy"])}
          options={SESSION_POLICY_MODES.map((mode) => ({
            value: mode,
            label: t(($) => $.runtimes.session_policy.modes[mode]),
          }))}
        />
        <SelectRow
          label={t(($) => $.runtimes.session_policy.field.scope)}
          hint={t(($) => $.runtimes.session_policy.field.scope_hint)}
          value={level?.scope ?? ""}
          inherited={resolveSessionPolicy(setPolicyField(level, "scope", null), inherited).scope}
          inheritedLabel={t(($) => $.runtimes.session_policy.binding[resolveSessionPolicy(setPolicyField(level, "scope", null), inherited).scope])}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("scope", null)}
          onChange={(value) => set("scope", value as SessionPolicy["scope"])}
          options={SESSION_BINDINGS.map((binding) => ({
            value: binding,
            label: t(($) => $.runtimes.session_policy.binding[binding]),
          }))}
        />
        <NumberRow
          label={t(($) => $.runtimes.session_policy.field.resume_max_idle_minutes)}
          hint={t(($) => $.runtimes.session_policy.field.resume_hint)}
          value={level?.resume_max_idle_minutes ?? null}
          inherited={resolveSessionPolicy(setPolicyField(level, "resume_max_idle_minutes", null), inherited).resume_max_idle_minutes}
          unit={t(($) => $.runtimes.session_policy.unit.minutes)}
          max={SESSION_POLICY_IDLE_MAX}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("resume_max_idle_minutes", null)}
          onCommit={(value) => set("resume_max_idle_minutes", value)}
        />
        <SelectRow
          label={t(($) => $.runtimes.session_policy.field.cache_write_policy)}
          hint={t(($) => $.runtimes.session_policy.field.cache_write_hint)}
          value={level?.cache_write_policy ?? ""}
          inherited={resolveSessionPolicy(setPolicyField(level, "cache_write_policy", null), inherited).cache_write_policy}
          inheritedLabel={t(($) => $.runtimes.session_policy.cache[resolveSessionPolicy(setPolicyField(level, "cache_write_policy", null), inherited).cache_write_policy])}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("cache_write_policy", null)}
          onChange={(value) => set("cache_write_policy", value as SessionPolicy["cache_write_policy"])}
          options={CACHE_WRITE_POLICIES.map((mode) => ({
            value: mode,
            label: t(($) => $.runtimes.session_policy.cache[mode]),
          }))}
        />
        <ToggleRow
          label={t(($) => $.runtimes.session_policy.field.fork_when_warm)}
          hint={t(($) => $.runtimes.session_policy.field.fork_hint)}
          value={level?.fork_when_warm ?? null}
          inherited={resolveSessionPolicy(setPolicyField(level, "fork_when_warm", null), inherited).fork_when_warm}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("fork_when_warm", null)}
          onCommit={(value) => set("fork_when_warm", value)}
        />
        <NumberRow
          label={t(($) => $.runtimes.session_policy.field.fork_max_idle_minutes)}
          hint={t(($) => $.runtimes.session_policy.field.fork_max_idle_hint)}
          value={level?.fork_max_idle_minutes ?? null}
          inherited={
            resolveSessionPolicy(setPolicyField(level, "fork_max_idle_minutes", null), inherited).fork_max_idle_minutes
          }
          unit={t(($) => $.runtimes.session_policy.unit.minutes)}
          max={SESSION_POLICY_IDLE_MAX}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("fork_max_idle_minutes", null)}
          onCommit={(value) => set("fork_max_idle_minutes", value)}
        />
        <NumberRow
          label={t(($) => $.runtimes.session_policy.field.context_ceiling_tokens)}
          hint={t(($) => $.runtimes.session_policy.field.ceiling_hint)}
          value={level?.context_ceiling_tokens ?? null}
          inherited={resolveSessionPolicy(setPolicyField(level, "context_ceiling_tokens", null), inherited).context_ceiling_tokens}
          unit={t(($) => $.runtimes.session_policy.unit.tokens)}
          max={SESSION_POLICY_TOKENS_MAX}
          min={1}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("context_ceiling_tokens", null)}
          onCommit={(value) => set("context_ceiling_tokens", value)}
        />
        <NumberRow
          label={t(($) => $.runtimes.session_policy.field.auto_compact_tokens)}
          hint={t(($) => $.runtimes.session_policy.field.auto_compact_hint)}
          value={level?.auto_compact_tokens ?? null}
          inherited={resolveSessionPolicy(setPolicyField(level, "auto_compact_tokens", null), inherited).auto_compact_tokens}
          unit={t(($) => $.runtimes.session_policy.unit.tokens)}
          max={SESSION_POLICY_TOKENS_MAX}
          min={1}
          canEdit={canEdit}
          disabled={saving}
          onClear={() => set("auto_compact_tokens", null)}
          onCommit={(value) => set("auto_compact_tokens", value)}
        />
      </div>

      {error && <p className="text-caption text-destructive">{error}</p>}

      {canEdit && (
        <div className="flex items-center justify-between gap-3">
          <p className="text-caption text-muted-foreground">
            {overrideCount > 0
              ? t(($) => $.runtimes.session_policy.overrides_set, { count: overrideCount })
              : t(($) => $.runtimes.session_policy.inheriting_all)}
          </p>
          {(isAgentLevel ? overrideCount > 0 : true) && (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={saving}
              onClick={() => commit(null)}
            >
              {isAgentLevel
                ? t(($) => $.runtimes.session_policy.reset_agent)
                : t(($) => $.runtimes.session_policy.reset_runtime)}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

function FieldShell({
  label,
  hint,
  overridden,
  canEdit,
  disabled,
  onClear,
  children,
}: {
  label: string;
  hint: string;
  overridden: boolean;
  canEdit: boolean;
  disabled: boolean;
  onClear: () => void;
  children: React.ReactNode;
}) {
  const { t } = useT("moct");
  return (
    <div className="flex flex-col gap-1.5 px-3 py-2 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
      <div className="min-w-0 sm:w-1/2">
        <div className="text-caption font-medium">{label}</div>
        <p className="text-micro text-muted-foreground">{hint}</p>
      </div>
      <div className="flex items-center gap-2 sm:w-1/2 sm:justify-end">
        {children}
        {canEdit && overridden && (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-micro"
            disabled={disabled}
            onClick={onClear}
          >
            {t(($) => $.runtimes.session_policy.use_inherited)}
          </Button>
        )}
      </div>
    </div>
  );
}

function SelectRow({
  label,
  hint,
  value,
  inherited,
  inheritedLabel,
  options,
  canEdit,
  disabled,
  onChange,
  onClear,
}: {
  label: string;
  hint: string;
  value: string;
  inherited: string;
  inheritedLabel: string;
  options: { value: string; label: string }[];
  canEdit: boolean;
  disabled: boolean;
  onChange: (value: string) => void;
  onClear: () => void;
}) {
  const { t } = useT("moct");
  return (
    <FieldShell
      label={label}
      hint={hint}
      overridden={value !== ""}
      canEdit={canEdit}
      disabled={disabled}
      onClear={onClear}
    >
      {canEdit ? (
        <select
          aria-label={label}
          className={selectClass}
          value={value}
          disabled={disabled}
          onChange={(event) => {
            const value = event.target.value;
            if (value === "") onClear();
            else onChange(value);
          }}
        >
          <option value="">
            {t(($) => $.runtimes.session_policy.inherit_option, { value: inheritedLabel || inherited })}
          </option>
          {options.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
      ) : (
        <span className="text-caption">{value || inheritedLabel || inherited}</span>
      )}
    </FieldShell>
  );
}

function NumberRow({
  label,
  hint,
  value,
  inherited,
  unit,
  max,
  min = 0,
  canEdit,
  disabled,
  onCommit,
  onClear,
}: {
  label: string;
  hint: string;
  value: number | null;
  inherited: number;
  unit: string;
  max: number;
  min?: number;
  canEdit: boolean;
  disabled: boolean;
  onCommit: (value: number) => void;
  onClear: () => void;
}) {
  const [draft, setDraft] = useState(value === null ? "" : String(value));
  useEffect(() => {
    setDraft(value === null ? "" : String(value));
  }, [value]);

  const commitDraft = () => {
    const trimmed = draft.trim();
    if (trimmed === "") {
      if (value !== null) onClear();
      return;
    }
    const next = Number(trimmed);
    if (!Number.isInteger(next) || next < min || next > max) {
      setDraft(value === null ? "" : String(value));
      return;
    }
    if (next !== value) onCommit(next);
  };

  return (
    <FieldShell
      label={label}
      hint={hint}
      overridden={value !== null}
      canEdit={canEdit}
      disabled={disabled}
      onClear={onClear}
    >
      {canEdit ? (
        <div className="flex items-center gap-1.5">
          <Input
            aria-label={label}
            type="number"
            inputMode="numeric"
            min={min}
            max={max}
            className="h-8 w-32 font-mono tabular-nums"
            placeholder={String(inherited)}
            value={draft}
            disabled={disabled}
            onChange={(event) => setDraft(event.target.value)}
            onBlur={commitDraft}
            onKeyDown={(event) => {
              if (event.key === "Enter") {
                event.preventDefault();
                commitDraft();
              }
            }}
          />
          <span className="text-micro text-muted-foreground">{unit}</span>
        </div>
      ) : (
        <span className="font-mono text-caption tabular-nums">
          {value ?? inherited} {unit}
        </span>
      )}
    </FieldShell>
  );
}

function ToggleRow({
  label,
  hint,
  value,
  inherited,
  canEdit,
  disabled,
  onCommit,
  onClear,
}: {
  label: string;
  hint: string;
  value: boolean | null;
  inherited: boolean;
  canEdit: boolean;
  disabled: boolean;
  onCommit: (value: boolean) => void;
  onClear: () => void;
}) {
  const { t } = useT("moct");
  return (
    <FieldShell
      label={label}
      hint={hint}
      overridden={value !== null}
      canEdit={canEdit}
      disabled={disabled}
      onClear={onClear}
    >
      {canEdit ? (
        <label className="inline-flex items-center gap-2 text-caption">
          <Checkbox
            aria-label={label}
            checked={value ?? inherited}
            disabled={disabled}
            onCheckedChange={(v) => onCommit(v === true)}
          />
          <span>
            {value === null ? t(($) => $.runtimes.session_policy.inherit_short) : null}
            {value === null ? " · " : null}
            {value ?? inherited
              ? t(($) => $.runtimes.session_policy.on)
              : t(($) => $.runtimes.session_policy.off)}
          </span>
        </label>
      ) : (
        <span className="text-caption">
          {(value ?? inherited)
            ? t(($) => $.runtimes.session_policy.on)
            : t(($) => $.runtimes.session_policy.off)}
        </span>
      )}
    </FieldShell>
  );
}
