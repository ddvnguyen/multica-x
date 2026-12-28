"use client";

import { TabBar as SharedTabBar } from "@multica/views/tabs";
import { parseEntityWindowPath } from "../../../shared/entity-window";

/** Desktop tab strip: the shared strip with detached-window support. */
export function TabBar({ v1 = false }: { v1?: boolean } = {}) {
  return (
    <SharedTabBar
      v1={v1}
      host={{
        parseEntityWindowPath: (url) => parseEntityWindowPath(url),
        openEntityWindow: ({ path, title }) => {
          if (typeof window.desktopAPI.openEntityWindow === "function") {
            void window.desktopAPI.openEntityWindow({ path, title });
            return;
          }
          void window.desktopAPI.openIssueWindow({ path, title });
        },
      }}
    />
  );
}
