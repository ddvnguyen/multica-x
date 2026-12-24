/**
 * Trusted A2UI catalog for MMX surfaces (M-883, Slice 2; M-884/M-885
 * interactive `userAction`).
 *
 * Layout + content components reuse the published schemas from
 * `@a2ui/web_core/catalogs/basic/v1` (validation stays identical to the spec)
 * but render through local React views bound to `@multica/ui` tokens, so no
 * Lit custom elements or shadow-host styles leak into Chat, Issues, Comments,
 * or the `@multica/dsh-plugin` island. Interactive controls mirror DSH
 * `client-ui-a2ui` (Button, TextField, Select, Checkbox, Form): their `event`
 * actions dispatch through the processor's action stream to the host handler
 * installed by `A2uiActionProvider` (inert without one). Zero AgentFunctions —
 * `functionCall` actions are rejected by `schema.ts`.
 *
 * Unbound interactive controls (TextField, Checkbox, Select with no data
 * binding) keep only component-local state: Form submit dispatches its own
 * `event` action and does not fold those local values into `event.context`.
 * Agent payloads that need field values in the action must bind them.
 *
 * All views render agent-provided strings only — no hardcoded copy — so the
 * package i18n guard (`i18next/no-literal-string`) holds.
 */

import { useState, type ReactNode } from "react";
import { z } from "zod";
import { createComponentImplementation } from "@a2ui/react";
import {
  Catalog,
  type ComponentApi,
  type ResolvedChildRef,
} from "@a2ui/web_core";
import {
  A2uiCard,
  A2uiColumn,
  A2uiDivider,
  A2uiRow,
  A2uiTabs,
  A2uiText,
} from "@a2ui/web_core/catalogs/basic/v1";
import {
  ActionSchema,
  ChildSchema,
  DynamicBooleanSchema,
  DynamicStringSchema,
} from "@a2ui/web_core/v1_0";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import { cn } from "@multica/ui/lib/utils";
import {
  A2UI_PROTOCOL_VERSION,
  TRUSTED_A2UI_CATALOG_ID,
} from "./schema";

// ---------------------------------------------------------------------------
// Upstream layout primitives (spec schemas, local React views)
// ---------------------------------------------------------------------------

function classForJustify(justify: string | undefined): string {
  switch (justify) {
    case "end":
      return "justify-end";
    case "center":
      return "justify-center";
    case "spaceBetween":
      return "justify-between";
    case "spaceAround":
      return "justify-around";
    case "spaceEvenly":
      return "justify-evenly";
    case "stretch":
      return "justify-stretch";
    default:
      return "justify-start";
  }
}

function classForAlign(align: string | undefined): string {
  switch (align) {
    case "start":
      return "items-start";
    case "end":
      return "items-end";
    case "center":
      return "items-center";
    case "stretch":
      return "items-stretch";
    default:
      return "items-stretch";
  }
}

type A2uiChild = string | ResolvedChildRef;
type BuildChild = (id: string, basePath?: string) => ReactNode;

/** Binder-resolved child refs: plain ids or `{id, basePath}` data refs. */
function renderA2uiChild(buildChild: BuildChild, child: A2uiChild): ReactNode {
  return typeof child === "string"
    ? buildChild(child)
    : buildChild(child.id, child.basePath);
}

function keyForA2uiChild(child: A2uiChild, index: number): string {
  return typeof child === "string"
    ? `${index}:${child}`
    : `${index}:${child.id}`;
}

function childList(
  children: readonly A2uiChild[] | undefined,
): readonly A2uiChild[] {
  return Array.isArray(children) ? children : [];
}

function textValue(value: unknown): string {
  return typeof value === "string" ? value : "";
}

/** Action props resolve to callable dispatchers through the generic binder. */
function invokeAction(action: unknown): void {
  if (typeof action === "function") {
    void Promise.resolve((action as () => unknown)()).catch(() => undefined);
  }
}

