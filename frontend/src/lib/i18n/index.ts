// Lightweight admin-UI i18n. Catalog lookup lives in `catalog.ts` so tests
// can run without Svelte stores. This module owns the reactive locale store
// and the `$t` / `tr` helpers used by the admin SPA.

import { derived, get, writable } from 'svelte/store';
import {
	type AdminLocale,
	STORAGE_KEY,
	loadCatalog,
	resolveInitialLocale,
	translate,
	translatePlural,
	translatePluralPair,
	weekdayName as weekdayNameFromCatalog
} from './catalog';

export {
	ADMIN_LOCALES,
	type AdminLocale,
	STORAGE_KEY,
	isAdminLocale,
	matchAdminLocale,
	loadCatalog,
	resolveInitialLocale,
	pluralForm,
	translate,
	translatePlural,
	translatePluralPair,
	splitLinked
} from './catalog';

function readStoredLocale(): string | null {
	try {
		return localStorage.getItem(STORAGE_KEY);
	} catch {
		return null;
	}
}

function browserLanguages(): readonly string[] {
	if (typeof navigator === 'undefined') return [];
	if (navigator.languages?.length) return navigator.languages;
	return navigator.language ? [navigator.language] : [];
}

function applyDocumentLang(code: AdminLocale) {
	if (typeof document !== 'undefined') {
		document.documentElement.lang = code;
	}
}

const initial = resolveInitialLocale(readStoredLocale(), browserLanguages());

// The store only ever holds a locale whose catalogue is already loaded (or
// failed to load, in which case `translate` serves English), so a switch is one
// atomic update and the UI never renders keys or the wrong language in between.
export const locale = writable<AdminLocale>('en');

// When the catalogue failed to load, the page renders English, so <html lang> says so; the
// store and the stored preference keep the operator's choice (the next load retries).
function apply(code: AdminLocale, loaded: boolean) {
	locale.set(code);
	applyDocumentLang(loaded ? code : 'en');
	try {
		localStorage.setItem(STORAGE_KEY, code);
	} catch {
		// Private mode / blocked storage — the in-memory store still works.
	}
}

/**
 * Resolves once the starting locale is applied. The root `+layout.ts` awaits it,
 * which holds the first render until the catalogue is in.
 */
export const localeReady: Promise<void> = loadCatalog(initial).then((ok) => apply(initial, ok));

let switchSeq = 0;

export async function setLocale(code: AdminLocale) {
	const mine = ++switchSeq;
	const ok = await loadCatalog(code);
	// A newer switch started while this one was loading: let it win.
	if (mine === switchSeq) apply(code, ok);
}

/** BCP-47 tag for Intl (`en`, `fr`). */
export function localeTag(code: AdminLocale = get(locale)): string {
	return code;
}

/** Reactive translator for templates: `{$t('nav.home')}`. */
export const t = derived(
	locale,
	($locale) =>
		(key: string, vars?: Record<string, string | number>) =>
			translate($locale, key, vars)
);

/** Non-reactive lookup for event handlers and toasts. */
export function tr(key: string, vars?: Record<string, string | number>): string {
	return translate(get(locale), key, vars);
}

/** Non-reactive plural lookup (`key.one` / `key.other`). */
export function trp(
	key: string,
	count: number,
	vars?: Record<string, string | number>
): string {
	return translatePlural(get(locale), key, count, vars);
}

/** Non-reactive two-count plural lookup (`key.one.other`, …). */
export function trp2(
	key: string,
	first: number,
	second: number,
	vars?: Record<string, string | number>
): string {
	return translatePluralPair(get(locale), key, first, second, vars);
}

export { WEEKDAY_KEYS } from './catalog';

export function weekdayName(dayIndex: number, translateFn: (key: string) => string = tr): string {
	return weekdayNameFromCatalog(dayIndex, translateFn);
}
