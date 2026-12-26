"use client";

import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { Button } from "@multica/ui/components/ui/button";
import { Label } from "@multica/ui/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@multica/ui/components/ui/select";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useFeatureEnabled } from "@multica/core/config";
import { api, ApiError } from "@multica/core/api";
import { workspaceListOptions } from "@multica/core/workspace/queries";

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

interface Preview {
  roles: PreviewRole[];
  tiers: PreviewTier[];
}

export function InheritanceTab() {
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const enabled = useFeatureEnabled("mmx_shared_config", false);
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
    enabled: wsId !== "" && enabled,
  });

  const [sourceId, setSourceId] = useState("");
  const sourceName = (workspacesQuery.data ?? []).find((w) => w.id === link?.source_workspace_id)?.name;
  const [preview, setPreview] = useState<Preview | null>(null);
  const [adoptTiers, setAdoptTiers] = useState<string[]>([]);
  const [adoptRoles, setAdoptRoles] = useState<string[]>([]);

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

  if (!enabled) {
    return <div className="text-muted-foreground">Shared config disabled.</div>;
  }

  const link = linkQuery.data;

  return (
    <div className="space-y-6">
      <div>
        <h3 className="text-lg font-medium">Inherit agents and tiers from…</h3>
        <p className="text-sm text-muted-foreground">
          Link this workspace to a source workspace to inherit its tier roles and tiers.
        </p>
      </div>

      {linkQuery.isError ? (
        <div className="text-sm text-destructive">Failed to load link.</div>
      ) : link ? (
        <div className="space-y-3">
          <p className="text-sm">
            Linked to source workspace{" "}
            <strong>{sourceName ?? link.source_workspace_id}</strong>.
          </p>
          {unlinkMutation.isError && (
            <div className="text-sm text-destructive">Unlink failed.</div>
          )}
          <Button variant="destructive" onClick={() => unlinkMutation.mutate()} disabled={unlinkMutation.isPending}>
            Unlink
          </Button>
        </div>
      ) : (
        <div className="space-y-3">
          <div className="space-y-1">
            <Label>Source workspace</Label>
            <Select
              items={workspaces.map((w) => ({ value: w.id, label: w.name }))}
              value={sourceId}
              onValueChange={(v) => {
                setSourceId(v ?? "");
                setPreview(null);
                setAdoptTiers([]);
                setAdoptRoles([]);
              }}
            >
              <SelectTrigger>
                <SelectValue placeholder="Select source…" />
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
            Preview
          </Button>
          {previewMutation.isError && (
            <div className="text-sm text-destructive">Preview failed.</div>
          )}

          {preview && (
            <div className="space-y-3 rounded border p-3">
              <div>
                <h4 className="font-medium">Roles</h4>
                <ul className="text-sm">
                  {preview.roles.map((r) => (
                    <li key={r.key}>
                      {r.key}: {r.action}
                      {r.adoptable && (
                        <label className="ml-2">
                          <input
                            type="checkbox"
                            checked={adoptRoles.includes(r.key)}
                            onChange={(e) => {
                              setAdoptRoles((prev) =>
                                e.target.checked ? [...prev, r.key] : prev.filter((x) => x !== r.key),
                              );
                            }}
                          />
                          adopt
                        </label>
                      )}
                    </li>
                  ))}
                </ul>
              </div>
              <div>
                <h4 className="font-medium">Tiers</h4>
                <ul className="text-sm">
                  {preview.tiers.map((t) => (
                    <li key={t.name}>
                      {t.name}: {t.action} {t.runtime_bound ? "" : "(no runtime)"}
                      {t.adoptable && (
                        <label className="ml-2">
                          <input
                            type="checkbox"
                            checked={adoptTiers.includes(t.name)}
                            onChange={(e) => {
                              setAdoptTiers((prev) =>
                                e.target.checked ? [...prev, t.name] : prev.filter((x) => x !== t.name),
                              );
                            }}
                          />
                          adopt
                        </label>
                      )}
                    </li>
                  ))}
                </ul>
              </div>
              {linkMutation.isError && (
                <div className="text-sm text-destructive">Link failed.</div>
              )}
              <Button onClick={() => linkMutation.mutate()} disabled={linkMutation.isPending}>
                Link
              </Button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
