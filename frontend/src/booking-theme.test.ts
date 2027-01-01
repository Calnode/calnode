import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { cdp } from 'vitest/browser';
import embed from '../../internal/handler/embed.js?raw';
import bookingCss from '../../internal/handler/templates/booking.css?raw';

// The booking colours are custom properties (docs/ARCHITECTURE.md §15). These run the
// real widget against the real booking.css in Chromium and read COMPUTED colours: with
// nothing set they must be today's values, and one host rule on `calnode-booking` must
// reach into the shadow root. The Go guard (TestBookingColoursUseCustomProperties)
// proves no colour bypasses a property; this proves the properties actually apply.

type Widget = HTMLElement & {
	confirmView(slot: { start: string }): HTMLElement;
	formView(slot: { start: string }): HTMLElement;
};

// One fixed "today" for every test (only Date is faked, timers stay real), so a run
// across midnight cannot put the free slot on a different day than the calendar.
const today = new Date(2030, 0, 15, 9, 0, 0);
const noon = new Date(2030, 0, 15, 12, 0, 0);

let fetchMock: ReturnType<typeof vi.spyOn>;
const cleanup: Element[] = [];
// Extra fields for the /public answer, e.g. an account's chosen accent.
let publicExtra: Record<string, string> = {};

beforeEach(() => {
	vi.useFakeTimers({ toFake: ['Date'] });
	vi.setSystemTime(today);
	Function(embed)();
	// The widget's three requests, answered with one free slot today so a day renders as
	// available. Nothing reaches a server.
	fetchMock = vi.spyOn(window, 'fetch').mockImplementation(async (input) => {
		const url = String(input);
		const body = url.includes('/public')
			? { name: 'Intro call', duration_minutes: 30, locale: 'en', i18n: {}, ...publicExtra }
			: url.includes('/questions')
				? { items: [] }
				: { slots: [{ start: noon.toISOString() }] };
		return new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
	});
});

afterEach(async () => {
	vi.useRealTimers();
	fetchMock.mockRestore();
	cleanup.splice(0).forEach((e) => e.remove());
	publicExtra = {};
	await colourScheme('');
});

// Emulates the visitor's prefers-color-scheme ('' restores the browser's own, light in
// headless Chromium) through the DevTools protocol, for theme="auto".
async function colourScheme(value: '' | 'light' | 'dark') {
	await cdp().send('Emulation.setEmulatedMedia', {
		features: [{ name: 'prefers-color-scheme', value }]
	});
}

// booking.css normally arrives through a <link> to the instance; swap in the same file
// inline so the test needs no server. test-setup.ts turns transitions off for the page,
// but its rule cannot reach a shadow root, so it is repeated here: the day cells fade
// their background, and a colour read mid-transition is still the old one.
function inlineBookingCss(root: ShadowRoot) {
	const style = document.createElement('style');
	style.textContent = bookingCss + '*,*::before,*::after{transition:none!important}';
	root.querySelector('link[rel=stylesheet]')!.replaceWith(style);
}

async function mountWidget(theme?: string) {
	const widget = document.createElement('calnode-booking') as Widget;
	widget.setAttribute('slug', 'demo');
	if (theme) widget.setAttribute('theme', theme);
	document.body.append(widget);
	cleanup.push(widget);
	const root = widget.shadowRoot!;
	inlineBookingCss(root);
	await vi.waitFor(() => expect(root.querySelector('.card .cd.available')).not.toBeNull());
	// The confirmation, for the check mark (an SVG that strokes in currentColor).
	root.querySelector('.wrap')!.append(widget.confirmView({ start: noon.toISOString() }));
	// A booked slot and a form error, styled by the same shared rules the widget uses for
	// them; rendering either for real needs a day click and a failed booking.
	const probe = document.createElement('div');
	probe.innerHTML = '<button class="slot-btn taken">10:00</button><p class="form-error">x</p>';
	root.querySelector('.wrap')!.append(probe);
	// The real booking form (name/email inputs), plus the assistant input, a checkbox in a
	// field, and unstyled controls of each kind: those show the browser's own default,
	// which is what the styled ones rendered on main, where they set no background.
	root.querySelector('.wrap')!.append(widget.formView({ start: noon.toISOString() }));
	const controls = document.createElement('div');
	controls.innerHTML =
		'<input class="asst-input"><div class="field"><textarea></textarea><input type="checkbox"></div>' +
		'<div class="ua"><input type="text"><textarea></textarea><input type="checkbox"></div>';
	root.querySelector('.wrap')!.append(controls);
	return { widget, root };
}

