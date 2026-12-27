import type {
  CloudRuntimeNode,
  CreateCloudRuntimeNodeRequest,
  ListCloudRuntimeNodesParams,
} from "../../runtimes/cloud-runtime";
import type {
  CreateWorkspaceAccountRequest,
  FreebuffAccount,
  FreebuffAccounts,
  UpdateWorkspaceAccountRequest,
  WorkspaceAccount,
} from "../../types";
import { parseWithFallback } from "../schema";
import {
  CloudRuntimeNodeListSchema,
  CloudRuntimeNodeSchema,
  EMPTY_CLOUD_RUNTIME_NODE,
  EMPTY_CLOUD_RUNTIME_NODE_LIST,
  FreebuffAccountSchema,
  FreebuffAccountsSchema,
  WorkspaceAccountListSchema,
  WorkspaceAccountSchema,
} from "./schemas";
import type { MmxApiTransport } from "./transport";

const EMPTY_WORKSPACE_ACCOUNT: WorkspaceAccount = {
  id: "",
  workspaceId: "",
  provider: "freebuff-desktop",
  label: "",
  enabled: false,
  createdAt: "",
  updatedAt: "",
};

export interface MmxRuntimesMethods {
  listWorkspaceAccounts(workspaceId: string): Promise<WorkspaceAccount[]>;
  createWorkspaceAccount(
    workspaceId: string,
    body: CreateWorkspaceAccountRequest,
  ): Promise<WorkspaceAccount>;
  updateWorkspaceAccount(
    workspaceId: string,
    accountId: string,
    patch: UpdateWorkspaceAccountRequest,
  ): Promise<WorkspaceAccount>;
  deleteWorkspaceAccount(workspaceId: string, accountId: string): Promise<void>;
  getFreebuffAccounts(runtimeId: string): Promise<FreebuffAccounts>;
  addFreebuffAccount(runtimeId: string): Promise<FreebuffAccount>;
  removeFreebuffAccount(runtimeId: string, accountId: string): Promise<void>;
  retryFreebuffAccountLogin(runtimeId: string, accountId: string): Promise<void>;
  setFreebuffDesktopDefaultAccount(
    runtimeId: string,
    accountId: string,
  ): Promise<{ default_account_id: string }>;
  setFreebuffDefaultAccount(runtimeId: string, accountId: string): Promise<FreebuffAccounts>;
  setFreebuffEngineVersion(runtimeId: string, version: string): Promise<FreebuffAccounts>;
  listCloudRuntimeNodes(params?: ListCloudRuntimeNodesParams): Promise<CloudRuntimeNode[]>;
  createCloudRuntimeNode(data: CreateCloudRuntimeNodeRequest): Promise<CloudRuntimeNode>;
  deleteCloudRuntimeNode(instanceId: string): Promise<void>;
}

