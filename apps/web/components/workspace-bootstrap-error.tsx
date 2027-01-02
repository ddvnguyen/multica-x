"use client";

import { Button } from "@multica/ui/components/ui/button";
import { useLogout } from "@multica/views/auth";
import { useT } from "@multica/views/i18n";

export interface WorkspaceBootstrapErrorProps {
  onRetry: () => void;
  isRetrying?: boolean;
}

export function WorkspaceBootstrapError({
  onRetry,
  isRetrying = false,
}: WorkspaceBootstrapErrorProps) {
  const { t } = useT("moct");
  const logout = useLogout();

  return (
    <div className="flex min-h-svh flex-col">
      <div className="flex flex-1 flex-col items-center justify-center gap-6 px-6 pb-12 text-center">
        <div className="space-y-2">
          <h1 className="text-display-sm font-semibold tracking-tight">
            {t(($) => $.bootstrap_error.title)}
          </h1>
          <p className="max-w-md text-muted-foreground">
            {t(($) => $.bootstrap_error.description)}
          </p>
        </div>
        <div className="flex flex-col gap-2 sm:flex-row">
          <Button onClick={onRetry} disabled={isRetrying}>
            {isRetrying
              ? t(($) => $.bootstrap_error.retrying)
              : t(($) => $.bootstrap_error.retry)}
          </Button>
          <Button variant="outline" onClick={logout}>
            {t(($) => $.bootstrap_error.sign_out)}
          </Button>
        </div>
      </div>
    </div>
  );
}
