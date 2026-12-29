"use client";

import { useMemo, useState, type ReactNode } from "react";
import {
  Calendar,
  Check,
  ChevronsUpDown,
  CircleDot,
  Clock,
  Flag,
  Folder,
  Globe,
  Tag,
} from "@multica/ui/icons";
import { toast } from "sonner";
import { Button } from "@multica/ui/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { Switch } from "@multica/ui/components/ui/switch";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@multica/ui/components/ui/popover";
import {
  Command,
  CommandEmpty,
  CommandInput,
  CommandItem,
  CommandList,
} from "@multica/ui/components/ui/command";
import type { SupportedLocale } from "@multica/core/i18n";
import { useV1LayoutOverride } from "@multica/core/navigation";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useAuthStore } from "@multica/core/auth";
import { useChatStore } from "@multica/core/chat";
import {
  useCommentComposerStore,
  type CommentImageLayout,
  type RunningAgentReply,
} from "@multica/core/issues/stores";
import {
  useTimelineDisplayStore,
  type TimelineOrder,
} from "@multica/core/issues/stores/timeline-display-store";
import {
  useIssueOpeningStore,
  type IssueOpenMode,
} from "@multica/core/issues/stores/issue-opening-store";
import {
  DEFAULT_ISSUE_CREATE_FIELDS,
  ISSUE_CREATE_FIELDS,
  useIssueCreateSettingsStore,
  type IssueCreateField,
} from "@multica/core/issues/stores/issue-create-settings-store";
import { useInsightTabsStore } from "@multica/core/issues/stores";
import { api } from "@multica/core/api";
import { cn } from "@multica/ui/lib/utils";
import { browserTimezone, timezoneOptions } from "../../common/timezone-select";
import { useLanguageSwitch } from "../../common/use-language-switch";
import { SegmentedToggle } from "../../common/segmented-toggle";
import { useIssueOpeningCapability } from "../../issues/surface/issue-opening-capability";
import { useT } from "../../i18n";
import { QuickChatAgentRow } from "./quick-chat-agent-row";
import {
  SETTINGS_ANCHOR_ATTR,
  SettingsCard,
  SettingsRow,
  SettingsSection,
  SettingsTab,
} from "./settings-layout";

const ISSUE_FIELD_ICON: Record<IssueCreateField, React.ComponentType<{ className?: string }>> = {
  status: CircleDot,
  priority: Flag,
  labels: Tag,
  project: Folder,
  due_date: Calendar,
  start_date: Clock,
};

export function PreferencesTab({
  extraRows,
}: {
  /**
   * Rows a host appends to Preferences. A display preference the host owns —
   * the dsh panel's zoom — belongs on this page but not in this app's
   * vocabulary, so the host supplies the row and the page only decides where
   * it sits.
   */
  extraRows?: ReactNode;
} = {}) {
  const { t } = useT("settings");
  const { t: tMoct } = useT("moct");
  const { canToggleLayout, preferClassic, setPreferClassic } = useV1LayoutOverride(useCurrentWorkspace());
  const fields = useIssueCreateSettingsStore((s) => s.issueCreateFields);
  const setFieldVisible = useIssueCreateSettingsStore((s) => s.setIssueCreateFieldVisible);
  const fieldsAreDefault =
    fields.length === DEFAULT_ISSUE_CREATE_FIELDS.length &&
    DEFAULT_ISSUE_CREATE_FIELDS.every((f) => fields.includes(f));

  const resetIssueFields = () => {
    for (const field of ISSUE_CREATE_FIELDS) {
      setFieldVisible(field, DEFAULT_ISSUE_CREATE_FIELDS.includes(field));
    }
  };

  return (
    <SettingsTab title={t(($) => $.page.tabs.preferences)}>
      <SettingsSection title={t(($) => $.preferences.region_title)} anchor="region">
        <SettingsCard>
          <LanguageRow />
          <TimezoneRow />
        </SettingsCard>
      </SettingsSection>

      {canToggleLayout && (
        <SettingsSection title={t(($) => $.preferences.layout_title)} anchor="layout">
          <SettingsCard>
            <SettingsRow
              label={t(($) => $.preferences.classic_layout)}
              description={t(($) => $.preferences.classic_layout_description)}
            >
              <Switch
                checked={preferClassic}
                onCheckedChange={setPreferClassic}
                aria-label={t(($) => $.preferences.classic_layout)}
              />
            </SettingsRow>
          </SettingsCard>
        </SettingsSection>
      )}

      <SettingsSection title={t(($) => $.preferences.chat_agents_title)} anchor="chat-agents">
        <SettingsCard>
          <div>
            <FloatingChatRow />
            <QuickChatAgentRow inset />
          </div>
          <RunningAgentReplyRow />
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title={t(($) => $.preferences.comments_title)} anchor="comments">
        <SettingsCard>
          <CommentImageLayoutRow />
          <AutoFoldAgentHandoffsRow />
          <AutoFoldLongCommentsRow />
          <StickyCommentBarRow />
          <TimelineOrderRow />
        </SettingsCard>
      </SettingsSection>

      <SettingsSection
        title={tMoct(($) => $.settings.preferences.agent_runs_title)}
        anchor="agent-runs"
      >
        <SettingsCard>
          <InsightTabsRow />
        </SettingsCard>
      </SettingsSection>

      <SettingsSection
        title={t(($) => $.preferences.issues_section_title)}
        anchor="issue-opening"
        action={
          <Button
            variant="outline"
            size="sm"
            disabled={fieldsAreDefault}
            onClick={resetIssueFields}
          >
            {t(($) => $.preferences.reset_fields)}
          </Button>
        }
      >
        <SettingsCard>
          <IssueOpeningRow />
          <IssueFieldsBlock />
        </SettingsCard>
      </SettingsSection>

      {/*
        Host-owned rows (the dsh panel's zoom). Upstream moved theme to its own
        Appearance tab, so the fork's hook no longer has a theme section to sit
        after; it renders only when a host supplies rows, which keeps the web
        and desktop pages exactly as upstream ships them.
      */}
      {extraRows ? (
        <SettingsSection
          title={t(($) => $.page.tabs.appearance)}
          anchor="appearance"
        >
          <SettingsCard>{extraRows}</SettingsCard>
        </SettingsSection>
      ) : null}
    </SettingsTab>
  );
}

