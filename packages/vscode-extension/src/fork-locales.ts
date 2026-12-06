import type { LocaleResources, SupportedLocale } from "@multica/core/i18n";

/**
 * One locale's resources, loaded on demand (M-761).
 *
 * `RESOURCES` in `@multica/views/locales` bundles all nine languages (~5 MB
 * rendered): every webview parsed every translation before first paint. The
 * providers only ever receive `{ [locale]: RESOURCES[locale] }`, so load the
 * active language alone and fall back to English while it resolves.
 */

const loaders: Record<SupportedLocale, () => Promise<{ default: LocaleResources }>> = {
  en: () => import("@multica/views/locales/en"),
  "zh-Hans": () => import("@multica/views/locales/zh-Hans"),
  "zh-Hant": () => import("@multica/views/locales/zh-Hant"),
  ko: () => import("@multica/views/locales/ko"),
  ja: () => import("@multica/views/locales/ja"),
  ru: () => import("@multica/views/locales/ru"),
  fr: () => import("@multica/views/locales/fr"),
  es: () => import("@multica/views/locales/es"),
  "pt-BR": () => import("@multica/views/locales/pt-BR"),
};

const cache = new Map<SupportedLocale, Promise<LocaleResources>>();

/** The active language's namespaces; English fills in while it resolves. */
export function loadLocaleResources(locale: SupportedLocale): Promise<LocaleResources> {
  let pending = cache.get(locale);
  if (pending === undefined) {
    pending = loaders[locale]().then((module) => module.default);
    cache.set(locale, pending);
  }
  return pending;
}
