export { CoreProvider } from "./core-provider";
export type { CoreProviderProps, ClientIdentity } from "./types";
export { AuthInitializer } from "./auth-initializer";
export { defaultStorage, setDefaultStorage, onDefaultStorageAdapterChanged } from "./storage";
export { createPersistStorage } from "./persist-storage";
export { createWorkspaceAwareStorage, setCurrentWorkspace, getCurrentSlug, getCurrentWsId, subscribeToCurrentSlug, registerForWorkspaceRehydration } from "./workspace-storage";
export { clearWorkspaceStorage } from "./storage-cleanup";
export { clearClientSessionData } from "./session-cleanup";
export {
  ownerPresenceKeys,
  ownerPresenceOptions,
  ownerPresencePath,
  parseOwnerPresence,
  UNKNOWN_OWNER_PRESENCE,
  OWNER_PRESENCE_REFETCH_MS,
  type OwnerPresenceSnapshot,
  type OwnerPresenceState,
} from "./owner-presence";
export {
  registerSystemNotificationClickHandler,
  isWebNotificationSupported,
  getWebNotificationPermission,
  requestWebNotificationPermission,
  showWebNotification,
  showSystemNotification,
  holdProjectNotificationFocus,
  claimProjectNotification,
  systemNotificationSuppressedByFocus,
  systemNotificationPath,
  type SystemNotificationPayload,
  type WebNotificationPermission,
} from "./system-notification";