function hostRule(css: string) {
	const style = document.createElement('style');
	style.textContent = css;
	document.head.append(style);
	cleanup.push(style);
}

function colours(widget: Widget, root: ShadowRoot) {
	const cs = (sel: string) => getComputedStyle(root.querySelector(sel)!);
	return {
		hostText: getComputedStyle(widget).color, // embed.js :host
		card: cs('.card').backgroundColor, // booking.css
		monthLabel: cs('.month-label').color,
		weekday: cs('.ch').color,
		availableDay: cs('.cd.available').backgroundColor,
		infoDivider: cs('.info').borderBottomColor, // embed.js container-query layer
		powered: cs('.powered').color, // embed.js
		poweredLink: cs('.powered a').color,
		checkBg: cs('.confirm-icon').backgroundColor,
		checkStroke: cs('.confirm-icon polyline').stroke,
		takenSlot: cs('.slot-btn.taken').backgroundColor, // --booking-surface
		formError: cs('.form-error').color, // --booking-danger
		nameInput: cs('form .field input[autocomplete=name]').backgroundColor,
		asstInput: cs('.asst-input').backgroundColor
	};
}

// Today's values, from booking.css and embed.js before the properties existed.
const DEFAULTS = {
	hostText: 'rgb(17, 24, 39)',
	card: 'rgb(255, 255, 255)',
	monthLabel: 'rgb(17, 24, 39)',
	weekday: 'rgb(156, 163, 175)',
	availableDay: 'rgb(243, 244, 246)',
	infoDivider: 'rgb(229, 231, 235)',
	powered: 'rgb(156, 163, 175)',
	poweredLink: 'rgb(107, 114, 128)',
	checkBg: 'rgb(220, 252, 231)',
	checkStroke: 'rgb(22, 163, 74)',
	takenSlot: 'rgb(249, 250, 251)',
	formError: 'rgb(220, 38, 38)',
	nameInput: 'rgb(255, 255, 255)', // the browser's Field colour, see the next test
	asstInput: 'rgb(255, 255, 255)'
};

it('renders today’s colours when no --booking-* property is set', async () => {
	const { widget, root } = await mountWidget();
	expect(colours(widget, root)).toEqual(DEFAULTS);
});

it('leaves text fields on the browser’s own background when --booking-bg is unset', async () => {
	const { root } = await mountWidget();
	const bg = (sel: string) => getComputedStyle(root.querySelector(sel)!).backgroundColor;
	const uaInput = bg('.ua input[type=text]');
	expect(bg('form .field input[autocomplete=name]')).toBe(uaInput);
	expect(bg('form .field input[autocomplete=email]')).toBe(uaInput);
	expect(bg('.asst-input')).toBe(uaInput);
	expect(bg('.field textarea')).toBe(bg('.ua textarea'));
	expect(bg('.field input[type=checkbox]')).toBe(bg('.ua input[type=checkbox]'));
});

