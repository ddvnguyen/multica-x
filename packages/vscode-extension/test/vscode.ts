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

export const __workspaceState: {
  folders: Array<{ uri: { fsPath: string } }>;
  documents: Record<string, string>;
  shownDocuments: Array<{ uri: string; selection: unknown }>;
  activeSelectionText: string;
} = { folders: [], documents: {}, shownDocuments: [], activeSelectionText: "" };

export const workspace = {
  get workspaceFolders(): Array<{ uri: { fsPath: string } }> | undefined {
    return __workspaceState.folders.length === 0 ? undefined : __workspaceState.folders;
  },
  openTextDocument: (uri: { fsPath?: string }) => {
    const path = uri.fsPath ?? "";
    if (!(path in __workspaceState.documents)) return Promise.reject(new Error(`missing ${path}`));
    return Promise.resolve({ uri, getText: () => __workspaceState.documents[path] ?? "" });
  },
  fs: {
    stat: (uri: { fsPath?: string }) => {
      const path = uri?.fsPath ?? "";
      return path in __workspaceState.documents || __workspaceState.folders.some((f) => f.uri.fsPath === path)
        ? Promise.resolve({})
        : Promise.reject(new Error("missing"));
    },
  },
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
/** Mutable editor surface tests control: tabs, serializer and sidebar registration. */
export interface MockTab {
  input?: { viewType: string };
}
export interface MockPanel {
  webview: {
    html: string;
    asWebviewUri: (uri: unknown) => unknown;
    cspSource: string;
    onDidReceiveMessage: () => { dispose: () => void };
    postMessage: (message: unknown) => void;
  };
  title: string;
  viewColumn?: unknown;
  active?: boolean;
  reveal: () => void;
  dispose: () => void;
  onDidDispose: (listener: () => void) => { dispose: () => void };
  onDidChangeViewState: (
    listener: (event: { webviewPanel: { active: boolean } }) => void,
  ) => { dispose: () => void };
  viewStateListeners: Array<(event: { webviewPanel: { active: boolean } }) => void>;
  disposeListeners: Array<() => void>;
}
export interface MockWebviewView {
  viewType: string;
  webview: {
    html: string;
    options?: unknown;
    asWebviewUri: (uri: unknown) => unknown;
    cspSource: string;
    onDidReceiveMessage: (listener: (message: never) => void) => { dispose: () => void };
    postMessage: (message: unknown) => Promise<boolean>;
  };
  title?: string;
  description?: string;
  badge?: { value: number; tooltip: string };
  visible: boolean;
  show: () => void;
  onDidDispose: (listener: () => void) => { dispose: () => void };
  onDidChangeVisibility: (listener: () => void) => { dispose: () => void };
}
export interface MockViewProvider {
  resolveWebviewView: (view: MockWebviewView) => void | Promise<void>;
}
export const __windowState: {
  tabs: MockTab[][];
  registeredSerializer?: { viewType: string };
  registeredViews: Record<string, { provider: MockViewProvider }>;
  resolvedViews: MockWebviewView[];
  postedToSidebar: unknown[];
  tabChangeListeners: Array<() => void>;
  createdPanels: MockPanel[];
  executedCommands: Array<{ command: string; args: unknown[] }>;
  shownMessages: Array<{ level: string; message: string }>;
  openedExternal: unknown[];
} = { tabs: [], registeredViews: {}, resolvedViews: [], postedToSidebar: [], tabChangeListeners: [], createdPanels: [], executedCommands: [], shownMessages: [], openedExternal: [] };
export function __setTabGroups(groups: MockTab[][]): void {
  __windowState.tabs = groups;
}
export class Range {
  constructor(
    public readonly startLine: number,
    public readonly startCharacter: number,
    public readonly endLine: number,
    public readonly endCharacter: number,
  ) {}
}
export class DocumentLink {
  tooltip?: string;
  constructor(
    public readonly range: Range,
    public readonly target: unknown,
  ) {}
}
export class TerminalLink {
  tooltip?: string;
  constructor(
    public readonly startIndex: number,
    public readonly length: number,
    tooltip?: string,
  ) {
    if (tooltip !== undefined) this.tooltip = tooltip;
  }
}
 export class TabInputWebview {
   constructor(public readonly viewType: string) {}
 }
export function __resetWindowState(): void {
  __windowState.tabs = [];
  __windowState.registeredSerializer = undefined;
  __windowState.registeredViews = {};
  __windowState.resolvedViews = [];
  __windowState.postedToSidebar = [];
  __windowState.tabChangeListeners = [];
  __windowState.createdPanels = [];
  __windowState.executedCommands = [];
  __windowState.shownMessages = [];
  __windowState.openedExternal = [];
}
export function __resolveSidebarView(viewType = "multica.sidebar"): MockWebviewView {
  const entry = __windowState.registeredViews[viewType];
  if (entry === undefined) throw new Error(`no view provider registered for ${viewType}`);
  const received: Array<(message: never) => void> = [];
  const view: MockWebviewView = {
    viewType,
    webview: {
      html: "",
      asWebviewUri: (uri: unknown) => uri,
      cspSource: "",
      onDidReceiveMessage: (listener: (message: never) => void) => {
        received.push(listener);
        return { dispose: () => {} };
      },
      postMessage: (message: unknown) => {
        __windowState.postedToSidebar.push(message);
        return Promise.resolve(true);
      },
    },
    visible: true,
    show: () => {},
    onDidDispose: () => ({ dispose: () => {} }),
    onDidChangeVisibility: () => ({ dispose: () => {} }),
  };
  void entry.provider.resolveWebviewView(view);
  __windowState.resolvedViews.push(view);
  return view;
}
export class Position {
  constructor(
    public readonly line: number,
    public readonly character: number,
  ) {}
}

export const window = {
  get activeTextEditor(): { document: { getText(selection: unknown): string }; selection: unknown } | undefined {
    return {
      document: { getText: () => __workspaceState.activeSelectionText },
      selection: {},
    };
  },
  get tabGroups(): { all: Array<{ tabs: MockTab[] }> } {
    return { all: __windowState.tabs.map((tabs) => ({ tabs })) };
  },
  get activeTabGroup() {
    return { activeTab: undefined };
  },
  registerWebviewPanelSerializer: (viewType: string) => {
    __windowState.registeredSerializer = { viewType };
    return { dispose: () => {} };
  },
  registerWebviewViewProvider: (viewId: string, provider: MockViewProvider) => {
    __windowState.registeredViews[viewId] = { provider };
    return { dispose: () => {} };
  },
  createWebviewPanel: (
    _viewType: string,
    _title: string,
    _showOptions: unknown,
    _options: unknown,
  ) => makePanel(),
  showInformationMessage: (message: string) => {
    __windowState.shownMessages.push({ level: "info", message });
    return Promise.resolve(undefined);
  },
  showWarningMessage: (message: string) => {
    __windowState.shownMessages.push({ level: "warning", message });
    return Promise.resolve(undefined);
  },
  showTextDocument: (document: { uri: { fsPath?: string; toString(): string } }, options?: { selection?: unknown }) => {
    __workspaceState.shownDocuments.push({ uri: document.uri.fsPath ?? document.uri.toString(), selection: options?.selection });
    return Promise.resolve({});
  },
  showErrorMessage: (message: string) => {
    __windowState.shownMessages.push({ level: "error", message });
    return Promise.resolve(undefined);
  },
  registerTerminalLinkProvider: (_provider: unknown) => ({ dispose: () => {} }),
};
export const commands = {
  executeCommand: (command: string, ...args: unknown[]) => {
    __windowState.executedCommands.push({ command, args });
    return Promise.resolve(undefined);
  },
  registerCommand: (_command: string, _handler: (...args: never[]) => unknown) => ({ dispose: () => {} }),
};
export function __fireTabChange(): void {
  for (const listener of __windowState.tabChangeListeners) listener();
}
function makePanel(): MockPanel {
  const panel: MockPanel = {
    webview: {
      html: "",
      asWebviewUri: (uri: unknown) => uri,
      cspSource: "",
      onDidReceiveMessage: () => ({ dispose: () => {} }),
      postMessage: () => {},
    },
    title: "",
    reveal: () => {},
    dispose: () => {
      for (const listener of panel.disposeListeners) listener();
    },
    onDidDispose: (listener: () => void) => {
      panel.disposeListeners.push(listener);
      return { dispose: () => {} };
    },
    onDidChangeViewState: (
      listener: (event: { webviewPanel: { active: boolean } }) => void,
    ) => {
      panel.viewStateListeners.push(listener);
      return { dispose: () => {} };
    },
    viewStateListeners: [],
    disposeListeners: [],
  };
  __windowState.createdPanels.push(panel);
  return panel;
}
/** The panels `createWebviewPanel` handed out, oldest first. */
export function __panels(): MockPanel[] {
  return __windowState.createdPanels;
}
/** Fire a view-state change on a mock panel, as if the user touched its tab. */
export function __firePanelViewState(panel: MockPanel, active: boolean): void {
  for (const listener of panel.viewStateListeners) listener({ webviewPanel: { active } });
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
  parse: (value: string) => ({
    toString: () => value,
    scheme: value.split(":")[0] ?? "",
  }),
  joinPath: (...parts: unknown[]) => parts,
};
export const env = {
  openExternal: (uri: unknown) => {
    __windowState.openedExternal.push(uri);
    return Promise.resolve(true);
  },
};
export const languages = {
  registerDocumentLinkProvider: (_selector: unknown, _provider: unknown) => ({ dispose: () => {} }),
};
export const Disposable = {
  from: (...disposables: Array<{ dispose(): void }>) => ({
    dispose: () => {
      for (const disposable of disposables) disposable.dispose();
    },
  }),
};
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
export const ViewColumn = { Active: 1, Beside: -2 };
