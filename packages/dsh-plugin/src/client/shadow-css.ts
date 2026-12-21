/**
 * Rewrite a stylesheet written for the document so it works inside a shadow root.
 *
 * Selectors that address the document element (`:root`, `html`, `.dark`,
 * `.theme-light`, `.theme-dark`) are retargeted at the shadow host, which
 * carries those classes and the theme attributes. A selector left as `.dark`
 * would also match the island's inner `.dark` containers and re-declare the
 * default dark tokens there, over the installed theme's values on the host.
 *
 * Specificity matches the source sheet (`:where` keeps the host argument from
 * counting twice), so the cascade behaves as it does in the Multica web app.
 */

// LRU cache to avoid redundant CSS rewriting (M-1026: e2e timeout fix)
const cssCache = new Map<string, string>();
const MAX_CACHE_SIZE = 50;

export function shadowAppearanceCss(source: string): string {
  // Check cache first (LRU: refresh insertion order on hit)
  const cached = cssCache.get(source);
  if (cached !== undefined) {
    cssCache.delete(source);
    cssCache.set(source, cached);
    return cached;
  }

  // Cache miss - proceed with rewriting
  // Comments go first: their commas and quotes would read as selector syntax.
  const css = stripComments(source);
  let out = "";
  let start = 0;
  let depth = 0;
  let i = 0;
  while (i < css.length) {
    const char = css[i]!;
    if (char === '"' || char === "'") {
      i = stringEnd(css, i);
    } else if (char === "\\") {
      i += 2;
    } else {
      if (char === "(" || char === "[") depth += 1;
      else if (char === ")" || char === "]") depth -= 1;
      else if (depth <= 0 && (char === "{" || char === "}" || char === ";")) {
        const prelude = css.slice(start, i);
        out += (char === "{" ? rewritePrelude(prelude) : prelude) + char;
        start = i + 1;
        depth = 0;
      }
      i += 1;
    }
  }
  const result = out + css.slice(start);

  // Store in cache with LRU eviction
  if (cssCache.size >= MAX_CACHE_SIZE) {
    const firstKey = cssCache.keys().next().value;
    if (firstKey) cssCache.delete(firstKey);
  }
  cssCache.set(source, result);

  return result;
}

function stripComments(css: string): string {
  return css.replace(
    /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|\/\*[\s\S]*?\*\//g,
    (_match, quoted: string | undefined) => quoted ?? " ",
  );
}

/** The index just past the string that opens at `from`. */
function stringEnd(css: string, from: number): number {
  let i = from + 1;
  while (i < css.length && css[i] !== css[from]) i += css[i] === "\\" ? 2 : 1;
  return i + 1;
}

const LEADING_TRIVIA = /^\s*/;

function rewritePrelude(prelude: string): string {
  const trivia = LEADING_TRIVIA.exec(prelude)![0];
  // At-rule preludes (`@media`, `@supports`, `@layer`) are not selectors.
  if (prelude.startsWith("@", trivia.length)) return prelude;
  return splitSelectorList(prelude).map(rewriteSelector).join(",");
}

function splitSelectorList(list: string): string[] {
  const parts: string[] = [];
  let start = 0;
  let depth = 0;
  for (let i = 0; i < list.length; i += 1) {
    const char = list[i];
    if (char === "\\") i += 1;
    else if (char === '"' || char === "'") i = stringEnd(list, i) - 1;
    else if (char === "(" || char === "[") depth += 1;
    else if (char === ")" || char === "]") depth -= 1;
    else if (char === "," && depth === 0) {
      parts.push(list.slice(start, i));
      start = i + 1;
    }
  }
  parts.push(list.slice(start));
  return parts;
}

const HOST_COMPOUND = /^(:root|html|\.theme-light|\.theme-dark|\.dark)(?![\w\\-])/;
const DESCENDANT_COMBINATOR = /\s{2,}|[\s>+~]/;

function rewriteSelector(selector: string): string {
  const trivia = LEADING_TRIVIA.exec(selector)![0];
  const body = selector.slice(trivia.length);
  const match = HOST_COMPOUND.exec(body);
  if (match === null) return selector;

  const first = match[1]!;
  const end = compoundEnd(body, first.length);
  const rest = body.slice(first.length, end);
  const tail = body.slice(end);
  const isDocumentElement = first === ":root" || first === "html";

  // For .dark selectors, we need to generate both host and original versions
  // so inner .dark elements get dark tokens while the island wrapper doesn't
  // override the theme. Only .dark needs this dual treatment.
  // The bare .dark selector must exclude the three island wrapper classes
  // (.multica-island-surface, .multica-island-portals) to avoid overriding
  // inherited theme tokens.
  if (!isDocumentElement && first === ".dark") {
    const argument = `:where(${first})${rest}`;
    const host = argument === "" ? ":host" : `:host(${argument})`;

    // For non-descendant .dark selectors, emit:
    // 1. :host(:where(.dark)) for the host
    // 2. .dark:where(:not(.multica-island-surface, .multica-island-portals)) for inner elements
    if (!DESCENDANT_COMBINATOR.test(tail.replace(/^\s+/, ""))) {
      const excluded = ".dark" + rest + ":where(:not(.multica-island-surface, .multica-island-portals))";
      return trivia + host + tail + ",\n" + trivia + excluded + tail;
    }

    // For descendant .dark ... rules, leave unchanged to cover both dark-mode
    // wrappers and inner .dark nodes without duplicating selectors.
    return trivia + body;
  }

  // A descendant after a host compound means the selector targets a child of
  // that class, not the island's own wrapper. Keep it as-is so the cascade
  // applies to the inner element, not the host. Trim leading whitespace to
  // ignore formatting between comma-separated selectors.
  if (!isDocumentElement && tail.length > 0 && DESCENDANT_COMBINATOR.test(tail.replace(/^\s+/, ""))) {
    return trivia + body;
  }

  const argument = isDocumentElement ? rest : `:where(${first})${rest}`;
  const host = argument === "" ? ":host" : `:host(${argument})`;
  return trivia + host + tail;
}

/** Where the compound selector starting the string ends (before any pseudo-element). */
function compoundEnd(selector: string, from: number): number {
  let i = from;
  let depth = 0;
  while (i < selector.length) {
    const char = selector[i]!;
    if (char === "\\") {
      i += 2;
      continue;
    }
    if (char === '"' || char === "'") {
      i = stringEnd(selector, i);
      continue;
    }
    if (depth === 0) {
      if (/[\s>+~{]/.test(char)) break;
      if (char === ":" && selector[i + 1] === ":") break;
    }
    if (char === "(" || char === "[") depth += 1;
    else if (char === ")" || char === "]") depth -= 1;
    i += 1;
  }
  return i;
}