const ColumnView = createComponentImplementation(
  A2uiColumn,
  ({ props, buildChild }) => {
    const children = childList(props.children);
    return (
      <div
        className={cn(
          "flex min-w-0 flex-col gap-3",
          classForJustify(props.justify),
          classForAlign(props.align),
        )}
      >
        {children.map((child, index) => (
          <div key={keyForA2uiChild(child, index)} className="min-w-0">
            {renderA2uiChild(buildChild, child)}
          </div>
        ))}
      </div>
    );
  },
);

const RowView = createComponentImplementation(
  A2uiRow,
  ({ props, buildChild }) => {
    const children = childList(props.children);
    return (
      <div
        className={cn(
          "flex min-w-0 flex-row flex-wrap gap-3",
          classForJustify(props.justify),
          classForAlign(props.align),
        )}
      >
        {children.map((child, index) => (
          <div key={keyForA2uiChild(child, index)} className="min-w-0">
            {renderA2uiChild(buildChild, child)}
          </div>
        ))}
      </div>
    );
  },
);

const CardView = createComponentImplementation(
  A2uiCard,
  ({ props, buildChild }) => (
    <div className="min-w-0 rounded-md border border-border bg-card p-4 text-card-foreground">
      {buildChild(props.child)}
    </div>
  ),
);

const TextView = createComponentImplementation(
  A2uiText,
  ({ props }) => {
    const text = typeof props.text === "string" ? props.text : "";
    return (
      <div
        className={cn(
          "min-w-0 whitespace-pre-wrap break-words",
          props.variant === "caption"
            ? "text-caption text-muted-foreground"
            : "text-body text-foreground",
        )}
      >
        {text}
      </div>
    );
  },
);

const DividerView = createComponentImplementation(
  A2uiDivider,
  ({ props }) =>
    props.axis === "vertical" ? (
      <div aria-hidden="true" className="mx-1 w-px self-stretch bg-border" />
    ) : (
      <hr aria-hidden="true" className="border-0 border-t border-border" />
    ),
);

function TabsViewImpl({
  tabs,
  buildChild,
}: {
  tabs: { title?: unknown; child: string }[];
  buildChild: BuildChild;
}) {
  const [selected, setSelected] = useState(0);
  const safeSelected = tabs.length === 0 ? 0 : Math.min(selected, tabs.length - 1);
  const active = tabs[safeSelected];
  return (
    <div className="min-w-0">
      <div
        role="tablist"
        className="mb-2 inline-flex max-w-full flex-wrap gap-1 rounded-md bg-muted p-1"
      >
        {tabs.map((tab, index) => (
          <button
            key={tab.child}
            type="button"
            role="tab"
            aria-selected={index === safeSelected}
            onClick={() => setSelected(index)}
            className={cn(
              "rounded-sm px-2.5 py-1 text-caption transition-colors",
              index === safeSelected
                ? "bg-card text-foreground shadow-surface"
                : "text-muted-foreground",
            )}
          >
            {typeof tab.title === "string" ? tab.title : ""}
          </button>
        ))}
      </div>
      <div role="tabpanel" className="min-w-0">
        {active ? buildChild(active.child) : null}
      </div>
    </div>
  );
}

const TabsView = createComponentImplementation(
  A2uiTabs,
  ({ props, buildChild }) => (
    <TabsViewImpl
      tabs={Array.isArray(props.tabs) ? props.tabs : []}
      buildChild={buildChild}
    />
  ),
);

// ---------------------------------------------------------------------------
// Custom display components (local schemas + local React views)
// ---------------------------------------------------------------------------

const BadgeApi = {
  name: "Badge",
  schema: z.object({
    text: z.string(),
    variant: z
      .enum(["info", "success", "warning", "danger", "neutral"])
      .optional(),
    weight: z.number().optional(),
  }),
} satisfies ComponentApi;

const BADGE_VARIANT_CLASS: Record<string, string> = {
  info: "border-info/40 bg-info/10 text-info",
  success: "border-success/40 bg-success/10 text-success",
  warning: "border-warning/40 bg-warning/10 text-warning",
  danger: "border-destructive/40 bg-destructive/10 text-destructive",
  neutral: "border-border bg-muted text-muted-foreground",
};