export const mmxRuntimesMethods: MmxRuntimesMethods & ThisType<MmxApiTransport> = {
  async listWorkspaceAccounts(this: MmxApiTransport, workspaceId: string): Promise<WorkspaceAccount[]> {
    const res = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/accounts`,
    );
    return parseWithFallback(res, WorkspaceAccountListSchema, { accounts: [] }, {
      endpoint: "listWorkspaceAccounts",
    }).accounts;
  },

  async createWorkspaceAccount(
    this: MmxApiTransport,
    workspaceId: string,
    body: CreateWorkspaceAccountRequest,
  ): Promise<WorkspaceAccount> {
    const response = await this.fetch<unknown>(`/api/workspaces/${workspaceId}/accounts`, {
      method: "POST",
      body: JSON.stringify(body),
    });
    return parseWithFallback(response, WorkspaceAccountSchema, EMPTY_WORKSPACE_ACCOUNT, {
      endpoint: "createWorkspaceAccount",
    });
  },

  async updateWorkspaceAccount(
    this: MmxApiTransport,
    workspaceId: string,
    accountId: string,
    patch: UpdateWorkspaceAccountRequest,
  ): Promise<WorkspaceAccount> {
    const response = await this.fetch<unknown>(
      `/api/workspaces/${workspaceId}/accounts/${accountId}`,
      { method: "PATCH", body: JSON.stringify(patch) },
    );
    return parseWithFallback(response, WorkspaceAccountSchema, EMPTY_WORKSPACE_ACCOUNT, {
      endpoint: "updateWorkspaceAccount",
    });
  },

  async deleteWorkspaceAccount(this: MmxApiTransport, workspaceId: string, accountId: string): Promise<void> {
    await this.fetch(`/api/workspaces/${workspaceId}/accounts/${accountId}`, {
      method: "DELETE",
    });
  },

  // The Freebuff accounts a runtime holds, with the state of each sign-in.
  async getFreebuffAccounts(this: MmxApiTransport, runtimeId: string): Promise<FreebuffAccounts> {
    const raw = await this.fetch<unknown>(`/api/runtimes/${runtimeId}/freebuff`);
    return parseWithFallback<FreebuffAccounts>(raw, FreebuffAccountsSchema, { accounts: [] }, {
      endpoint: "GET /api/runtimes/:id/freebuff",
    });
  },

  // Adds an account. The daemon starts its sign-in; the link to open arrives
  // in the account list, not here.
  async addFreebuffAccount(this: MmxApiTransport, runtimeId: string): Promise<FreebuffAccount> {
    const raw = await this.fetch<unknown>(
      `/api/runtimes/${runtimeId}/freebuff/accounts`,
      { method: "POST" },
    );
    return parseWithFallback<FreebuffAccount>(raw, FreebuffAccountSchema, { id: "", state: "" }, {
      endpoint: "POST /api/runtimes/:id/freebuff/accounts",
    });
  },

  async removeFreebuffAccount(this: MmxApiTransport, runtimeId: string, accountId: string): Promise<void> {
    await this.fetch<unknown>(
      `/api/runtimes/${runtimeId}/freebuff/accounts/${accountId}`,
      { method: "DELETE" },
    );
  },

  // Asks the daemon for a new sign-in link for an account that is signed out
  // or whose link ran out.
  async retryFreebuffAccountLogin(this: MmxApiTransport, runtimeId: string, accountId: string): Promise<void> {
    await this.fetch<unknown>(
      `/api/runtimes/${runtimeId}/freebuff/accounts/${accountId}/login`,
      { method: "POST" },
    );
  },

  /**
   * Pin which account a freebuff-desktop runtime's `account_mode = default`
   * agents fall back to (M-203). An empty id clears the pin. The pin rides on
   * the runtime's Freebuff block, so the runtime query is what to refetch.
   */
  async setFreebuffDesktopDefaultAccount(
    this: MmxApiTransport,
    runtimeId: string,
    accountId: string,
  ): Promise<{ default_account_id: string }> {
    return this.fetch<{ default_account_id: string }>(
      `/api/runtimes/${runtimeId}/freebuff-desktop/default`,
      { method: "POST", body: JSON.stringify({ account_id: accountId }) },
    );
  },

  async setFreebuffDefaultAccount(this: MmxApiTransport, runtimeId: string, accountId: string): Promise<FreebuffAccounts> {
    const raw = await this.fetch<unknown>(
      `/api/runtimes/${runtimeId}/freebuff/accounts/${accountId}/default`,
      { method: "POST" },
    );
    return parseWithFallback<FreebuffAccounts>(raw, FreebuffAccountsSchema, { accounts: [] }, {
      endpoint: "POST /api/runtimes/:id/freebuff/accounts/:id/default",
    });
  },

  // Pins the orchestrator bundle version tasks run on. An empty version
  // clears the pin. The daemon applies it on the next run, not one in flight.
  async setFreebuffEngineVersion(this: MmxApiTransport, runtimeId: string, version: string): Promise<FreebuffAccounts> {
    const raw = await this.fetch<unknown>(
      `/api/runtimes/${runtimeId}/freebuff/engine-version`,
      {
        method: "POST",
        body: JSON.stringify({ version }),
      },
    );
    return parseWithFallback<FreebuffAccounts>(raw, FreebuffAccountsSchema, { accounts: [] }, {
      endpoint: "POST /api/runtimes/:id/freebuff/engine-version",
    });
  },

  async listCloudRuntimeNodes(
    this: MmxApiTransport,
    params?: ListCloudRuntimeNodesParams,
  ): Promise<CloudRuntimeNode[]> {
    const search = new URLSearchParams();
    if (params?.limit !== undefined) search.set("limit", String(params.limit));
    if (params?.offset !== undefined) search.set("offset", String(params.offset));
    const query = search.toString();
    const raw = await this.fetch<unknown>(
      `/api/cloud-runtime/nodes${query ? `?${query}` : ""}`,
    );
    return parseWithFallback(
      raw,
      CloudRuntimeNodeListSchema,
      EMPTY_CLOUD_RUNTIME_NODE_LIST,
      { endpoint: "GET /api/cloud-runtime/nodes" },
    );
  },

  async createCloudRuntimeNode(
    this: MmxApiTransport,
    data: CreateCloudRuntimeNodeRequest,
  ): Promise<CloudRuntimeNode> {
    const res = await this.fetchRaw("/api/cloud-runtime/nodes", {
      method: "POST",
      body: JSON.stringify(data),
      extraHeaders: { "Content-Type": "application/json" },
    });
    const raw = (await res.json()) as unknown;
    return parseWithFallback(
      raw,
      CloudRuntimeNodeSchema,
      EMPTY_CLOUD_RUNTIME_NODE,
      { endpoint: "POST /api/cloud-runtime/nodes" },
    );
  },

  async deleteCloudRuntimeNode(this: MmxApiTransport, instanceId: string): Promise<void> {
    await this.fetchRaw("/api/cloud-runtime/nodes", {
      method: "DELETE",
      body: JSON.stringify({ instance_id: instanceId }),
      extraHeaders: { "Content-Type": "application/json" },
    });
  },
};
