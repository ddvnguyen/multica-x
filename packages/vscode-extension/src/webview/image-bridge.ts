import { BRIDGE_ORIGIN } from "./bridge";

/**
 * Images cannot carry a credential.
 *
 * Most of the fork's media already goes through the blob path — the inline
 * media hook fetches auth-gated attachments whenever `apiBaseUrl` is non-empty —
 * but avatars and a few other `<img>` sources are still built by prefixing the
 * API base URL directly. A document with no cookie and no network route to the
 * server cannot load those, so every such image is re-fetched through the
 * bridge and re-pointed at a `blob:` URL.
 *
 * The observer is what makes this hold for images that appear later: a list
 * that scrolled into view, a member row that arrived with a realtime event.
 */
export function installImageBridge(): void {
  const rewrite = (image: HTMLImageElement): void => {
    const source = image.getAttribute("src");
    if (source === null || !source.startsWith(BRIDGE_ORIGIN)) return;
    if (image.dataset.multicaBridgeSrc === source) return;
    image.dataset.multicaBridgeSrc = source;
    // Drop the address before the browser can request it: this document cannot
    // resolve the bridge origin, and the only useful request is the relayed one
    // below.
    image.removeAttribute("src");
    void fetch(source)
      .then((response) => (response.ok ? response.blob() : null))
      .then((blob) => {
        if (blob !== null) image.src = URL.createObjectURL(blob);
      })
      .catch(() => {
        // A missing avatar is not a reason to break the page; the element keeps
        // its broken state and the rest of the row renders.
      });
  };

  const scan = (root: ParentNode): void => {
    for (const image of root.querySelectorAll("img")) rewrite(image);
  };

  scan(document);
  new MutationObserver((records) => {
    for (const record of records) {
      if (record.type === "attributes" && record.target instanceof HTMLImageElement) {
        rewrite(record.target);
        continue;
      }
      for (const node of record.addedNodes) {
        if (node instanceof HTMLImageElement) rewrite(node);
        else if (node instanceof Element) scan(node);
      }
    }
  }).observe(document.body, {
    subtree: true,
    childList: true,
    attributes: true,
    attributeFilter: ["src"],
  });
}
