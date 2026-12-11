import { localeReady } from '$lib/i18n';

export const ssr = false;
export const prerender = false;

// Hold the first render until the stored/browser locale's catalogue is loaded.
export const load = async () => {
	await localeReady;
};
