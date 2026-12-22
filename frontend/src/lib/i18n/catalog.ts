// Store-free catalog helpers. English is the source of truth; missing keys
// (and unknown locales) fall back to the English catalog, then to the key.
//
// English is bundled statically; every other catalogue is a dynamic import,
// fetched on first use (`loadCatalog`) so an English admin never downloads
// the others.
//
// Adding a locale: copy en.json to <code>.json, translate the values (keep
// every key and any {placeholders}), then register a loader in `loaders` and
// the display name in ADMIN_LOCALES. No other code change is required.
// Sentences that embed operator links use named {placeholders} rendered by
// LinkedText — never {@html} catalog content.
// Booking-page locales (internal/i18n/locales) are a separate system.

import en from './en.json' with { type: 'json' };

export const ADMIN_LOCALES = [
	{ code: 'en', name: 'English' },
	{ code: 'fr', name: 'Français' },
	{ code: 'de', name: 'Deutsch' },
	{ code: 'nl', name: 'Nederlands' }
] as const;

export type AdminLocale = (typeof ADMIN_LOCALES)[number]['code'];

export const STORAGE_KEY = 'calnode-admin-locale';

type Catalog = Record<string, unknown>;

// Catalogues loaded so far. `translate` reads from here, so a locale whose
// catalogue is not in yet (or failed to load) falls back to English per key.
const catalogs: Partial<Record<AdminLocale, Catalog>> = { en };

// Exported so the node:test copy of the suite can stub them: Node refuses a JSON import
// without an import attribute, and Vite's dev server refuses one with it.
export const loaders: Partial<Record<AdminLocale, () => Promise<{ default: Catalog }>>> = {
	fr: () => import('./fr.json'),
	de: () => import('./de.json'),
	nl: () => import('./nl.json')
};

/**
 * Make `code`'s catalogue available to `translate`. Resolves true when it is
 * loaded, false when the import failed (offline, stale deploy): the caller
 * carries on and `translate` serves English for every key.
 */
export async function loadCatalog(code: AdminLocale): Promise<boolean> {
	if (catalogs[code]) return true;
	const load = loaders[code];
	if (!load) return false;
	try {
		catalogs[code] = (await load()).default;
		return true;
	} catch {
		return false;
	}
}

const localeSet = new Set<string>(ADMIN_LOCALES.map((l) => l.code));

export function isAdminLocale(value: string | null | undefined): value is AdminLocale {
	return !!value && localeSet.has(value);
}

/** Map a BCP-47 tag onto a shipped admin locale (`fr-CA` → `fr`, `en-GB` → `en`). */
export function matchAdminLocale(tag: string): AdminLocale | null {
	const lower = tag.trim().toLowerCase();
	if (!lower) return null;
	const primary = lower.split('-')[0];
	if (isAdminLocale(primary)) return primary;
	return null;
}

export function resolveInitialLocale(
	stored: string | null = null,
	navigatorLanguages: readonly string[] = []
): AdminLocale {
	if (isAdminLocale(stored)) return stored;
	if (stored) {
		const fromStored = matchAdminLocale(stored);
		if (fromStored) return fromStored;
	}
	for (const tag of navigatorLanguages) {
		const hit = matchAdminLocale(tag);
		if (hit) return hit;
	}
	return 'en';
}

function lookup(catalog: Catalog, key: string): string | undefined {
	let cur: unknown = catalog;
	for (const part of key.split('.')) {
		if (cur && typeof cur === 'object' && part in (cur as object)) {
			cur = (cur as Record<string, unknown>)[part];
		} else {
			return undefined;
		}
	}
	return typeof cur === 'string' ? cur : undefined;
}

function interpolate(template: string, vars?: Record<string, string | number>): string {
	if (!vars) return template;
	return template.replace(/\{(\w+)\}/g, (match, name: string) =>
		Object.prototype.hasOwnProperty.call(vars, name) ? String(vars[name]) : match
	);
}

export type LinkedSegment = { type: 'text'; value: string } | { type: 'link'; name: string };

/**
 * Split a catalog string on named `{placeholders}` so a component can
 * render real `<a>` tags. Placeholders that are not in `names` stay as
 * literal `{name}` text — they are not treated as links.
 *
 * Catalog content is never interpreted as HTML. Callers pass href/text
 * out of band (see `linked-text.svelte`).
 */
export function splitLinked(template: string, names: readonly string[] = []): LinkedSegment[] {
	if (!template) return [];
	if (names.length === 0) return [{ type: 'text', value: template }];

	const allowed = new Set(names);
	const segments: LinkedSegment[] = [];
	let last = 0;
	for (const match of template.matchAll(/\{(\w+)\}/g)) {
		const name = match[1];
		if (!allowed.has(name)) continue;
		const idx = match.index ?? 0;
		if (idx > last) segments.push({ type: 'text', value: template.slice(last, idx) });
		segments.push({ type: 'link', name });
		last = idx + match[0].length;
	}
	if (last < template.length) segments.push({ type: 'text', value: template.slice(last) });
	return segments;
}

/** Collapse Intl.PluralRules to the two forms we ship (`one` / `other`). */
export function pluralForm(code: AdminLocale, count: number): 'one' | 'other' {
	return new Intl.PluralRules(code).select(count) === 'one' ? 'one' : 'other';
}

export function translate(
	code: AdminLocale,
	key: string,
	vars?: Record<string, string | number>
): string {
	const active = catalogs[code] ?? en;
	let hit: string | undefined;
	if (vars && typeof vars.count === 'number') {
		const form = pluralForm(code, vars.count);
		hit = lookup(active, `${key}.${form}`) ?? lookup(en, `${key}.${form}`);
	}
	hit ??= lookup(active, key) ?? lookup(en, key);
	// A plural object with no usable count still has an `.other` leaf.
	hit ??= lookup(active, `${key}.other`) ?? lookup(en, `${key}.other`);
	return interpolate(hit ?? key, vars);
}

/** Look up `key.one` / `key.other` from `count` via Intl.PluralRules. */
export function translatePlural(
	code: AdminLocale,
	key: string,
	count: number,
	vars?: Record<string, string | number>
): string {
	return translate(code, `${key}.${pluralForm(code, count)}`, { count, ...vars });
}

/** Two-count lookup: `key.<formA>.<formB>` (e.g. deleted + failed). */
export function translatePluralPair(
	code: AdminLocale,
	key: string,
	first: number,
	second: number,
	vars?: Record<string, string | number>
): string {
	const form = `${pluralForm(code, first)}.${pluralForm(code, second)}`;
	return translate(code, `${key}.${form}`, vars);
}

export const WEEKDAY_KEYS = [
	'sunday',
	'monday',
	'tuesday',
	'wednesday',
	'thursday',
	'friday',
	'saturday'
] as const;

export function weekdayName(dayIndex: number, translateFn: (key: string) => string): string {
	const key = WEEKDAY_KEYS[((dayIndex % 7) + 7) % 7];
	return translateFn(`availability.days.${key}`);
}
