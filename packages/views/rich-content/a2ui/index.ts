/**
 * Trusted A2UI read-only surface (M-883, Slice 2).
 *
 * `A2uiBlock` renders a settled ```a2ui fence through the v1 trusted
 * catalog. `@a2ui/*` stays out of the static graph: it loads through an
 * effect-driven `import()` on first use.
 */
export { A2uiBlock } from "./a2ui-block";
export { trustedA2uiCatalog } from "./catalog";
export {
  A2UI_PROTOCOL_VERSION,
  TRUSTED_A2UI_CATALOG_ID,
  TRUSTED_A2UI_COMPONENTS,
  isTrustedA2uiComponent,
  normalizeA2uiMessages,
  validateA2uiPayload,
  type A2uiEnvelopeDiagnosis,
  type TrustedA2uiComponentName,
  type ValidatedA2uiPayload,
} from "./schema";
export {
  A2UI_BLOCK_DEFAULT_RESERVED_PX,
  reservedA2uiBlockHeightPx,
} from "./reserved";
