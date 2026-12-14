import { expect, it, vi } from 'vitest';
import embed from '../../internal/handler/embed.js?raw';
import strings from '../../internal/i18n/locales/en.json';

it('validates attendee fields before posting the booking', async () => {
	// Run the actual widget script, but mount just the form so no availability
	// or booking endpoint is contacted.
	Function(embed)();
	const widget = document.createElement('calnode-booking');
	Object.assign(widget, { state: { view: 'form' }, slug: 'demo', locale: 'en', i18n: strings, questions: [], info: {} });
	const view = widget.formView({ start: '2030-01-02T12:00:00Z' });
	document.body.append(view);
	const post = vi.spyOn(window, 'fetch').mockResolvedValue(new Response('{}', { status: 409 }));
	try {
		const form = view.querySelector('form');
		const name = form.querySelector('[autocomplete=name]');
		const email = form.querySelector('[autocomplete=email]');
		const submit = form.querySelector('[type=submit]');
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
		expect(form.querySelector('[role=alert]').textContent).toBe(strings.required_fields_error);
		expect(post).not.toHaveBeenCalled();
		name.value = 'Guest';
		submit.click();
		expect(post).toHaveBeenCalledTimes(1);
		await vi.waitFor(() => expect(form.querySelector('[role=alert]').textContent).toBe(strings.slot_taken_error));
	} finally {
		post.mockRestore();
		view.remove();
	}
});