it('takes its colours from one host rule on calnode-booking', async () => {
	const { widget, root } = await mountWidget();
	hostRule(`calnode-booking {
		--booking-bg: #0b1220; --booking-text: #f9fafb; --booking-text-muted: #9ca3af;
		--booking-text-subtle: #6b7280; --booking-surface-muted: #1f2937; --booking-border: #374151;
		--booking-success: #4ade80; --booking-success-bg: #14532d;
		--booking-surface: #111a2e; --booking-danger: #f87171;
	}`);
	expect(colours(widget, root)).toEqual({
		hostText: 'rgb(249, 250, 251)',
		card: 'rgb(11, 18, 32)',
		monthLabel: 'rgb(249, 250, 251)',
		weekday: 'rgb(107, 114, 128)',
		availableDay: 'rgb(31, 41, 55)',
		infoDivider: 'rgb(55, 65, 81)',
		powered: 'rgb(107, 114, 128)',
		poweredLink: 'rgb(156, 163, 175)',
		checkBg: 'rgb(20, 83, 45)',
		checkStroke: 'rgb(74, 222, 128)',
		takenSlot: 'rgb(17, 26, 46)',
		formError: 'rgb(248, 113, 113)',
		nameInput: 'rgb(11, 18, 32)',
		asstInput: 'rgb(11, 18, 32)'
	});
});

it('themes the popup chrome from :root and keeps its colours by default', async () => {
	const before = new Set(document.body.children);
	(window as unknown as { Calnode: { openPopup(slug: string): void } }).Calnode.openPopup('demo');
	const host = [...document.body.children].find((e) => !before.has(e))!;
	cleanup.push(host);
	const cs = (sel: string) => getComputedStyle(host.shadowRoot!.querySelector(sel)!);
	expect(cs('.ovl').backgroundColor).toBe('rgba(15, 23, 42, 0.55)');
	expect(cs('.x').backgroundColor).toBe('rgb(255, 255, 255)');
	expect(cs('.x').color).toBe('rgb(51, 65, 85)');
	hostRule(':root { --booking-overlay: rgba(0, 0, 0, 0.8); --booking-bg: #111827; --booking-text: #f9fafb; }');
	expect(cs('.ovl').backgroundColor).toBe('rgba(0, 0, 0, 0.8)');
	expect(cs('.x').backgroundColor).toBe('rgb(17, 24, 39)');
	expect(cs('.x').color).toBe('rgb(249, 250, 251)');
});

it('themes a popup from a host rule on its trigger', async () => {
	hostRule(`[data-calnode-popup] {
		--booking-overlay: rgba(0, 0, 0, 0.8); --booking-bg: #111827; --booking-text: #f9fafb;
	}`);
	const button = document.createElement('button');
	button.setAttribute('data-calnode-popup', 'demo');
	document.body.append(button);
	cleanup.push(button);
	(window as unknown as { Calnode: { wirePopups(): void } }).Calnode.wirePopups();
	const before = new Set(document.body.children);
	button.click();
	const host = [...document.body.children].find((e) => !before.has(e))!;
	cleanup.push(host);
	const sr = host.shadowRoot!;
	const cs = (sel: string) => getComputedStyle(sr.querySelector(sel)!);
	expect(cs('.ovl').backgroundColor).toBe('rgba(0, 0, 0, 0.8)');
	expect(cs('.x').backgroundColor).toBe('rgb(17, 24, 39)');
	expect(cs('.x').color).toBe('rgb(249, 250, 251)');
	// The popup's widget inherits the same values (its :host text colour).
	expect(cs('calnode-booking').color).toBe('rgb(249, 250, 251)');
});

// ── Built-in dark palette: theme="dark" | "auto" (docs/ARCHITECTURE.md §15) ──

// booking.css's dark palette, as computed colours.
const DARK = {
	hostText: 'rgb(249, 250, 251)',
	card: 'rgb(17, 24, 39)',
	monthLabel: 'rgb(249, 250, 251)',
	weekday: 'rgb(139, 147, 161)',
	availableDay: 'rgb(31, 41, 55)',
	infoDivider: 'rgb(75, 85, 99)',
	powered: 'rgb(139, 147, 161)',
	poweredLink: 'rgb(180, 187, 198)',
	checkBg: 'rgb(5, 46, 22)',
	checkStroke: 'rgb(74, 222, 128)',
	takenSlot: 'rgb(31, 41, 55)',
	formError: 'rgb(248, 113, 113)',
	nameInput: 'rgb(17, 24, 39)',
	asstInput: 'rgb(17, 24, 39)'
};

