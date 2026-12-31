import { z } from "zod";
import type {
  AgentPreset,
  ModelTier,
  ModelTierInput,
  ModelTierMember,
  ModelTierMemberInput,
  RoleCompositionPreview,
  TierRole,
} from "../../types";
import { parseWithFallback } from "../schema";
import type { AgentRoleRoute } from "./role-route-types";
import {
  AgentPresetListSchema,
  AgentPresetSchema,
  AgentRoleRouteSchema,
  EMPTY_AGENT_ROLE_ROUTE,
  EMPTY_MODEL_TIER,
  EMPTY_MODEL_TIER_MEMBER,
  EMPTY_ROLE_COMPOSITION_PREVIEW,
  ModelTierListSchema,
  ModelTierMemberListSchema,
  ModelTierMemberSchema,
  ModelTierSchema,
  RoleCompositionPreviewSchema,
  TierRoleListSchema,
} from "./schemas";
import type { MmxApiTransport } from "./transport";

export interface MmxTiersMethods {
  listModelTiers(workspaceId: string, role?: string): Promise<ModelTier[]>;
  listTierRoles(workspaceId: string): Promise<{ roles: TierRole[]; agentRoleType: boolean }>;
  createTierRole(workspaceId: string, key: string): Promise<TierRole[]>;
  renameTierRole(workspaceId: string, key: string, newKey: string): Promise<TierRole[]>;
  deleteTierRole(workspaceId: string, key: string): Promise<TierRole[]>;
  previewRoleComposition(agentId: string): Promise<RoleCompositionPreview>;
  getAgentRoleRoute(agentId: string): Promise<AgentRoleRoute>;
  listAgentPresets(workspaceId: string): Promise<AgentPreset[]>;
  createAgentPreset(
    workspaceId: string,
    input: { name: string; agent_id: string; tier_id: string },
  ): Promise<AgentPreset>;
  updateAgentPreset(
    workspaceId: string,
    presetId: string,
    input: { name: string; agent_id: string; tier_id: string },
  ): Promise<AgentPreset>;
  deleteAgentPreset(workspaceId: string, presetId: string): Promise<void>;
  createModelTier(workspaceId: string, input: ModelTierInput): Promise<ModelTier>;
  updateModelTier(workspaceId: string, tierId: string, input: ModelTierInput): Promise<ModelTier>;
  deleteModelTier(workspaceId: string, tierId: string): Promise<void>;
  reorderModelTiers(workspaceId: string, ids: string[], role?: string): Promise<ModelTier[]>;
  listModelTierMembers(workspaceId: string, tierId: string): Promise<ModelTierMember[]>;
  createModelTierMember(
    workspaceId: string,
    tierId: string,
    input: ModelTierMemberInput,
  ): Promise<ModelTierMember>;
  updateModelTierMember(
    workspaceId: string,
    tierId: string,
    memberId: string,
    input: ModelTierMemberInput,
  ): Promise<ModelTierMember>;
  deleteModelTierMember(workspaceId: string, tierId: string, memberId: string): Promise<void>;
  reorderModelTierMembers(
    workspaceId: string,
    tierId: string,
    ids: string[],
  ): Promise<ModelTierMember[]>;
  clearModelTierCooldown(
    workspaceId: string,
    tierId: string,
  ): Promise<{ tier: ModelTier; members: ModelTierMember[] }>;
}

