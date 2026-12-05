/**
 * The editor API stub Vitest resolves `vscode` to. Host unit tests exercise
 * pure helpers only; nothing here talks to a running editor.
 */
const __store: Record<string, unknown> = {};

/** Test seam: set the user-level settings the host reads. */
export function __setConfig(values: Record<string, unknown>): void {
  for (const key of Object.keys(__store)) delete __store[key];
  for (const [key, value] of Object.entries(values)) {
    __store[key.includes(".") ? key : `multica.${key}`] = value;
  }
}

export const workspace = {
  getConfiguration: (_section?: string) => ({
    get: (key: string, fallback?: unknown) => {
      const names = [key, `multica.${key}`];
      for (const name of names) {
        if (name in __store) return __store[name];
      }
      return fallback;
    },
    inspect: (key: string) => {
      const names = [key, `multica.${key}`];
      for (const name of names) {
        if (name in __store) return { globalValue: __store[name] };
      }
      return undefined;
    },
  }),
};

export type Event<T> = (listener: (value: T) => void) => { dispose(): void };
export interface Disposable {
  dispose(): void;
}
/** Mutable editor surface tests control: tabs, serializer registration. */
export interface MockTab {
  input?: { viewType: string };
}
export const __windowState: {
  tabs: MockTab[][];
  registeredSerializer?: { viewType: string };
} = { tabs: [] };
export function __setTabGroups(groups: MockTab[][]): void {
  __windowState.tabs = groups;
}
export class TabInputWebview {
  constructor(public readonly viewType: string) {}
}
export const window = {
  get tabGroups(): { all: Array<{ tabs: MockTab[] }> } {
    return { all: __windowState.tabs.map((tabs) => ({ tabs })) };
  },
  registerWebviewPanelSerializer: (viewType: string) => {
    __windowState.registeredSerializer = { viewType };
    return { dispose: () => {} };
  },
  createWebviewPanel: (
    _viewType: string,
    _title: string,
    _showOptions: unknown,
    _options: unknown,
  ) => makePanel(),
};
interface MockPanel {
  webview: {
    html: string;
    asWebviewUri: (uri: unknown) => unknown;
    cspSource: string;
    onDidReceiveMessage: () => { dispose: () => void };
    postMessage: () => void;
  };
  title: string;
  reveal: () => void;
  dispose: () => void;
  onDidDispose: (listener: () => void) => { dispose: () => void };
}
function makePanel(): MockPanel {
  return {
    webview: {
      html: "",
      asWebviewUri: (uri: unknown) => uri,
      cspSource: "",
      onDidReceiveMessage: () => ({ dispose: () => {} }),
      postMessage: () => {},
    },
    title: "",
    reveal: () => {},
    dispose: () => {},
    onDidDispose: () => ({ dispose: () => {} }),
  };
}
/** Test seam: a fake ExtensionContext with in-memory global state. */
export function __context(initial?: Record<string, unknown>): {
  extensionUri: unknown;
  extensionPath: string;
  globalState: { get: (key: string) => unknown; update: (key: string, value: unknown) => Promise<void> };
  secrets: { get: () => undefined };
  extension: { packageJSON: Record<string, unknown> };
} {
  const store = new Map<string, unknown>(Object.entries(initial ?? {}));
  return {
    extensionUri: {},
    extensionPath: '/mnt/workspace/multica_workspaces/moct-27c35c5a56cb/m-740-b0ad6481a4ac/workdir/multica-x/packages/vscode-extension',
    globalState: {
      get: (key: string) => store.get(key),
      update: (key: string, value: unknown) => {
        store.set(key, value);
        return Promise.resolve();
      },
    },
    secrets: { get: () => undefined },
    extension: { packageJSON: { version: "0.0.0-test" } },
  };
}
export const Uri = {
  parse: (value: string) => ({ toString: () => value }),
  joinPath: (...parts: unknown[]) => parts,
};
export const env = {};
export class TreeItem {
  constructor(
    public label: string | undefined,
    public collapsibleState?: number,
  ) {}
  description?: string;
  command?: unknown;
  iconPath?: unknown;
  contextValue?: string;
  resourceUri?: unknown;
}
export const TreeItemCollapsibleState = { None: 0, Collapsed: 1, Expanded: 2 };
export class ThemeIcon {
  constructor(public id: string) {}
}
export class EventEmitter<T = void> {
  event = (_listener: (value: T) => void): { dispose(): void } => ({
    dispose: () => {},
  });
  fire(): void {}
  dispose(): void {}
}
