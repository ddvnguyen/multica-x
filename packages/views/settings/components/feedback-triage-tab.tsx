"use client";

import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { SettingsTab } from "./settings-layout";
import { useT } from "../../i18n";
import { toast } from "sonner";

export function FeedbackTriageTab() {
  const { t } = useT("settings");
  const wsId = useWorkspaceId();
  const qc = useQueryClient();
  const { data: settingsData } = useQuery({
    queryKey: ["feedback-triage-settings", wsId],
    queryFn: () => api.getFeedbackTriageSettings(wsId),
    enabled: !!wsId,
  });
  const { data: projectsData } = useQuery({
    queryKey: ["projects", wsId],
    queryFn: () => api.listProjects(),
    enabled: !!wsId,
  });
  const { data: agentsData } = useQuery({
    queryKey: ["agents", wsId],
    queryFn: () => api.listAgents({ workspace_id: wsId, include_archived: false }),
    enabled: !!wsId,
  });

  const projects: any[] = (projectsData as any)?.items ?? (Array.isArray(projectsData) ? projectsData : []) ?? [];
  const agents: any[] = Array.isArray(agentsData) ? agentsData : [];

  const [enabled, setEnabled] = useState(true);
  const [defaultProjectId, setDefaultProjectId] = useState("");
  const [routes, setRoutes] = useState<Record<string, string>>({});
  const [triagerType, setTriagerType] = useState("agent");
  const [triagerId, setTriagerId] = useState("");
  const [triageStatus, setTriageStatus] = useState("triage");
  const [targetWorkspaceId, setTargetWorkspaceId] = useState("");
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    const s = (settingsData as any)?.feedback_triage;
    if (!s) return;
    setEnabled(!!s.enabled);
    setDefaultProjectId(s.default_project_id ?? "");
    setRoutes(s.routes_by_type ?? {});
    setTriagerType(s.triager_type ?? "agent");
    setTriagerId(s.triager_id ?? "");
    setTriageStatus(s.triage_status ?? "triage");
    setTargetWorkspaceId(s.target_workspace_id ?? "");
  }, [settingsData]);

  const handleSave = async () => {
    setSaving(true);
    try {
      await api.updateFeedbackTriageSettings(wsId, {
        enabled,
        default_project_id: defaultProjectId,
        routes_by_type: routes,
        triager_type: triagerType,
        triager_id: triagerId,
        triage_status: triageStatus,
        target_workspace_id: targetWorkspaceId,
      });
      qc.invalidateQueries({ queryKey: ["feedback-triage-settings", wsId] });
      toast.success(t(($) => $.feedback_triage.saved));
    } catch (e) {
      toast.error(e instanceof Error ? e.message : t(($) => $.feedback_triage.save_failed));
    } finally {
      setSaving(false);
    }
  };

  const projectOptions = projects.map((p: any) => (
    <option key={p.id} value={p.id}>{p.name ?? p.id}</option>
  ));

  return (
    <SettingsTab title={t(($) => $.feedback_triage.tab_title)} description={t(($) => $.feedback_triage.tab_description)} scope="workspace">
      <div className="space-y-4 max-w-xl">
        <div className="flex items-center gap-2">
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
          <Label>{t(($) => $.feedback_triage.enabled)}</Label>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.default_project)}</Label>
          <select value={defaultProjectId} onChange={(e) => setDefaultProjectId(e.target.value)} className="w-full rounded-md border px-2 py-1 text-body">
            <option value="">—</option>
            {projectOptions}
          </select>
        </div>

        {["mmx", "workflow", "mcp", "other"].map((k) => (
          <div className="space-y-1" key={k}>
            <Label>{t(($) => $.feedback_triage.route_label, { type: k })}</Label>
            <select value={routes[k] ?? ""} onChange={(e) => setRoutes((r) => ({ ...r, [k]: e.target.value }))} className="w-full rounded-md border px-2 py-1 text-body">
              <option value="">—</option>
              {projectOptions}
            </select>
          </div>
        ))}

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triager_type)}</Label>
          <select value={triagerType} onChange={(e) => setTriagerType(e.target.value)} className="w-full rounded-md border px-2 py-1 text-body">
            <option value="agent">{t(($) => $.feedback_triage.type_agent)}</option>
            <option value="user">{t(($) => $.feedback_triage.type_user)}</option>
          </select>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triager)}</Label>
          <select value={triagerId} onChange={(e) => setTriagerId(e.target.value)} className="w-full rounded-md border px-2 py-1 text-body">
            <option value="">—</option>
            {agents.map((a: any) => (
              <option key={a.id} value={a.id}>{a.name ?? a.id}</option>
            ))}
          </select>
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.triage_status)}</Label>
          <Input value={triageStatus} onChange={(e) => setTriageStatus(e.target.value)} />
        </div>

        <div className="space-y-1">
          <Label>{t(($) => $.feedback_triage.target_workspace_id)}</Label>
          <Input value={targetWorkspaceId} onChange={(e) => setTargetWorkspaceId(e.target.value)} />
        </div>

        <Button onClick={handleSave} disabled={saving}>
          {saving ? t(($) => $.feedback_triage.saving) : t(($) => $.feedback_triage.save)}
        </Button>
      </div>
    </SettingsTab>
  );
}

export const FeedbackTriageSettingsTab = FeedbackTriageTab;
export const FeedbackTriagePanel = FeedbackTriageTab;
export const WorkspaceFeedbackTriageTab = FeedbackTriageTab;
