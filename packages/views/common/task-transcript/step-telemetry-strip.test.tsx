// @vitest-environment jsdom

import { cleanup, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import type { TelemetryEntry } from "@multica/core/types/agent";
import { renderWithI18n } from "../../test/i18n";
import { StepTelemetryStrip } from "./step-telemetry-strip";

afterEach(() => {
  cleanup();
});

const entries: TelemetryEntry[] = [
  {
    seq: 1,
    step_index: 0,
    event_kind: "assistant",
    model: "claude-opus",
    input_tokens: 100,
    output_tokens: 20,
    cache_read_tokens: 500,
    cache_write_tokens: 50,
    context_tokens: 650,
    duration_ms: 1200,
    metadata: {},
  },
  {
    seq: 2,
    step_index: 1,
    event_kind: "compaction",
    model: "claude-opus",
    input_tokens: 600,
    output_tokens: 10,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
    context_tokens: 640,
    duration_ms: 300,
    metadata: {},
  },
];

describe("StepTelemetryStrip", () => {
  it("renders nothing without telemetry", () => {
    const { container } = renderWithI18n(<StepTelemetryStrip telemetry={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("lists measured per-step rows and highlights compaction", () => {
    renderWithI18n(<StepTelemetryStrip telemetry={entries} />);
    expect(screen.getByText("Per-step tokens (measured)")).toBeInTheDocument();
    // Step totals are the measured per-step cost.
    expect(screen.getByText("#1 assistant · claude-opus · 670 · 650 ctx · 1200 ms")).toBeInTheDocument();
    const compaction = screen.getByTestId("telemetry-compaction-row");
    expect(compaction).toHaveClass("border-brand");
    expect(compaction).toHaveTextContent("#2 compaction");
  });
});
