import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";

export const machineRuntimeLimitKey = (runtimeId: string) =>
  ["runtimes", "machine-limit", runtimeId] as const;

export function machineRuntimeLimitOptions(runtimeId: string) {
  return queryOptions({
    queryKey: machineRuntimeLimitKey(runtimeId),
    queryFn: () => api.getMachineRuntimeLimit(runtimeId),
    staleTime: 30 * 1000,
    retry: 1,
  });
}