// The primary button paints the accent: the default account accent, or the theme's.
const primary = (root: ShadowRoot) => getComputedStyle(root.querySelector('form .btn-primary')!).backgroundColor;
const scheme = (widget: Element) => getComputedStyle(widget).colorScheme;

it('renders the built-in dark palette with theme="dark"', async () => {
	const { widget, root } = await mountWidget('dark');
	expect(colours(widget, root)).toEqual(DARK);
	expect(scheme(widget)).toBe('dark');
	// The default accent (#111827) would vanish on the dark card, so the theme's applies.
	expect(primary(root)).toBe('rgb(249, 250, 251)');
	expect(widget.style.getPropertyValue('--booking-accent')).toBe('');
});

// WCAG 2.x relative luminance and contrast ratio, from computed rgb() strings.
function rgb(c: string) {
	const m = c.match(/rgba?\(([^)]+)\)/);
	if (!m) throw new Error('not an rgb colour: ' + c);
	const [r, g, b, a = 1] = m[1].split(/[,\s/]+/).filter(Boolean).map(Number);
	return { r, g, b, a };
}
function luminance(c: string) {
	const { r, g, b } = rgb(c);
	const lin = (v: number) => ((v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
	return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}
function contrast(a: string, b: string) {
	const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
	return (hi + 0.05) / (lo + 0.05);
}
// The background an element's text actually sits on: its own, else the nearest opaque
// one up the tree, crossing out of the shadow root.
function backdrop(el: Element): string {
	for (let n: Element | null = el; n; ) {
		const bg = getComputedStyle(n).backgroundColor;
		if (rgb(bg).a === 1) return bg;
		n = n.parentElement ?? ((n.getRootNode() as ShadowRoot).host || null);
	}
	throw new Error('no opaque background behind ' + el.className);
}

it('theme="dark" meets WCAG AA contrast on the computed colours', async () => {
	const { root } = await mountWidget('dark');
	// mountWidget puts the extra views next to the card; move them onto it, where they
	// render for real, and add the state elements a real flow would need a server for.
	const pane = root.querySelector('.card .right-col')!;
	for (const view of [...root.querySelector('.wrap')!.children]) {
		if (!view.matches('.card, .powered')) pane.append(view);
	}
	const probe = document.createElement('div');
	probe.className = 'probe';
	probe.innerHTML =
		'<p class="host-name">Alex</p><p class="hint">x</p><p class="form-error">x</p>' +
		'<button class="asst-link">x</button><div class="asst-msg ok">x</div>';
	pane.append(probe);
	const text: Record<string, string> = {
		'.month-label': 'text',
		'.event-name': 'text',
		'.cd.available': 'text on an available day',
		'form .field input[autocomplete=name]': 'input text',
		'form .btn-primary': 'accent text on the accent',
		'.probe .host-name': 'text-muted',
		'.meta li': 'text-muted',
		'form .field label': 'text-muted',
		'.confirm-view .sub': 'text-muted',
		'.ch': 'text-subtle (weekday header)',
		'.probe .hint': 'text-subtle (hint)',
		'.probe .form-error': 'danger',
		'.probe .asst-link': 'info on info-bg',
		'.probe .asst-msg.ok': 'success on success-bg'
	};
	for (const [sel, what] of Object.entries(text)) {
		const el = root.querySelector(sel);
		expect(el, sel).not.toBeNull();
		const ratio = contrast(getComputedStyle(el!).color, backdrop(el!));
		expect(ratio, `${sel} (${what}) = ${ratio.toFixed(2)}:1`).toBeGreaterThanOrEqual(4.5);
	}
	// Graphical objects need 3:1 (WCAG 1.4.11): the confirmation check on its disc.
	const icon = root.querySelector('.confirm-icon')!;
	expect(contrast(getComputedStyle(root.querySelector('.confirm-icon polyline')!).stroke, backdrop(icon))).toBeGreaterThanOrEqual(3);
});

it('ignores the visitor’s colour scheme without a theme attribute', async () => {
	await colourScheme('dark');
	const { widget, root } = await mountWidget();
	expect(colours(widget, root)).toEqual(DEFAULTS);
	expect(scheme(widget)).toBe('normal');
	expect(primary(root)).toBe('rgb(17, 24, 39)');
});

it('theme="light" looks exactly like no attribute', async () => {
	await colourScheme('dark');
	const { widget, root } = await mountWidget('light');
	expect(colours(widget, root)).toEqual(DEFAULTS);
	expect(scheme(widget)).toBe('normal');
	expect(primary(root)).toBe('rgb(17, 24, 39)');
});

it('theme="auto" follows prefers-color-scheme', async () => {
	await colourScheme('light');
	const { widget, root } = await mountWidget('auto');
	expect(colours(widget, root)).toEqual(DEFAULTS);
	expect(primary(root)).toBe('rgb(17, 24, 39)');
	await colourScheme('dark');
	expect(colours(widget, root)).toEqual(DARK);
	expect(scheme(widget)).toBe('dark');
	expect(primary(root)).toBe('rgb(249, 250, 251)');
});

it('lets a host rule win over theme="auto"', async () => {
	await colourScheme('dark');
	const { widget, root } = await mountWidget('auto');
	hostRule(`calnode-booking {
		--booking-bg: #0b1220; --booking-text: #fefce8; --booking-danger: #fb7185;
		--booking-accent: #fde047; color-scheme: light;
	}`);
	// What the rule sets wins; everything else stays on the dark palette.
	expect(colours(widget, root)).toEqual({
		...DARK,
		hostText: 'rgb(254, 252, 232)',
		card: 'rgb(11, 18, 32)',
		monthLabel: 'rgb(254, 252, 232)',
		formError: 'rgb(251, 113, 133)',
		nameInput: 'rgb(11, 18, 32)',
		asstInput: 'rgb(11, 18, 32)'
	});
	expect(primary(root)).toBe('rgb(253, 224, 71)');
	expect(scheme(widget)).toBe('light');
});

it('keeps an account’s chosen accent under theme="dark"', async () => {
	publicExtra = { booking_accent: '#60a5fa', booking_accent_foreground: '#000000' };
	const { root } = await mountWidget('dark');
	expect(primary(root)).toBe('rgb(96, 165, 250)');
	expect(getComputedStyle(root.querySelector('form .btn-primary')!).color).toBe('rgb(0, 0, 0)');
});

it('follows the theme attribute when the page changes it', async () => {
	const { widget, root } = await mountWidget();
	expect(primary(root)).toBe('rgb(17, 24, 39)');
	widget.setAttribute('theme', 'dark');
	expect(colours(widget, root)).toEqual(DARK);
	expect(primary(root)).toBe('rgb(249, 250, 251)');
	widget.removeAttribute('theme');
	expect(colours(widget, root)).toEqual(DEFAULTS);
	expect(primary(root)).toBe('rgb(17, 24, 39)');
});

// Opens a themed popup from a real trigger and inlines booking.css into both shadow roots
// (the popup chrome's and its widget's), as mountWidget does for the inline widget.
async function openThemedPopup(theme: string, rule?: string) {
	if (rule) hostRule(rule);
	const button = document.createElement('button');
	button.setAttribute('data-calnode-popup', 'demo');
	button.setAttribute('data-calnode-theme', theme);
	document.body.append(button);
	cleanup.push(button);
	(window as unknown as { Calnode: { wirePopups(): void } }).Calnode.wirePopups();
	const before = new Set(document.body.children);
	button.click();
	const host = [...document.body.children].find((e) => !before.has(e))!;
	cleanup.push(host);
	const sr = host.shadowRoot!;
	inlineBookingCss(sr);
	const widget = sr.querySelector('calnode-booking') as Widget;
	inlineBookingCss(widget.shadowRoot!);
	await vi.waitFor(() => expect(widget.shadowRoot!.querySelector('.card .cd.available')).not.toBeNull());
	const cs = (sel: string) => getComputedStyle(sr.querySelector(sel)!);
	return { sr, widget, cs, card: () => getComputedStyle(widget.shadowRoot!.querySelector('.card')!).backgroundColor };
}

it('themes a popup and its chrome from data-calnode-theme', async () => {
	const { widget, cs, card } = await openThemedPopup('dark');
	expect(card()).toBe('rgb(17, 24, 39)');
	expect(cs('.x').backgroundColor).toBe('rgb(17, 24, 39)');
	expect(cs('.x').color).toBe('rgb(249, 250, 251)');
	expect(cs('.ovl').backgroundColor).toBe('rgba(0, 0, 0, 0.7)');
	expect(widget.getAttribute('theme')).toBe('dark');
	expect(scheme(widget)).toBe('dark');
});

it('lets a trigger rule win over a themed popup', async () => {
	const { cs, card } = await openThemedPopup('auto', '[data-calnode-popup] { --booking-bg: #0b1220; --booking-overlay: rgba(1, 2, 3, 0.5); }');
	await colourScheme('dark');
	expect(card()).toBe('rgb(11, 18, 32)');
	expect(cs('.x').backgroundColor).toBe('rgb(11, 18, 32)');
	expect(cs('.ovl').backgroundColor).toBe('rgba(1, 2, 3, 0.5)');
	expect(cs('.x').color).toBe('rgb(249, 250, 251)'); // not set by the rule: the palette's
});

it('takes color-scheme from a trigger rule into a themed popup', async () => {
	await colourScheme('dark');
	const { widget, sr, card } = await openThemedPopup('auto', `[data-calnode-popup] {
		--booking-bg: #ffffff; --booking-text: #111827; color-scheme: light;
	}`);
	expect(card()).toBe('rgb(255, 255, 255)');
	expect(scheme(widget)).toBe('light');
	expect(getComputedStyle(sr.host).colorScheme).toBe('light');
});

it('leaves a themed popup on the palette’s color-scheme without a trigger rule', async () => {
	await colourScheme('dark');
	const { widget, sr } = await openThemedPopup('auto');
	expect(scheme(widget)).toBe('dark');
	expect((sr.host as HTMLElement).style.colorScheme).toBe('');
	expect(widget.style.colorScheme).toBe('');
});

// The booking, manage and directory pages: ?theme= renders data-calnode-theme on <html>,
// and booking.css applies the palette from there. The operator's Head HTML comes BEFORE
// booking.css on those pages, and its :root rule must still win.
it('themes a page from data-calnode-theme and lets Head HTML win', async () => {
	const html = document.documentElement;
	const head = document.createElement('style');
	head.textContent = ':root { --booking-text: #fefce8; }';
	const sheet = document.createElement('style');
	sheet.textContent = bookingCss;
	document.head.append(head, sheet);
	const card = document.createElement('div');
	card.className = 'card';
	card.innerHTML = '<span class="month-label">x</span>';
	document.body.append(card);
	cleanup.push(head, sheet, card);
	try {
		const cs = (el: Element) => getComputedStyle(el);
		expect(cs(card).backgroundColor).toBe('rgb(255, 255, 255)');
		html.setAttribute('data-calnode-theme', 'dark');
		expect(cs(card).backgroundColor).toBe('rgb(17, 24, 39)');
		expect(cs(html).colorScheme).toBe('dark');
		expect(cs(card.firstElementChild!).color).toBe('rgb(254, 252, 232)');
		html.setAttribute('data-calnode-theme', 'auto');
		await colourScheme('light');
		expect(cs(card).backgroundColor).toBe('rgb(255, 255, 255)');
		await colourScheme('dark');
		expect(cs(card).backgroundColor).toBe('rgb(17, 24, 39)');
	} finally {
		html.removeAttribute('data-calnode-theme');
	}
});
