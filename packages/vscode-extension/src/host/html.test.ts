import { describe, expect, it } from "vitest";
import { injectAt } from "./html";

describe("injectAt", () => {
  it("inserts the content at the marker", () => {
    expect(injectAt("<head></head>", "<head>", "<head><script></script>")).toBe(
      "<head><script></script></head>",
    );
  });

  it("keeps replacement patterns in the content literal", () => {
    const content = `<script>window.__BOOT__ = {"draft":"$& $' $\` $1"};</script>`;
    expect(injectAt("<head></head>", "<head>", content)).toBe(
      `${content}</head>`,
    );
  });

  it("leaves the document alone when the marker is absent", () => {
    expect(injectAt("<main></main>", "<head>", "<head>")).toBe("<main></main>");
  });
});
