import { get } from 'svelte/store';
import { beforeAll, describe, expect, test } from 'vitest';
import de from './de.json';
import en from './en.json';
import { STORAGE_KEY, locale, localeReady, setLocale, tr } from './index';

// Browser mode: a real document and localStorage. Each test file gets a fresh module
// graph, so the lazily loaded catalogues start out unloaded here.
describe('admin locale store', () => {
	beforeAll(() => localeReady);

	test('starts in English without loading another catalogue', () => {
		expect(get(locale)).toBe('en');
		expect(tr('layout.nav.settings')).toBe(en.layout.nav.settings);
	});

	test('a switch changes the locale only once its catalogue is in', async () => {
		const pending = setLocale('de');
		// Still English, not raw keys and not half German, while the import runs.
		expect(get(locale)).toBe('en');
		expect(tr('layout.nav.settings')).toBe(en.layout.nav.settings);
		await pending;
		expect(get(locale)).toBe('de');
		expect(tr('layout.nav.settings')).toBe(de.layout.nav.settings);
		expect(document.documentElement.lang).toBe('de');
		expect(localStorage.getItem(STORAGE_KEY)).toBe('de');
	});

	test('the store stays reactive for subscribers', async () => {
		const seen: string[] = [];
		const stop = locale.subscribe((code) => seen.push(code));
		await setLocale('en');
		await setLocale('fr');
		stop();
		expect(seen).toEqual(['de', 'en', 'fr']);
	});

	test('when switches overlap, the last one wins', async () => {
		const slow = setLocale('de');
		const last = setLocale('en');
		await Promise.all([slow, last]);
		expect(get(locale)).toBe('en');
	});
});
