import { afterEach, beforeEach, expect, it, vi } from 'vitest';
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

beforeEach(() => {
	vi.useFakeTimers({ toFake: ['Date'] });
	vi.setSystemTime(today);
	Function(embed)();
	// The widget's three requests, answered with one free slot today so a day renders as
	// available. Nothing reaches a server.
	fetchMock = vi.spyOn(window, 'fetch').mockImplementation(async (input) => {
		const url = String(input);
		const body = url.includes('/public')
			? { name: 'Intro call', duration_minutes: 30, locale: 'en', i18n: {} }
			: url.includes('/questions')
				? { items: [] }
				: { slots: [{ start: noon.toISOString() }] };
		return new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
	});
});

afterEach(() => {
	vi.useRealTimers();
	fetchMock.mockRestore();
	cleanup.splice(0).forEach((e) => e.remove());
});

// booking.css normally arrives through a <link> to the instance; swap in the same file
// inline so the test needs no server. test-setup.ts turns transitions off for the page,
// but its rule cannot reach a shadow root, so it is repeated here: the day cells fade
// their background, and a colour read mid-transition is still the old one.
function inlineBookingCss(root: ShadowRoot) {
	const style = document.createElement('style');
	style.textContent = bookingCss + '*,*::before,*::after{transition:none!important}';
	root.querySelector('link[rel=stylesheet]')!.replaceWith(style);
}

async function mountWidget() {
	const widget = document.createElement('calnode-booking') as Widget;
	widget.setAttribute('slug', 'demo');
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