const BadgeView = createComponentImplementation(BadgeApi, ({ props }) => (
  <span
    className={cn(
      "inline-flex w-fit items-center rounded-full border px-2 py-0.5 text-caption font-medium",
      BADGE_VARIANT_CLASS[props.variant ?? "neutral"] ??
        BADGE_VARIANT_CLASS.neutral,
    )}
  >
    {props.text}
  </span>
));

const MetricApi = {
  name: "Metric",
  schema: z.object({
    label: z.string(),
    value: z.string(),
    delta: z.string().optional(),
    weight: z.number().optional(),
  }),
} satisfies ComponentApi;

const MetricView = createComponentImplementation(MetricApi, ({ props }) => (
  <div className="min-w-0 rounded-md border border-border bg-card p-3">
    <div className="text-caption text-muted-foreground">{props.label}</div>
    <div className="text-title font-semibold text-foreground">
      {props.value}
    </div>
    {props.delta ? (
      <div className="text-caption text-muted-foreground">{props.delta}</div>
    ) : null}
  </div>
));

const DataTableApi = {
  name: "DataTable",
  schema: z.object({
    columns: z.array(z.string()).min(1),
    rows: z.array(z.array(z.string())),
    weight: z.number().optional(),
  }),
} satisfies ComponentApi;

