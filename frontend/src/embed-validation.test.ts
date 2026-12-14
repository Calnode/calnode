import { expect, it, vi } from 'vitest';
import embed from '../../internal/handler/embed.js?raw';
import strings from '../../internal/i18n/locales/es.json';

type BookingWidget = HTMLElement & { formView(slot: { start: string }): HTMLElement };

it('validates attendee fields before posting the booking', async () => {
	// Run the actual widget script, but mount just the form so no availability
	// or booking endpoint is contacted.
	Function(embed)();
	expect(navigator.language).toMatch(/^en\b/i);
	const widget = document.createElement('calnode-booking') as BookingWidget;
	Object.assign(widget, { state: { view: 'form' }, slug: 'demo', locale: 'es', i18n: strings, questions: [], info: {} });
	const view = widget.formView({ start: '2030-01-02T12:00:00Z' });
	document.body.append(view);
	const post = vi.spyOn(window, 'fetch').mockResolvedValue(new Response('{}', { status: 409 }));
	try {
		const form = view.querySelector('form')!;
		const name = form.querySelector<HTMLInputElement>('[autocomplete=name]')!;
		const email = form.querySelector<HTMLInputElement>('[autocomplete=email]')!;
		const submit = form.querySelector<HTMLButtonElement>('[type=submit]')!;
		const alert = form.querySelector('[role=alert]')!;
		submit.click();
		expect(name.validity.valueMissing).toBe(true);
		expect(post).not.toHaveBeenCalled();
		name.value = 'Guest';
		email.value = 'invalid';
		submit.click();
		expect(email.validity.typeMismatch).toBe(true);
		expect(post).not.toHaveBeenCalled();
		email.value = 'guest@example.org';
		name.value = '   ';
		submit.click();
		expect(alert.textContent).toBe(strings.required_fields_error);
		expect(post).not.toHaveBeenCalled();
		name.value = 'Guest';
		submit.click();
		expect(post).toHaveBeenCalledTimes(1);
		await vi.waitFor(() => expect(alert.textContent).toBe(strings.slot_taken_error));
		email.value = '';
		email.dispatchEvent(new Event('input', { bubbles: true }));
		expect(alert.textContent).toBe('');
		submit.click();
		expect(alert.textContent).toBe(strings.required_fields_error);
		expect(document.activeElement).toBe(email);
		expect(post).toHaveBeenCalledTimes(1);
	} finally {
		post.mockRestore();
		view.remove();
	}
});
