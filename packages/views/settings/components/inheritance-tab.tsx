"use client";

import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { Label } from "@multica/ui/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useCurrentMember } from "@multica/core/permissions";
import { useFeatureEnabled } from "@multica/core/config";
import { api, ApiError } from "@multica/core/api";
import { workspaceListOptions } from "@multica/core/workspace/queries";
import { useT } from "../../i18n";

interface LinkRow {
  workspace_id: string;
  source_workspace_id: string;
}

interface PreviewRole {
  key: string;
  action: string;
  adoptable: boolean;
}

interface PreviewTier {
  name: string;
  action: string;
  adoptable: boolean;
  runtime_bound: boolean;
}

interface PreviewSkill {
  name: string;
  action: string;
  adoptable: boolean;
}

interface PreviewAgent {
  name: string;
  action: string;
  adoptable: boolean;
  runtime_bound: boolean;
  needs_setup: boolean;
}

interface Preview {
  roles: PreviewRole[];
  tiers: PreviewTier[];
  skills?: PreviewSkill[];
  agents?: PreviewAgent[];
}

export function InheritanceTab() {
  const enabled = useFeatureEnabled("mmx_shared_config", false);
  return enabled ? <InheritanceBody /> : null;
}

function InheritanceBody() {
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const { role } = useCurrentMember(wsId);
  const canManage = role === "owner" || role === "admin";
  const { t } = useT("moct");
  const qc = useQueryClient();

  const workspacesQuery = useQuery(workspaceListOptions());
  const workspaces = (workspacesQuery.data ?? []).filter((w) => w.id !== wsId);

  const linkQuery = useQuery({
    queryKey: ["workspace-config-link", wsId],
    queryFn: async () => {
      try {
        return (await api.request(`/api/workspaces/${wsId}/config-link`)) as LinkRow;
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null;
        throw err;
      }
    },
    enabled: wsId !== "",
  });

  const [sourceId, setSourceId] = useState("");
  const link = linkQuery.data ?? null;
  const sourceName = (workspacesQuery.data ?? []).find(
    (w) => w.id === link?.source_workspace_id,
  )?.name;
  const [preview, setPreview] = useState<Preview | null>(null);
  const [adoptTiers, setAdoptTiers] = useState<string[]>([]);
  const [adoptRoles, setAdoptRoles] = useState<string[]>([]);
  const [adoptAgents, setAdoptAgents] = useState<string[]>([]);
  const [adoptSkills, setAdoptSkills] = useState<string[]>([]);

  const previewMutation = useMutation({
    mutationFn: async (src: string) => {
      const res = (await api.request(
        `/api/workspaces/${wsId}/config-link/preview?source=${encodeURIComponent(src)}`,
      )) as Preview;
      return res;
    },
    onSuccess: (res) => setPreview(res),
  });

  const linkMutation = useMutation({
    mutationFn: async () => {
      await api.request(`/api/workspaces/${wsId}/config-link`, {
        method: "POST",
        body: JSON.stringify({
          source_workspace_id: sourceId,
          adopt_tiers: adoptTiers,
          adopt_roles: adoptRoles,
          adopt_agents: adoptAgents,
          adopt_skills: adoptSkills,
        }),
      });
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["workspace-config-link", wsId] });
      setPreview(null);
    },
  });

  const unlinkMutation = useMutation({
    mutationFn: async () => {
      await api.request(`/api/workspaces/${wsId}/config-link`, { method: "DELETE" });
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["workspace-config-link", wsId] });
      setPreview(null);
    },
  });

  return (
    <div className="space-y-6">
      <div>
        <h3 className="text-title-sm font-medium">{t(($) => $.inheritance.title)}</h3>
        <p className="text-body text-muted-foreground">
          {t(($) => $.inheritance.description)}
        </p>
      </div>

      {linkQuery.isError ? (
        <div className="text-body text-destructive">{t(($) => $.inheritance.load_failed)}</div>
      ) : link ? (
        <div className="space-y-3">
          <p className="text-body">
            {t(($) => $.inheritance.linked_to, {
              name: sourceName ?? link.source_workspace_id,
            })}
          </p>
          {unlinkMutation.isError && (
            <div className="text-body text-destructive">
              {t(($) => $.inheritance.unlink_failed)}
            </div>
          )}
          {canManage && (
            <Button
              variant="destructive"
              onClick={() => unlinkMutation.mutate()}
              disabled={unlinkMutation.isPending}
            >
              {t(($) => $.inheritance.unlink)}
            </Button>
          )}
        </div>
      ) : (
        <div className="space-y-3">
          {!canManage ? null : (
            <>
              <div className="space-y-1">
                <Label>{t(($) => $.inheritance.source_workspace)}</Label>
                <Select
                  items={workspaces.map((w) => ({ value: w.id, label: w.name }))}
                  value={sourceId}
                  onValueChange={(v) => {
                    setSourceId(v ?? "");
                    setPreview(null);
                    setAdoptTiers([]);
                    setAdoptRoles([]);
                    setAdoptAgents([]);
                    setAdoptSkills([]);
                    previewMutation.reset();
                    linkMutation.reset();
                  }}
                >
                  <SelectTrigger>
                    <SelectValue placeholder={t(($) => $.inheritance.select_source)} />
                  </SelectTrigger>
                  <SelectContent>
                    {workspaces.map((w) => (
                      <SelectItem key={w.id} value={w.id}>
                        {w.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <Button
                onClick={() => sourceId && previewMutation.mutate(sourceId)}
                disabled={!sourceId || previewMutation.isPending}
              >
                {t(($) => $.inheritance.preview)}
              </Button>
              {previewMutation.isError && (
                <div className="text-body text-destructive">
                  {t(($) => $.inheritance.preview_failed)}
                </div>
              )}

              {preview && (
                <div className="space-y-3 rounded-md border p-3">
                  <div>
                    <h4 className="font-medium">{t(($) => $.inheritance.roles)}</h4>
                    <ul className="text-body">
                      {preview.roles.map((r) => (
                        <li key={r.key} className="flex items-center gap-2">
                          <span>
                            {r.key}: {r.action}
                          </span>
                          {r.adoptable && (
                            <label className="ml-2 flex items-center gap-1">
                              <Checkbox
                                checked={adoptRoles.includes(r.key)}
                                onCheckedChange={(checked) => {
                                  setAdoptRoles((prev) =>
                                    checked ? [...prev, r.key] : prev.filter((x) => x !== r.key),
                                  );
                                }}
                              />
                              <span>{t(($) => $.inheritance.adopt)}</span>
                            </label>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                  <div>
                    <h4 className="font-medium">{t(($) => $.inheritance.tiers)}</h4>
                    <ul className="text-body">
                      {preview.tiers.map((tier) => (
                        <li key={tier.name} className="flex items-center gap-2">
                          <span>
                            {tier.name}: {tier.action}{" "}
                            {tier.runtime_bound ? "" : t(($) => $.inheritance.no_runtime)}
                          </span>
                          {tier.adoptable && (
                            <label className="ml-2 flex items-center gap-1">
                              <Checkbox
                                checked={adoptTiers.includes(tier.name)}
                                onCheckedChange={(checked) => {
                                  setAdoptTiers((prev) =>
                                    checked
                                      ? [...prev, tier.name]
                                      : prev.filter((x) => x !== tier.name),
                                  );
                                }}
                              />
                              <span>{t(($) => $.inheritance.adopt)}</span>
                            </label>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                  <div>
                    <h4 className="font-medium">{t(($) => $.inheritance.skills)}</h4>
                    <ul className="text-body">
                      {(preview.skills ?? []).map((skill) => (
                        <li key={skill.name} className="flex items-center gap-2">
                          <span>
                            {skill.name}: {skill.action}
                          </span>
                          {skill.adoptable && (
                            <label className="ml-2 flex items-center gap-1">
                              <Checkbox
                                checked={adoptSkills.includes(skill.name)}
                                onCheckedChange={(checked) => {
                                  setAdoptSkills((prev) =>
                                    checked
                                      ? [...prev, skill.name]
                                      : prev.filter((x) => x !== skill.name),
                                  );
                                }}
                              />
                              <span>{t(($) => $.inheritance.adopt)}</span>
                            </label>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                  <div>
                    <h4 className="font-medium">{t(($) => $.inheritance.agents)}</h4>
                    <ul className="text-body">
                      {(preview.agents ?? []).map((agent) => (
                        <li key={agent.name} className="flex items-center gap-2">
                          <span>
                            {agent.name}: {agent.action}{" "}
                            {agent.runtime_bound ? "" : t(($) => $.inheritance.no_runtime)}{" "}
                            {agent.needs_setup ? t(($) => $.inheritance.needs_setup) : ""}
                          </span>
                          {agent.adoptable && (
                            <label className="ml-2 flex items-center gap-1">
                              <Checkbox
                                checked={adoptAgents.includes(agent.name)}
                                onCheckedChange={(checked) => {
                                  setAdoptAgents((prev) =>
                                    checked
                                      ? [...prev, agent.name]
                                      : prev.filter((x) => x !== agent.name),
                                  );
                                }}
                              />
                              <span>{t(($) => $.inheritance.adopt)}</span>
                            </label>
                          )}
                        </li>
                      ))}
                    </ul>
                  </div>
                  {linkMutation.isError && (
                    <div className="text-body text-destructive">
                      {t(($) => $.inheritance.link_failed)}
                    </div>
                  )}
                  <Button onClick={() => linkMutation.mutate()} disabled={linkMutation.isPending}>
                    {t(($) => $.inheritance.link)}
                  </Button>
                </div>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
}
