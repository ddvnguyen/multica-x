import { useQuery } from "@tanstack/react-query";
import { useEffect } from "react";
import { ownerPresenceOptions } from "../fork";
import { setOwnerPresence } from "./owner-presence-store";

/**
 * Push the island's MOCT presence read into the rail badge's store. Renders
 * nothing. It sits in `WorkspaceGate` beside `UnreadReporter`, inside
 * CoreProvider's QueryClientProvider and with the workspace pointer armed, so
 * the same cache entry and the same server-stamped workspace are used as the
 * web rail indicator.
 */
export function OwnerPresenceReporter({ workspaceId }: { workspaceId: string }): null {
  const { data } = useQuery(ownerPresenceOptions(workspaceId));
  useEffect(() => {
    // Nothing resolved yet: keep the neutral state rather than reading a
    // pending query as "the Owner left".
    if (data === undefined) return;
    setOwnerPresence(data);
  }, [data]);
  return null;
}
