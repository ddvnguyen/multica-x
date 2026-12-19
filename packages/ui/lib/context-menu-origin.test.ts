import { afterEach, describe, expect, it, vi } from "vitest";
import {
  contextMenuOriginRef,
  deepActiveElement,
  eventTargetElement,
} from "./context-menu-origin";

describe("eventTargetElement", () => {
  afterEach(() => {
    document.body.innerHTML = "";
  });

  it("resolves the real element for an event fired inside a shadow root", () => {
    const host = document.body.appendChild(document.createElement("div"));
    const shadow = host.attachShadow({ mode: "open" });
    const button = shadow.appendChild(document.createElement("button"));
    const seen: (Element | null)[] = [];
    const rawTargets: (EventTarget | null)[] = [];
    const onMouseDown = (event: MouseEvent) => {
      seen.push(eventTargetElement(event));
      rawTargets.push(event.target);
    };
    document.addEventListener("mousedown", onMouseDown);
    button.dispatchEvent(
      new MouseEvent("mousedown", { bubbles: true, composed: true, button: 0 }),
    );
    document.removeEventListener("mousedown", onMouseDown);

    // The document listener sees the event retargeted to the shadow host…
    expect(rawTargets).toEqual([host]);
    // …but the resolver recovers the button the press actually landed on.
    expect(seen).toEqual([button]);
  });

  it("resolves a plain (non-shadow) target to itself", () => {
    const button = document.body.appendChild(document.createElement("button"));
    const seen: (Element | null)[] = [];
    const onMouseDown = (event: MouseEvent) => seen.push(eventTargetElement(event));
    document.addEventListener("mousedown", onMouseDown);
    button.dispatchEvent(
      new MouseEvent("mousedown", { bubbles: true, composed: true, button: 0 }),
    );
    document.removeEventListener("mousedown", onMouseDown);
    expect(seen).toEqual([button]);
  });

  it("resolves a press inside a portaled context menu to its origin field", () => {
    const field = document.body.appendChild(document.createElement("div"));
    const popup = document.body.appendChild(document.createElement("div"));
    const item = popup.appendChild(document.createElement("button"));
    const release = contextMenuOriginRef(field)(popup);
    const seen: (Element | null)[] = [];
    const onMouseDown = (event: MouseEvent) => seen.push(eventTargetElement(event));
    document.addEventListener("mousedown", onMouseDown);
    item.dispatchEvent(
      new MouseEvent("mousedown", { bubbles: true, composed: true, button: 0 }),
    );
    document.removeEventListener("mousedown", onMouseDown);
    release?.();
    expect(seen).toEqual([field]);
  });
});

describe("deepActiveElement", () => {
  afterEach(() => {
    document.body.innerHTML = "";
  });

  it("descends through a shadow root to the focused element", () => {
    const host = document.body.appendChild(document.createElement("div"));
    const shadow = host.attachShadow({ mode: "open" });
    const button = shadow.appendChild(document.createElement("button"));
    const focus = vi.spyOn(button, "focus");
    button.focus();
    expect(focus).toHaveBeenCalled();
    expect(deepActiveElement(document)).toBe(button);
  });
});
