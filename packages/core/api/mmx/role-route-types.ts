/**
 * Read-only Role route snapshot types (`GET /api/agents/{id}/role-route`,
 * M-1284). Fork-owned module: kept out of the upstream `types/workspace.ts`
 * so the fork diff ratchet stays flat.
 */
export interface AgentRoleRouteMember {
  runtime_id?: string | null;
  runtime_name?: string;
  runtime_status: string;
  runtime_last_seen_at?: string | null;
  cooldown_until?: string | null;
  free_slots: number;
}

export interface AgentRoleRouteTier {
  tier_id?: string;
  name: string;
  model?: string;
  enabled: boolean;
  manual_only: boolean;
  cooldown_until?: string | null;
  members: AgentRoleRouteMember[];
}

export interface AgentRoleRoute {
  flag_on: boolean;
  tiers: AgentRoleRouteTier[];
}
