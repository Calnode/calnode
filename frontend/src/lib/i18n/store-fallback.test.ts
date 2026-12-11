import { get } from 'svelte/store';
import { describe, expect, test, vi } from 'vitest';
import en from './en.json';
import { STORAGE_KEY, loadCatalog, locale, setLocale, tr } from './index';

// The French catalogue fails to load (offline, or a stale deploy that no longer has the
// chunk). A factory that throws outright breaks Vitest's mocker, so the module resolves
// and reading its default export throws instead; `loadCatalog` sees the same rejection.
// Separate file so the failing mock cannot touch the other store tests.
vi.mock('./fr.json', () => ({
	get default(): never {
		throw new Error('chunk failed to load');
	}
}));

describe('catalogue load failure', () => {
	test('loadCatalog reports the failure instead of throwing', async () => {
		expect(await loadCatalog('fr')).toBe(false);
	});

	test('the locale still applies and every string falls back to English', async () => {
		await setLocale('fr');
		expect(get(locale)).toBe('fr');
		expect(tr('layout.nav.settings')).toBe(en.layout.nav.settings);
		// <html lang> reports what is on screen; the preference is kept for the next load.
		expect(document.documentElement.lang).toBe('en');
		expect(localStorage.getItem(STORAGE_KEY)).toBe('fr');
	});
});