const DataTableView = createComponentImplementation(
  DataTableApi,
  ({ props }) => (
    <div className="min-w-0 overflow-x-auto rounded-md border border-border">
      <table className="w-full border-collapse text-body">
        <thead>
          <tr className="bg-muted">
            {props.columns.map((column, index) => (
              <th
                key={`${index}:${column}`}
                scope="col"
                className="px-3 py-1.5 text-left text-caption font-medium text-muted-foreground"
              >
                {column}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {props.rows.map((row, rowIndex) => (
            <tr key={rowIndex} className="border-t border-border">
              {props.columns.map((column, cellIndex) => (
                <td
                  key={`${cellIndex}:${column}`}
                  className="px-3 py-1.5 align-top text-foreground"
                >
                  {row[cellIndex] ?? ""}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  ),
);

const DiffSummaryApi = {
  name: "DiffSummary",
  schema: z.object({
    filesChanged: z.number().optional(),
    added: z.number().optional(),
    removed: z.number().optional(),
    files: z.array(z.string()).optional(),
    weight: z.number().optional(),
  }),
} satisfies ComponentApi;

const DiffSummaryView = createComponentImplementation(
  DiffSummaryApi,
  ({ props }) => (
    <div className="min-w-0 rounded-md border border-border bg-card p-3">
      <div className="flex flex-wrap gap-2 font-mono text-caption">
        {typeof props.filesChanged === "number" ? (
          <span className="text-muted-foreground">{props.filesChanged}</span>
        ) : null}
        {typeof props.added === "number" ? (
          <span className="text-success">{`+${props.added}`}</span>
        ) : null}
        {typeof props.removed === "number" ? (
          <span className="text-destructive">{`-${props.removed}`}</span>
        ) : null}
      </div>
      {props.files && props.files.length > 0 ? (
        <ul className="mt-2 space-y-0.5">
          {props.files.map((file) => (
            <li
              key={file}
              className="truncate font-mono text-caption text-foreground"
            >
              {file}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  ),
);

const AcEvidenceStatusApi = z.enum(["passed", "failed", "partial", "pending"]);

const AcEvidenceReportApi = {
  name: "AcEvidenceReport",
  schema: z.object({
    title: z.string().optional(),
    items: z
      .array(
        z.object({
          id: z.string(),
          status: AcEvidenceStatusApi,
          command: z.string().optional(),
          output: z.string().optional(),
          artifact: z.string().optional(),
        }),
      )
      .min(1),
    weight: z.number().optional(),
  }),
} satisfies ComponentApi;

const AC_STATUS_BADGE_CLASS: Record<string, string> = {
  passed: "border-success/40 bg-success/10 text-success",
  failed: "border-destructive/40 bg-destructive/10 text-destructive",
  partial: "border-warning/40 bg-warning/10 text-warning",
  pending: "border-border bg-muted text-muted-foreground",
};

const AcEvidenceReportView = createComponentImplementation(
  AcEvidenceReportApi,
  ({ props }) => (
    <div className="min-w-0 overflow-x-auto rounded-md border border-border">
      <table className="w-full border-collapse text-body">
        {props.title ? (
          <caption className="px-3 py-2 text-left text-caption font-medium text-muted-foreground">
            {props.title}
          </caption>
        ) : null}
        <tbody>
          {props.items.map((item) => (
            <tr
              key={item.id}
              className="border-t border-border first:border-t-0"
            >
              <td className="px-3 py-1.5 align-top font-mono text-caption text-foreground">
                {item.id}
              </td>
              <td className="px-3 py-1.5 align-top">
                <span
                  className={cn(
                    "inline-flex items-center rounded-full border px-2 py-0.5 text-caption font-medium",
                    AC_STATUS_BADGE_CLASS[item.status] ??
                      AC_STATUS_BADGE_CLASS.pending,
                  )}
                >
                  {item.status}
                </span>
              </td>
              <td className="px-3 py-1.5 align-top">
                {item.command ? (
                  <div className="font-mono text-caption text-foreground">
                    {item.command}
                  </div>
                ) : null}
                {item.output ? (
                  <div className="mt-0.5 whitespace-pre-wrap break-words text-caption text-muted-foreground">
                    {item.output}
                  </div>
                ) : null}
                {item.artifact ? (
                  <div className="mt-0.5 break-all text-caption text-muted-foreground">
                    {item.artifact}
                  </div>
                ) : null}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  ),
);

// ---------------------------------------------------------------------------
// Interactive controls (event actions only; shape validated in schema.ts).
// Without a data binding, TextField/Checkbox/Select hold only local state and
// Form submit never merges them into `event.context`.
// ---------------------------------------------------------------------------

const ButtonApi = {
  name: "Button",
  schema: z
    .object({
      label: DynamicStringSchema,
      action: ActionSchema,
      variant: z.enum(["default", "primary"]).optional(),
      weight: z.number().optional(),
    })
    .strict(),
} satisfies ComponentApi;

const ButtonView = createComponentImplementation(
  ButtonApi,
  ({ props }) => (
    <button
      type="button"
      className={cn(
        "inline-flex w-fit items-center rounded-md border px-3 py-1.5 text-caption font-medium transition-colors",
        props.variant === "primary"
          ? "border-primary bg-primary text-primary-foreground"
          : "border-border bg-card text-foreground hover:bg-muted",
      )}
      onClick={() => invokeAction(props.action)}
    >
      {textValue(props.label)}
    </button>
  ),
);

const TextFieldApi = {
  name: "TextField",
  schema: z
    .object({
      label: DynamicStringSchema.optional(),
      value: DynamicStringSchema,
      placeholder: DynamicStringSchema.optional(),
      weight: z.number().optional(),
    })
    .strict(),
} satisfies ComponentApi;

const TextFieldView = createComponentImplementation(
  TextFieldApi,
  ({ props, accessibilityRef }) => {
    const setValue = (props as { setValue?: unknown }).setValue;
    const bound =
      typeof setValue === "function" &&
      (setValue as (...args: unknown[]) => unknown).length > 0;
    const [localValue, setLocalValue] = useState(() => textValue(props.value));
    return (
      <label className="flex min-w-0 flex-col gap-1 text-caption text-muted-foreground">
        {props.label ? <span>{textValue(props.label)}</span> : null}
        <input
          ref={accessibilityRef}
          type="text"
          className="rounded-md border border-border bg-card px-2.5 py-1.5 text-body text-foreground"
          value={bound ? textValue(props.value) : localValue}
          placeholder={textValue(props.placeholder)}
          onChange={(event) => {
            const next = event.target.value;
            if (bound) {
              (props as { setValue?: (value: string) => void }).setValue?.(
                next,
              );
            } else {
              setLocalValue(next);
            }
          }}
        />
      </label>
    );
  },
);

const CheckboxApi = {
  name: "Checkbox",
  schema: z
    .object({
      label: DynamicStringSchema.optional(),
      value: DynamicBooleanSchema,
      weight: z.number().optional(),
    })
    .strict(),
} satisfies ComponentApi;

const CheckboxView = createComponentImplementation(
  CheckboxApi,
  ({ props, accessibilityRef }) => {
    const setValue = (props as { setValue?: unknown }).setValue;
    const bound =
      typeof setValue === "function" &&
      (setValue as (...args: unknown[]) => unknown).length > 0;
    const [localChecked, setLocalChecked] = useState(() => props.value === true);
    return (
      <label className="inline-flex items-center gap-2 text-body text-foreground">
        <Checkbox
          ref={accessibilityRef}
          checked={bound ? props.value === true : localChecked}
          onCheckedChange={(next) => {
            if (bound) {
              (props as { setValue?: (value: boolean) => void }).setValue?.(
                next,
              );
            } else {
              setLocalChecked(next);
            }
          }}
        />
        {props.label ? <span>{textValue(props.label)}</span> : null}
      </label>
    );
  },
);

const SelectOption = z.union([
  z.string(),
  z.object({ label: z.string(), value: z.string() }).strict(),
]);

const SelectApi = {
  name: "Select",
  schema: z
    .object({
      label: DynamicStringSchema.optional(),
      value: DynamicStringSchema,
      options: z.array(SelectOption).min(1),
      weight: z.number().optional(),
    })
    .strict(),
} satisfies ComponentApi;

const SelectView = createComponentImplementation(
  SelectApi,
  ({ props, accessibilityRef }) => {
    const setValue = (props as { setValue?: unknown }).setValue;
    const bound =
      typeof setValue === "function" &&
      (setValue as (...args: unknown[]) => unknown).length > 0;
    const [localValue, setLocalValue] = useState(() => textValue(props.value));
    return (
      <label className="flex min-w-0 flex-col gap-1 text-caption text-muted-foreground">
        {props.label ? <span>{textValue(props.label)}</span> : null}
        <select
          ref={accessibilityRef}
          className="rounded-md border border-border bg-card px-2.5 py-1.5 text-body text-foreground"
          value={bound ? textValue(props.value) : localValue}
          onChange={(event) => {
            const next = event.target.value;
            if (bound) {
              (props as { setValue?: (value: string) => void }).setValue?.(
                next,
              );
            } else {
              setLocalValue(next);
            }
          }}
        >
          {props.options.map((option) => {
            const value = typeof option === "string" ? option : option.value;
            const label = typeof option === "string" ? option : option.label;
            return (
              <option key={value} value={value}>
                {label}
              </option>
            );
          })}
        </select>
      </label>
    );
  },
);

const FormApi = {
  name: "Form",
  schema: z
    .object({
      child: ChildSchema,
      submitLabel: DynamicStringSchema,
      action: ActionSchema,
      weight: z.number().optional(),
    })
    .strict(),
} satisfies ComponentApi;

const FormView = createComponentImplementation(
  FormApi,
  ({ props, buildChild }) => (
    <form
      className="flex min-w-0 flex-col gap-3"
      onSubmit={(event) => {
        event.preventDefault();
        invokeAction(props.action);
      }}
    >
      {buildChild(props.child)}
      <div className="flex justify-end">
        <button
          type="submit"
          className="inline-flex w-fit items-center rounded-md border border-primary bg-primary px-3 py-1.5 text-caption font-medium text-primary-foreground"
        >
          {textValue(props.submitLabel)}
        </button>
      </div>
    </form>
  ),
);

// ---------------------------------------------------------------------------
// Trusted catalog
// ---------------------------------------------------------------------------

/**
 * The v1 trusted catalog: upstream layout/content schemas rendered through
 * local React views, local display components, and interactive controls whose
 * `event` actions flow to the host `A2uiActionProvider`. Zero AgentFunctions —
 * the surface host never sets an outbound listener, so even a smuggled
 * `callAgentFunction` has nowhere to go.
 */
export const trustedA2uiCatalog = new Catalog(
  TRUSTED_A2UI_CATALOG_ID,
  A2UI_PROTOCOL_VERSION,
  [
    ColumnView,
    RowView,
    CardView,
    TextView,
    BadgeView,
    MetricView,
    DataTableView,
    DiffSummaryView,
    TabsView,
    DividerView,
    AcEvidenceReportView,
    ButtonView,
    TextFieldView,
    CheckboxView,
    SelectView,
    FormView,
  ],
  [],
);
