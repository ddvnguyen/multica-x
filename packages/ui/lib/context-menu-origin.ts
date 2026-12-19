const OVERLAY_OWNER = "data-editor-overlay-owner";
const origins = new WeakMap<Element, Element>();

/**
 * A ref for a context menu's popup that records the element the menu was
 * opened on. The popup is portaled to the body, so a press or focus in it
 * reads as outside every overlay around that element. Overlays that check
 * containment resolve the event through `contextMenuOrigin`; overlays that
 * check `data-editor-overlay-owner` find the origin's owner on the popup.
 * Either way, picking Cut or Paste from a field's own menu stays inside it.
 */
export function contextMenuOriginRef(origin: Element | null) {
  return (popup: Element | null) => {
    if (!popup || !origin) return;
    origins.set(popup, origin);
    const owner = origin.closest(`[${OVERLAY_OWNER}]`)?.getAttribute(OVERLAY_OWNER);
    if (owner) popup.setAttribute(OVERLAY_OWNER, owner);
    return () => {
      origins.delete(popup);
      if (owner) popup.removeAttribute(OVERLAY_OWNER);
    };
  };
}

/**
 * Where an event target belongs: the element its context menu was opened on
 * when the target is inside one, otherwise the target itself.
 */
export function contextMenuOrigin<T extends EventTarget | null>(target: T): T | Element {
  for (let node: Node | null = target instanceof Node ? target : null; node; node = node.parentNode) {
    const origin = node instanceof Element ? origins.get(node) : undefined;
    if (origin) return origin;
  }
  return target;
}

/**
 * The element an event actually started on, resolved for listeners bound
 * outside the tree it fired in. An event dispatched inside a shadow root
 * (the dsh island) retargets to the host at document/window listeners, so
 * `event.target` reads as "outside" for every inside press and the surface
 * dismisses itself — a bubble menu unmounting on its own button's mousedown
 * before the click lands. `composedPath()[0]` is the unretargeted element;
 * it is then resolved through `contextMenuOrigin` so a press inside a
 * portaled context menu still counts as inside the field it opened on.
 */
/** `composedPath()[0]` only (no context-menu-origin resolution), for sites that read the raw `event.target`. */
export function eventPathElement(event: Event): Element | null {
  const path = typeof event.composedPath === "function" ? event.composedPath() : [];
  return (
    path.find((node): node is Element => node instanceof Element) ??
    (event.target instanceof Element ? event.target : null)
  );
}

export function eventTargetElement(event: Event): Element | null {
  const first = eventPathElement(event);
  if (!first) return null;
  const resolved = contextMenuOrigin(first);
  return resolved instanceof Element ? resolved : first;
}

/**
 * The focused element, descending through shadow roots. `document.activeElement`
 * stops at the island host, so a focus check against it misses every control
 * focused inside the shadow tree.
 */
export function deepActiveElement(doc: Document): Element | null {
  let el: Element | null = doc.activeElement;
  while (el?.shadowRoot?.activeElement) el = el.shadowRoot.activeElement;
  return el;
}
