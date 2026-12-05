/**
 * The editor API stub Vitest resolves `vscode` to. Host unit tests exercise
 * pure helpers only; nothing here talks to a running editor.
 */
export const workspace = {
  getConfiguration: () => ({
    get: (_key: string, fallback?: unknown) => fallback,
    inspect: () => undefined,
  }),
};

export type Event<T> = (listener: (value: T) => void) => { dispose(): void };
export interface Disposable {
  dispose(): void;
}
export const window = {};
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
