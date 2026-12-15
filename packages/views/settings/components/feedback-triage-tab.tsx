"use client";

import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import type { Agent, MemberWithUser, Project } from "@multica/core/types";
import type { FeedbackTriageSettings } from "@multica/core/feedback";
import { SettingsTab } from "./settings-layout";
import { useT } from "../../i18n";
import { toast } from "sonner";

const ROUTE_TYPES = ["mmx", "workflow", "mcp", "other"] as const;

function projectList(data: unknown): Project[] {
  if (Array.isArray(data)) return data as Project[];
  const items = (data as { items?: Project[] } | undefined)?.items;
  return Array.isArray(items) ? items : [];
}

/**
 * Workspace Settings → Feedback Triage (M-905).
 *
 * Routing is read and written for the *source* workspace (the one the reports
 * arrive in), but every project and triager it offers belongs to the workspace
 * the cards are filed into — `target_workspace_id`, falling back to this
 * workspace when it is empty. The server rejects a project or agent from
 * another workspace, so the pickers must follow the destination too.
 */
export function FeedbackTriageTab() {
  const { t } = useT("settings");
  const wsId = useWorkspaceId();
  const qc = useQueryClient();

  const { data: settingsData } = useQuery({
    queryKey: ["feedback-triage-settings", wsId],
    queryFn: () => api.getFeedbackTriageSettings(wsId),
    enabled: !!wsId,
  });
  const { data: workspacesData } = useQuery({
    queryKey: ["workspaces"],
    queryFn: () => api.listWorkspaces(),
  });

  const [enabled, setEnabled] = useState(true);
  const [defaultProjectId, setDefaultProjectId] = useState("");
  const [routes, setRoutes] = useState<Record<string, string>>({});
  const [triagerType, setTriagerType] = useState("agent");
  const [triagerId, setTriagerId] = useState("");
  const [triageStatus, setTriageStatus] = useState("triage");
  const [targetWorkspaceId, setTargetWorkspaceId] = useState("");
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    const s = settingsData?.feedback_triage;
    if (!s) return;
    setEnabled(!!s.enabled);
    setDefaultProjectId(s.default_project_id ?? "");
    setRoutes(s.routes_by_type ?? {});
    setTriagerType(s.triager_type ?? "agent");
    setTriagerId(s.triager_id ?? "");
    setTriageStatus(s.triage_status ?? "triage");
    setTargetWorkspaceId(s.target_workspace_id ?? "");
  }, [settingsData]);

  // The workspace the cards are filed into: the configured destination, or —
  // when unset — this one. Every picker below reads from it.
  const effectiveTargetWsId = targetWorkspaceId || wsId;

  const { data: projectsData } = useQuery({
    queryKey: ["projects", effectiveTargetWsId],
    queryFn: () => api.listProjects({ workspaceId: effectiveTargetWsId }),
    enabled: !!effectiveTargetWsId,
  });
  const { data: agentsData } = useQuery({
    // Scoped away from the Reports queue's ["agents", wsId] cache (M-905):
    // that list includes archived agents, which must never be triagers.
    queryKey: ["feedback-triage", effectiveTargetWsId, "agents"],
    queryFn: () => api.listAgents({ workspace_id: effectiveTargetWsId, include_archived: false }),
    enabled: !!effectiveTargetWsId,
  });
  const { data: membersData } = useQuery({
    queryKey: ["members", effectiveTargetWsId],
    queryFn: () => api.listMembers(effectiveTargetWsId),
    enabled: !!effectiveTargetWsId && triagerType === "user",
  });

  const editable = settingsData?.editable !== false;
  const projects = projectList(projectsData);
  const agents: Agent[] = Array.isArray(agentsData) ? agentsData : [];
  const members: MemberWithUser[] = Array.isArray(membersData) ? membersData : [];
  const workspaces = Array.isArray(workspacesData) ? workspacesData : [];

  const handleSave = async () => {
    setSaving(true);
    try {
      // A triager from the previous destination workspace is not dispatchable
      // in the new one; the pickers were re-scoped, so save what is chosen now.
      const body: Partial<FeedbackTriageSettings> = {
        enabled,
        default_project_id: defaultProjectId,
        routes_by_type: routes,
        triager_type: triagerType,
        triager_id: triagerId,
        triage_status: triageStatus,
        target_workspace_id: targetWorkspaceId,
      };
      await api.updateFeedbackTriageSettings(wsId, body);
      qc.invalidateQueries({ queryKey: ["feedback-triage-settings", wsId] });
      toast.success(t(($) => $.feedback_triage.saved));
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t(($) => $.feedback_triage.save_failed));
    } finally {
      setSaving(false);
    }
  };

  const projectOptions = projects.map((p) => (
    <option key={p.id} value={p.id}>{p.title ?? p.id}</option>
  ));
  const triagerOptions =
    triagerType === "user"
      ? members.map((m) => (
          <option key={m.user_id} value={m.user_id}>{m.name || m.email || m.user_id}</option>
        ))
      : agents.map((a) => <option key={a.id} value={a.id}>{a.name ?? a.id}</option>);

  return (
    <SettingsTab title={t(($) => $.feedback_triage.tab_title)} description={t(($) => $.feedback_triage.tab_description)} scope="workspace">
      <fieldset disabled={!editable} className="space-y-4 max-w-xl disabled:opacity-60">
        <div className="flex items-center gap-2">
          <Checkbox
            checked={enabled}
            disabled={!editable}
            onCheckedChange={(v) => setEnabled(v === true)}
          />
          <Label>{t(($) => $.feedback_triage.enabled)}</Label>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.target_workspace_id)}</Label>
          <select
            value={targetWorkspaceId}
            disabled={!editable}
            onChange={(e) => {
              const next = e.target.value;
              setTargetWorkspaceId(next);
              // Projects and triagers belong to the destination workspace, so a
              // choice made for the old one cannot survive the switch.
              if ((next || wsId) !== effectiveTargetWsId) {
                setDefaultProjectId("");
                setRoutes({});
                setTriagerId("");
              }
            }}
            className="w-full rounded-md border px-2 py-1 text-body"
          >
            <option value="">—</option>
            {workspaces.map((w) => (
              <option key={w.id} value={w.id}>{w.name || w.slug}</option>
            ))}
          </select>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.default_project)}</Label>
          <select
            value={defaultProjectId}
            disabled={!editable}
            onChange={(e) => setDefaultProjectId(e.target.value)}
            className="w-full rounded-md border px-2 py-1 text-body"
          >
            <option value="">—</option>
            {projectOptions}
          </select>
        </div>

        {ROUTE_TYPES.map((k) => (
          <div className="space-y-1" key={k}>
            <Label>{t(($) => $.feedback_triage.route_label, { type: k })}</Label>
            <select
              value={routes[k] ?? ""}
              disabled={!editable}
              onChange={(e) => setRoutes((r) => ({ ...r, [k]: e.target.value }))}
              className="w-full rounded-md border px-2 py-1 text-body"
            >
              <option value="">—</option>
              {projectOptions}
            </select>
          </div>
        ))}

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triager_type)}</Label>
          <select
            value={triagerType}
            disabled={!editable}
            onChange={(e) => {
              setTriagerType(e.target.value);
              setTriagerId("");
            }}
            className="w-full rounded-md border px-2 py-1 text-body"
          >
            <option value="agent">{t(($) => $.feedback_triage.type_agent)}</option>
            <option value="user">{t(($) => $.feedback_triage.type_user)}</option>
          </select>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triager)}</Label>
          <select
            value={triagerId}
            disabled={!editable}
            onChange={(e) => setTriagerId(e.target.value)}
            className="w-full rounded-md border px-2 py-1 text-body"
          >
            <option value="">—</option>
            {triagerOptions}
          </select>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triage_status)}</Label>
          <Input
            value={triageStatus}
            disabled={!editable}
            onChange={(e) => setTriageStatus(e.target.value)}
          />
        </div>

        {editable && (
          <Button onClick={handleSave} disabled={saving}>
            {saving ? t(($) => $.feedback_triage.saving) : t(($) => $.feedback_triage.save)}
          </Button>
        )}
      </fieldset>
    </SettingsTab>
  );
}

export const FeedbackTriageSettingsTab = FeedbackTriageTab;
export const FeedbackTriagePanel = FeedbackTriageTab;
export const WorkspaceFeedbackTriageTab = FeedbackTriageTab;