function LanguageRow() {
  const { t } = useT("settings");
  const {
    options: languageOptions,
    currentLocale,
    changeLanguage: handleLanguageChange,
  } = useLanguageSwitch();

  return (
    <SettingsRow
      anchor="language"
      label={t(($) => $.preferences.language.title)}
      size="select"
    >
      <Select
        items={languageOptions}
        value={currentLocale}
        onValueChange={(next) => {
          if (next) void handleLanguageChange(next as SupportedLocale);
        }}
      >
        <SelectTrigger
          size="sm"
          className="w-full"
          aria-label={t(($) => $.preferences.language.title)}
        >
          <SelectValue>
            {languageOptions.find((option) => option.value === currentLocale)?.label}
          </SelectValue>
        </SelectTrigger>
        <SelectContent align="end">
          {languageOptions.map((option) => (
            <SelectItem key={option.value} value={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </SettingsRow>
  );
}

function RunningAgentReplyRow() {
  const { t } = useT("settings");
  const value = useCommentComposerStore((s) => s.runningAgentReply);
  const setValue = useCommentComposerStore((s) => s.setRunningAgentReply);
  const label = t(($) => $.preferences.running_agent_reply.title);

  return (
    <SettingsRow
      anchor="running-agent-reply"
      label={label}
      description={t(($) => $.preferences.running_agent_reply.hint)}
    >
      <div role="group" aria-label={label}>
        <SegmentedToggle<RunningAgentReply>
          value={value}
          onChange={setValue}
          buttonClassName="px-2.5 py-1 text-caption"
          options={[
            ["steer", t(($) => $.preferences.running_agent_reply.steer)],
            ["after_run", t(($) => $.preferences.running_agent_reply.after_run)],
          ]}
        />
      </div>
    </SettingsRow>
  );
}

function CommentImageLayoutRow() {
  const { t } = useT("settings");
  const value = useCommentComposerStore((s) => s.imageLayout);
  const setValue = useCommentComposerStore((s) => s.setImageLayout);
  const label = t(($) => $.preferences.comment_images.title);
  return (
    <SettingsRow anchor="comment-images" label={label}>
      <div role="group" aria-label={label}>
        <SegmentedToggle<CommentImageLayout>
          value={value}
          onChange={setValue}
          buttonClassName="px-3 py-1 text-caption"
          options={[
            ["thumbnails", t(($) => $.preferences.comment_images.thumbnails)],
            ["full", t(($) => $.preferences.comment_images.full)],
          ]}
        />
      </div>
    </SettingsRow>
  );
}

function AutoFoldAgentHandoffsRow() {
  const { t } = useT("settings");
  const enabled = useCommentComposerStore((s) => s.autoFoldAgentHandoffs);
  const setEnabled = useCommentComposerStore((s) => s.setAutoFoldAgentHandoffs);
  const label = t(($) => $.preferences.auto_fold_agent_handoffs.title);

  return (
    <SettingsRow
      anchor="auto-fold-agent-handoffs"
      label={label}
      description={t(($) => $.preferences.auto_fold_agent_handoffs.short_hint)}
    >
      <Switch
        checked={enabled}
        onCheckedChange={setEnabled}
        aria-label={label}
      />
    </SettingsRow>
  );
}

function AutoFoldLongCommentsRow() {
  const { t } = useT("settings");
  const enabled = useCommentComposerStore((s) => s.autoFoldLongComments);
  const setEnabled = useCommentComposerStore((s) => s.setAutoFoldLongComments);
  const label = t(($) => $.preferences.auto_fold_comments.title);

  return (
    <SettingsRow
      anchor="auto-fold-comments"
      label={label}
      description={t(($) => $.preferences.auto_fold_comments.short_hint)}
    >
      <Switch
        checked={enabled}
        onCheckedChange={setEnabled}
        aria-label={label}
      />
    </SettingsRow>
  );
}

function StickyCommentBarRow() {
  const { t } = useT("settings");
  const sticky = useCommentComposerStore((s) => s.sticky);
  const toggleSticky = useCommentComposerStore((s) => s.toggleSticky);
  const label = t(($) => $.preferences.sticky_comment_bar.title);

  return (
    <SettingsRow
      anchor="sticky-comment-bar"
      label={label}
      description={t(($) => $.preferences.sticky_comment_bar.short_hint)}
    >
      <Switch
        checked={sticky}
        onCheckedChange={() => toggleSticky()}
        aria-label={label}
      />
    </SettingsRow>
  );
}

/**
 * Issue activity reading order, shared with the Activity header toggle: both
 * read and write the same persisted `multica_timeline_display` preference,
 * so flipping one updates the other. Newest-first puts the latest entry on
 * top on long-running issues; oldest-first is the long-standing default.
 */
function TimelineOrderRow() {
  const { t } = useT("moct");
  const value = useTimelineDisplayStore((s) => s.order);
  const setValue = useTimelineDisplayStore((s) => s.setOrder);
  const options: { value: TimelineOrder; label: string }[] = [
    { value: "oldest-first", label: t(($) => $.settings.preferences.timeline_order.oldest_first) },
    { value: "newest-first", label: t(($) => $.settings.preferences.timeline_order.newest_first) },
  ];

  return (
    <SettingsRow
      anchor="timeline-order"
      label={t(($) => $.settings.preferences.timeline_order.title)}
      description={t(($) => $.settings.preferences.timeline_order.hint)}
      size="select"
    >
      <Select
        items={options}
        value={value}
        onValueChange={(next) => {
          if (next && next !== value) setValue(next as TimelineOrder);
        }}
      >
        <SelectTrigger
          size="sm"
          className="w-full"
          aria-label={t(($) => $.settings.preferences.timeline_order.title)}
        >
          <SelectValue>
            {options.find((option) => option.value === value)?.label}
          </SelectValue>
        </SelectTrigger>
        <SelectContent align="end">
          {options.map((option) => (
            <SelectItem key={option.value} value={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </SettingsRow>
  );
}

/**
 * The run dialog's Trajectory and Context tabs, their charts and the step
 * telemetry behind them. One switch for every run: off leaves the plain
 * Transcript, which is what the dialog showed before those tabs existed.
 */
function InsightTabsRow() {
  const { t } = useT("moct");
  const enabled = useInsightTabsStore((s) => s.enabled);
  const setEnabled = useInsightTabsStore((s) => s.setEnabled);
  return (
    <SettingsRow
      anchor="insight-tabs"
      label={t(($) => $.settings.preferences.insight_tabs.title)}
      description={t(($) => $.settings.preferences.insight_tabs.hint)}
    >
      <Switch
        checked={enabled}
        onCheckedChange={(checked) => setEnabled(checked)}
        aria-label={t(($) => $.settings.preferences.insight_tabs.title)}
      />
    </SettingsRow>
  );
}

/**
 * What a plain click on an issue card or row opens across the issue views.
 * The hint carries the one non-obvious part: Shift+Click opens the other one,
 * so the alternative stays one click away whichever is chosen. Only the modes
 * the host can actually show are offered — web and the tabbed island list all
 * three, desktop keeps Full page and Side preview.
 */
function IssueOpeningRow() {
  const { t } = useT("settings");
  const { t: tMoct } = useT("moct");
  const capability = useIssueOpeningCapability();
  const storedValue = useIssueOpeningStore((s) => s.openMode);
  const value = capability.openMode ?? storedValue;
  const setValue = useIssueOpeningStore((s) => s.setOpenMode);
  const label = t(($) => $.issue.opening.click);
  return (
    <SettingsRow
      anchor="issue-opening"
      label={label}
      description={t(($) => $.issue.opening.hint)}
    >
      <div role="group" aria-label={label}>
        <SegmentedToggle<IssueOpenMode>
          value={value}
          onChange={setValue}
          buttonClassName="px-3 py-1 text-caption"
          options={[
            // The full-page gesture leads: the in-place page wherever the host
            // has one, otherwise the header tab that stands in for it on the
            // tabbed island (M-313).
            ...(capability.supportsPage
              ? [["page", t(($) => $.issue.opening.page)] as const]
              : capability.supportsTabs
                ? [["tab", tMoct(($) => $.settings.issue.opening.tab)] as const]
                : []),
            // Side preview wherever the host can preview: the column where
            // the shell publishes one (MMX, M-336), the floating peek
            // otherwise (M-330).
            ...(capability.supportsPeek
              ? [["peek", t(($) => $.issue.opening.peek)] as const]
              : []),
            // A host with a page *and* a strip lists New tab third, beside
            // both (the web dashboard, M-480).
            ...(capability.supportsPage && capability.supportsTabs
              ? [["tab", tMoct(($) => $.settings.issue.opening.tab)] as const]
              : []),
            // M-920: the modal dialog works on every host; its size is chosen
            // inside the dialog (Default / Wide).
            ["dialog", tMoct(($) => $.settings.issue.opening.dialog)] as const,
          ]}
        />
      </div>
    </SettingsRow>
  );
}

function FloatingChatRow() {
  const { t } = useT("settings");
  const enabled = useChatStore((s) => s.floatingChatEnabled);
  const setEnabled = useChatStore((s) => s.setFloatingChatEnabled);
  return (
    <SettingsRow anchor="chat" label={t(($) => $.chat.floating_label)}>
      <Switch
        checked={enabled}
        onCheckedChange={(checked) => setEnabled(checked)}
        aria-label={t(($) => $.chat.floating_label)}
      />
    </SettingsRow>
  );
}

function IssueFieldsBlock() {
  const { t } = useT("settings");
  const fields = useIssueCreateSettingsStore((s) => s.issueCreateFields);
  const setFieldVisible = useIssueCreateSettingsStore(
    (s) => s.setIssueCreateFieldVisible,
  );

  return (
    <div
      {...{ [SETTINGS_ANCHOR_ATTR]: "issue" }}
      className="scroll-mt-6 px-4 py-3 transition-colors duration-200 ease-ui-out motion-reduce:transition-none data-[flash=true]:bg-surface-selected"
    >
      <div className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
        <span className="text-label font-medium text-foreground">
          {t(($) => $.preferences.issue_fields_title)}
        </span>
        <span className="text-caption text-muted-foreground">
          {t(($) => $.preferences.issue_fields_short_hint)}
        </span>
      </div>
      <div
        role="group"
        aria-label={t(($) => $.preferences.issue_fields_title)}
        className="grid grid-cols-2 gap-2 sm:grid-cols-3"
      >
        {ISSUE_CREATE_FIELDS.map((field: IssueCreateField) => {
          const fieldLabel = t(($) => $.issue.fields[field]);
          const checked = fields.includes(field);
          const Icon = ISSUE_FIELD_ICON[field];
          return (
            <button
              key={field}
              type="button"
              role="switch"
              aria-checked={checked}
              aria-label={fieldLabel}
              onClick={() => setFieldVisible(field, !checked)}
              className={cn(
                "flex h-8 min-w-0 items-center justify-between gap-1.5 rounded-lg border px-2.5 text-caption transition-[background-color,border-color,color,box-shadow] duration-150 ease-ui-out outline-none focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-ring motion-reduce:transition-none",
                checked
                  ? "border-surface-border bg-surface font-medium text-foreground shadow-surface"
                  : "border-surface-border/70 bg-muted/40 text-muted-foreground hover:bg-surface-hover hover:text-foreground",
              )}
            >
              <span className="flex min-w-0 items-center gap-1.5">
                <Icon className="size-3.5 shrink-0" aria-hidden="true" />
                <span className="truncate">{fieldLabel}</span>
              </span>
              <span
                aria-hidden="true"
                className={cn(
                  "flex size-3.5 shrink-0 items-center justify-center rounded-xs transition-colors duration-150 ease-ui-out motion-reduce:transition-none",
                  checked
                    ? "bg-primary text-primary-foreground"
                    : "border border-input bg-background",
                )}
              >
                {checked ? <Check className="size-2.5" /> : null}
              </span>
            </button>
          );
        })}
      </div>
    </div>
  );
}

const BROWSER_TZ_VALUE = "__browser__";

function utcOffset(tz: string): string {
  try {
    const part = new Intl.DateTimeFormat("en-US", {
      timeZone: tz,
      timeZoneName: "shortOffset",
    })
      .formatToParts(new Date())
      .find((p) => p.type === "timeZoneName")?.value;
    return part ? part.replace(/^GMT/, "UTC").replace(/^UTC$/, "UTC+0") : "";
  } catch {
    return "";
  }
}

function TimezoneRow() {
  const { t } = useT("settings");
  const user = useAuthStore((s) => s.user);
  const setUser = useAuthStore((s) => s.setUser);
  const [open, setOpen] = useState(false);
  const stored = user?.timezone ?? null;
  const browser = browserTimezone();
  const value = stored ?? BROWSER_TZ_VALUE;

  const options = useMemo(
    () =>
      timezoneOptions(stored ?? browser).map((tz) => ({
        tz,
        offset: utcOffset(tz),
      })),
    [stored, browser],
  );

  const handleChange = async (next: string) => {
    setOpen(false);
    if (next === value) return;
    const payload = next === BROWSER_TZ_VALUE ? "" : next;
    try {
      const updated = await api.updateMe({ timezone: payload });
      setUser(updated);
    } catch (err) {
      toast.error(
        err instanceof Error && err.message
          ? err.message
          : t(($) => $.preferences.timezone.sync_failed),
      );
    }
  };

  const current = stored ?? browser;
  const suffix = stored ? "" : t(($) => $.preferences.timezone.browser_suffix);

  return (
    <SettingsRow
      anchor="timezone"
      label={t(($) => $.preferences.timezone.title)}
      size="select-wide"
    >
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger
          render={
            <button
              type="button"
              aria-label={t(($) => $.preferences.timezone.title)}
              className="flex h-8 w-full items-center gap-1.5 rounded-lg border border-input bg-surface pl-2.5 pr-2 text-left text-label outline-none transition-colors duration-150 ease-ui-out focus-visible:border-ring focus-visible:ring-1 focus-visible:ring-ring dark:bg-input/30 dark:hover:bg-input/50 motion-reduce:transition-none"
            />
          }
        >
          <Globe aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
          <span className="min-w-0 flex-1 truncate font-mono text-caption">
            {current}
            {suffix}
          </span>
          <span className="shrink-0 text-caption text-muted-foreground">
            {utcOffset(current)}
          </span>
          <ChevronsUpDown aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
        </PopoverTrigger>
        <PopoverContent align="end" className="w-80 overflow-hidden rounded-menu p-0">
          <Command
            filter={(itemValue, search) =>
              itemValue.toLocaleLowerCase().includes(search.trim().toLocaleLowerCase()) ? 1 : 0
            }
          >
            <CommandInput placeholder={t(($) => $.preferences.timezone.search)} />
            <CommandList>
              <CommandEmpty>{t(($) => $.preferences.timezone.empty)}</CommandEmpty>
              <CommandItem
                value={`${browser} ${t(($) => $.preferences.timezone.browser_suffix)}`}
                data-checked={value === BROWSER_TZ_VALUE}
                onSelect={() => void handleChange(BROWSER_TZ_VALUE)}
              >
                <span className="min-w-0 flex-1 truncate font-mono text-caption">
                  {browser}
                  {t(($) => $.preferences.timezone.browser_suffix)}
                </span>
                <span className="text-caption text-muted-foreground">{utcOffset(browser)}</span>
              </CommandItem>
              {options.map(({ tz, offset }) => (
                <CommandItem
                  key={tz}
                  value={`${tz} ${offset}`}
                  data-checked={value === tz}
                  onSelect={() => void handleChange(tz)}
                >
                  <span className="min-w-0 flex-1 truncate font-mono text-caption">{tz}</span>
                  <span className="text-caption text-muted-foreground">{offset}</span>
                </CommandItem>
              ))}
            </CommandList>
          </Command>
        </PopoverContent>
      </Popover>
    </SettingsRow>
  );
}
