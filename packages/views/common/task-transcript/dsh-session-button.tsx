"use client";

import { createContext, useContext, type ReactNode } from "react";
import { ExternalLink } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import type { AgentTask } from "@multica/core/types/agent";

export type DshSessionOpener = (sessionId: string, url: string) => boolean | void;

const DshSessionOpenerContext = createContext<DshSessionOpener | null>(null);

interface DshSessionOpenerProviderProps {
  opener?: DshSessionOpener | null;
  value?: DshSessionOpener | null;
  children: ReactNode;
}

export function DshSessionOpenerProvider({
  opener,
  value,
  children,
}: DshSessionOpenerProviderProps) {
  const resolved = opener ?? value ?? null;
  return (
    <DshSessionOpenerContext.Provider value={resolved}>
      {children}
    </DshSessionOpenerContext.Provider>
  );
}

export function useDshSessionOpener(): DshSessionOpener | null {
  return useContext(DshSessionOpenerContext);
}

interface DshSessionButtonProps {
  task: AgentTask;
  title: string;
  className?: string;
}

function sessionIdFromTask(task: AgentTask): string | null {
  if (task.session_id) return task.session_id;
  const url = task.dsh_session_url;
  if (!url) return null;
  try {
    return new URL(url, "http://localhost").searchParams.get("dsh_session");
  } catch {
    const match = url.match(/[?&]dsh_session=([^&]+)/);
    return match && match[1] ? decodeURIComponent(match[1]) : null;
  }
}

export function DshSessionButton({ task, title, className }: DshSessionButtonProps) {
  const opener = useDshSessionOpener();
  if (!task.dsh_session_url) return null;
  const url = task.dsh_session_url;
  const sessionId = sessionIdFromTask(task);
  const canOpenInApp = !!opener && !!sessionId;

  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <a
            href={url}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={title}
            onClick={
              canOpenInApp
                ? (event) => {
                    event.preventDefault();
                    opener!(sessionId!, url);
                  }
                : undefined
            }
          />
        }
        className={cn(
          "flex items-center justify-center rounded-xs p-1 text-muted-foreground hover:text-foreground hover:bg-accent/50 transition-colors",
          className,
        )}
      >
        <ExternalLink className="h-3.5 w-3.5" />
      </TooltipTrigger>
      <TooltipContent>{title}</TooltipContent>
    </Tooltip>
  );
}