export const mmxTiersMethods: MmxTiersMethods & ThisType<MmxApiTransport> = {
  /** The workspace's model tiers. With role, only that role's list in role order. Member-visible. */
  async listModelTiers(this: MmxApiTransport, workspaceId: string, role?: string): Promise<ModelTier[]> {
    const path = role
      ? `/api/workspaces/${workspaceId}/tiers?role=${encodeURIComponent(role)}`
      : `/api/workspaces/${workspaceId}/tiers`;
    const raw = await this.fetch<unknown>(path);
    const parsed = parseWithFallback<{ tiers: ModelTier[] } | null>(raw, z.object({ tiers: ModelTierListSchema }), null, {
      endpoint: "GET /api/workspaces/{id}/tiers",
    });
    if (!parsed) throw new Error("Invalid tiers response");
    return parsed.tiers;
  },

  /**
   * The workspace's role registry in tab order (M-497). Member-visible.
   * Also carries the workspace-scoped `agent_role_type` boolean (M-517):
   * the UI gates its Role surfaces on that value, evaluated with the
   * workspace attached. Older backends omit it — treat undefined as false.
   */
  async listTierRoles(this: MmxApiTransport, workspaceId: string): Promise<{ roles: TierRole[]; agentRoleType: boolean }> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/tiers/roles`);
    const parsed = parseWithFallback<{ roles: TierRole[]; agent_role_type?: boolean } | null>(
      raw,
      z.object({ roles: TierRoleListSchema, agent_role_type: z.boolean().optional() }),
      null,
      { endpoint: "GET /api/workspaces/{id}/tiers/roles" },
    );
    if (!parsed) throw new Error("Invalid tier roles response");
    return { roles: parsed.roles, agentRoleType: parsed.agent_role_type === true };
  },

  /**
   * Registers a workspace role (admin, M-543). Roles are free workspace-defined
   * slugs; every response is the registry in tab order.
   */
  async createTierRole(this: MmxApiTransport, workspaceId: string, key: string): Promise<TierRole[]> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/tiers/roles`, {
      method: "POST",
      body: JSON.stringify({ key }),
    });
    const parsed = parseWithFallback<{ roles: TierRole[] } | null>(
      raw,
      z.object({ roles: TierRoleListSchema }),
      null,
      { endpoint: "POST /api/workspaces/{id}/tiers/roles" },
    );
    if (!parsed) throw new Error("Invalid tier roles response");
    return parsed.roles;
  },

  /**
   * Renames a registry key (admin, M-543). Tiers carrying the old key move with
   * it, so their tab keeps every tier it had.
   */
  async renameTierRole(this: MmxApiTransport, workspaceId: string, key: string, newKey: string): Promise<TierRole[]> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/roles/${encodeURIComponent(key)}`,
      { method: "PUT", body: JSON.stringify({ key: newKey }) },
    );
    const parsed = parseWithFallback<{ roles: TierRole[] } | null>(
      raw,
      z.object({ roles: TierRoleListSchema }),
      null,
      { endpoint: "PUT /api/workspaces/{id}/tiers/roles/{roleKey}" },
    );
    if (!parsed) throw new Error("Invalid tier roles response");
    return parsed.roles;
  },

  /**
   * Removes a registry key (admin, M-543). The server refuses (`role_in_use`)
   * while a tier still carries it, so an admin moves those tiers first.
   */
  async deleteTierRole(this: MmxApiTransport, workspaceId: string, key: string): Promise<TierRole[]> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/roles/${encodeURIComponent(key)}`,
      { method: "DELETE" },
    );
    const parsed = parseWithFallback<{ roles: TierRole[] } | null>(
      raw,
      z.object({ roles: TierRoleListSchema }),
      null,
      { endpoint: "DELETE /api/workspaces/{id}/tiers/roles/{roleKey}" },
    );
    if (!parsed) throw new Error("Invalid tier roles response");
    return parsed.roles;
  },

  /**
   * Read-only inherited view for an Agent implementing a Role (M-499 slice 4):
   * Role instructions first, the Agent's own additions after, and the union
   * of both agents' enabled skills. Human-actor only; 403 when the flag is
   * off or the caller cannot see the Role.
   */
  async previewRoleComposition(this: MmxApiTransport, agentId: string): Promise<RoleCompositionPreview> {
    const raw = await this.fetch<unknown>(`/api/agents/${agentId}/role-preview`);
    return parseWithFallback(raw, RoleCompositionPreviewSchema, EMPTY_ROLE_COMPOSITION_PREVIEW, {
      endpoint: "GET /api/agents/{id}/role-preview",
    });
  },

  /**
   * Read-only route snapshot for a Role (M-1284): the workspace Role-routing
   * flag plus the Role's tier list with member runtime state. Display
   * metadata for the agent tooltip when no run context exists.
   */
  async getAgentRoleRoute(this: MmxApiTransport, agentId: string): Promise<AgentRoleRoute> {
    const raw = await this.fetch<unknown>(`/api/agents/${agentId}/role-route`);
    return parseWithFallback(raw, AgentRoleRouteSchema, EMPTY_AGENT_ROLE_ROUTE, {
      endpoint: "GET /api/agents/{id}/role-route",
    });
  },

  /** Presets are workspace-scoped and return an empty list while the workspace flag is off. */
  async listAgentPresets(this: MmxApiTransport, workspaceId: string): Promise<AgentPreset[]> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/presets`);
    const parsed = parseWithFallback<{ presets: AgentPreset[] } | null>(raw, z.object({ presets: AgentPresetListSchema }), null, {
      endpoint: "GET /api/workspaces/{id}/presets",
    });
    if (!parsed) throw new Error("Invalid presets response");
    return parsed.presets;
  },

  async createAgentPreset(
    this: MmxApiTransport,
    workspaceId: string,
    input: { name: string; agent_id: string; tier_id: string },
  ): Promise<AgentPreset> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/presets`, { method: "POST", body: JSON.stringify(input) });
    return parseWithFallback(raw, AgentPresetSchema, { id: "", workspace_id: workspaceId, name: "", agent_id: "", agent_name: "", tier_id: "", tier_name: "", tier_enabled: false }, {
      endpoint: "POST /api/workspaces/{id}/presets",
    });
  },

  async updateAgentPreset(
    this: MmxApiTransport,
    workspaceId: string,
    presetId: string,
    input: { name: string; agent_id: string; tier_id: string },
  ): Promise<AgentPreset> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/presets/${encodeURIComponent(presetId)}`, { method: "PUT", body: JSON.stringify(input) });
    return parseWithFallback(raw, AgentPresetSchema, { id: presetId, workspace_id: workspaceId, name: "", agent_id: "", agent_name: "", tier_id: "", tier_name: "", tier_enabled: false }, {
      endpoint: "PUT /api/workspaces/{id}/presets/{presetId}",
    });
  },

  async deleteAgentPreset(this: MmxApiTransport, workspaceId: string, presetId: string): Promise<void> {
    await this.fetch<unknown>(`/api/workspaces/${workspaceId}/presets/${encodeURIComponent(presetId)}`, { method: "DELETE" });
  },

  /** Adds a tier (admin). */
  async createModelTier(this: MmxApiTransport, workspaceId: string, input: ModelTierInput): Promise<ModelTier> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/tiers`, {
      method: "POST",
      body: JSON.stringify(input),
    });
    return parseWithFallback(raw, ModelTierSchema, EMPTY_MODEL_TIER, {
      endpoint: "POST /api/workspaces/{id}/tiers",
    });
  },

  /** Edits a tier (admin). Omitted fields keep their value. */
  async updateModelTier(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
    input: ModelTierInput,
  ): Promise<ModelTier> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}`,
      { method: "PUT", body: JSON.stringify(input) },
    );
    return parseWithFallback(raw, ModelTierSchema, EMPTY_MODEL_TIER, {
      endpoint: "PUT /api/workspaces/{id}/tiers/{tierId}",
    });
  },

  /** Removes a tier (admin). */
  async deleteModelTier(this: MmxApiTransport, workspaceId: string, tierId: string): Promise<void> {
    await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}`,
      { method: "DELETE" },
    );
  },

  /** Replaces the tier order (admin). Position in ids becomes the new idx; with role, only that role's list. */
  async reorderModelTiers(this: MmxApiTransport, workspaceId: string, ids: string[], role?: string): Promise<ModelTier[]> {
    const raw = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/tiers/reorder`, {
      method: "PUT",
      body: JSON.stringify(role ? { ids, role } : { ids }),
    });
    const parsed = parseWithFallback<{ tiers: ModelTier[] } | null>(raw, z.object({ tiers: ModelTierListSchema }), null, {
      endpoint: "PUT /api/workspaces/{id}/tiers/reorder",
    });
    if (!parsed) throw new Error("Invalid tiers response");
    return parsed.tiers;
  },

  /**
   * One tier's members in pick order (M-481). Member-visible, like the tier
   * list itself.
   */
  async listModelTierMembers(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
  ): Promise<ModelTierMember[]> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/members`,
    );
    const parsed = parseWithFallback<{ members: ModelTierMember[] } | null>(
      raw,
      z.object({ members: ModelTierMemberListSchema }),
      null,
      { endpoint: "GET /api/workspaces/{id}/tiers/{tierId}/members" },
    );
    if (!parsed) throw new Error("Invalid tier members response");
    return parsed.members;
  },

  /** Appends or inserts one member (admin). */
  async createModelTierMember(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
    input: ModelTierMemberInput,
  ): Promise<ModelTierMember> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/members`,
      { method: "POST", body: JSON.stringify(input) },
    );
    return parseWithFallback(raw, ModelTierMemberSchema, EMPTY_MODEL_TIER_MEMBER, {
      endpoint: "POST /api/workspaces/{id}/tiers/{tierId}/members",
    });
  },

  /** Edits one member (admin). Omitted fields keep their value. */
  async updateModelTierMember(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
    memberId: string,
    input: ModelTierMemberInput,
  ): Promise<ModelTierMember> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/members/${encodeURIComponent(memberId)}`,
      { method: "PUT", body: JSON.stringify(input) },
    );
    return parseWithFallback(raw, ModelTierMemberSchema, EMPTY_MODEL_TIER_MEMBER, {
      endpoint: "PUT /api/workspaces/{id}/tiers/{tierId}/members/{memberId}",
    });
  },

  async deleteModelTierMember(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
    memberId: string,
  ): Promise<void> {
    await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/members/${encodeURIComponent(memberId)}`,
      { method: "DELETE" },
    );
  },

  /** Replaces a tier's member order (admin). Position in ids is the new order. */
  async reorderModelTierMembers(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
    ids: string[],
  ): Promise<ModelTierMember[]> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/members/reorder`,
      { method: "PUT", body: JSON.stringify({ ids }) },
    );
    const parsed = parseWithFallback<{ members: ModelTierMember[] } | null>(
      raw,
      z.object({ members: ModelTierMemberListSchema }),
      null,
      { endpoint: "PUT /api/workspaces/{id}/tiers/{tierId}/members/reorder" },
    );
    if (!parsed) throw new Error("Invalid tier members response");
    return parsed.members;
  },

  /**
   * Explicit "clear cooldown / re-check now" (M-772, admin). Drops the armed
   * provider cooldown on the tier and all its members; the next dispatch is
   * the probe. Returns both rows so callers refresh from the server's answer.
   */
  async clearModelTierCooldown(
    this: MmxApiTransport,
    workspaceId: string,
    tierId: string,
  ): Promise<{ tier: ModelTier; members: ModelTierMember[] }> {
    const raw = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/tiers/${encodeURIComponent(tierId)}/clear-cooldown`,
      { method: "POST" },
    );
    const parsed = parseWithFallback<{ tier: ModelTier; members: ModelTierMember[] } | null>(
      raw,
      z.object({ tier: ModelTierSchema, members: ModelTierMemberListSchema }),
      null,
      { endpoint: "POST /api/workspaces/{id}/tiers/{tierId}/clear-cooldown" },
    );
    if (!parsed) throw new Error("Invalid clear cooldown response");
    return parsed;
  },
};
