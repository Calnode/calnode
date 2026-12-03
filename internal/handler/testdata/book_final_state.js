// Runs book.html's page script against a minimal fake DOM and checks that a confirmed
// booking is a final state (#268): a second submit sends nothing, and the calendar,
// slots and timezone stop responding. Driven by TestBookPage_confirmationIsFinal, which
// renders the real template and passes the extracted script.
//
// Usage: node book_final_state.js <page-script.js> <booking-logic.js> <scenario>
//   scenario "submit": book a slot through the form, then try again.
//   scenario "paid":   land on ?paid=1 (return from Stripe Checkout), then try to book.
'use strict';
const fs = require('fs');
const vm = require('vm');
const assert = require('assert');

const [pagePath, logicPath, scenario] = process.argv.slice(2);
const pageJS = fs.readFileSync(pagePath, 'utf8');
const BookingLogic = require(logicPath);

// ── Fake DOM: just enough surface for the page script ──────────────────────────
const HIDDEN_AT_LOAD = new Set(['slots-view', 'form-view', 'confirm-view', 'notice-hint']);

function makeEl(id) {
  const listeners = {};
  const classes = new Set(HIDDEN_AT_LOAD.has(id) ? ['hidden'] : []);
  const el = {
    id, dataset: {}, style: {}, value: '', disabled: false, textContent: '', innerHTML: '',
    href: '', options: [], selectedIndex: 0, offsetWidth: 0, scrollHeight: 0, clientHeight: 0,
    classList: {
      add: (...c) => c.forEach(x => classes.add(x)),
      remove: (...c) => c.forEach(x => classes.delete(x)),
      toggle: (c, force) => {
        const on = force === undefined ? !classes.has(c) : !!force;
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
      contains: c => classes.has(c),
    },
    addEventListener: (type, fn) => { (listeners[type] = listeners[type] || []).push(fn); },
    appendChild: () => {}, insertAdjacentHTML: () => {}, focus: () => {},
    querySelector: () => null, querySelectorAll: () => [],
    // fire runs every listener for type and waits for async ones to settle.
    fire: async (type, ev) => { for (const fn of listeners[type] || []) await fn(ev); },
  };
  return el;
}

const els = {};
const $ = id => (els[id] = els[id] || makeEl(id));

// The booking form: named inputs, as the page reads them (form.name.value etc.).
const form = $('booking-form');
form.name = { value: '' };
form.email = { value: '' };
form.hp_extra = { value: '' };
form.elements = {};
form.reset = () => { form.name.value = ''; form.email.value = ''; };

const card = makeEl('card');
const document = {
  getElementById: $,
  querySelector: sel => (sel === '.card' ? card : sel.startsWith('#confirm-view') ? makeEl(sel) : null),
  querySelectorAll: () => [],
  createElement: () => makeEl(''),
};

const tomorrow = new Date(); tomorrow.setDate(tomorrow.getDate() + 1); tomorrow.setHours(0, 0, 0, 0);
const pad = n => String(n).padStart(2, '0');
const DS = `${tomorrow.getFullYear()}-${pad(tomorrow.getMonth() + 1)}-${pad(tomorrow.getDate())}`;
const SLOT = new Date(tomorrow.getTime() + 10 * 3600e3).toISOString();

// fetch: slots for any GET, and a POST /v1/bookings that the test resolves by hand so it
// can try a second submit while the first is still in flight.
const posts = [];
const pending = [];
const releasePosts = () => pending.splice(0).forEach(r => r());
async function fetch(url, opts) {
  if (opts && opts.method === 'POST') {
    posts.push(JSON.parse(opts.body));
    await new Promise(r => pending.push(r));
    return { ok: true, status: 201, json: async () => ({ id: 'b1', hosts: [] }) };
  }
  return {
    ok: true, status: 200,
    json: async () => ({ slots: [{ start: SLOT, end: SLOT, host_ids: [] }], taken: [], hosts: {} }),
  };
}

const search = scenario === 'paid' ? '?paid=1&session_id=cs_test&lang=pl' : '';
const window = {
  location: { href: 'https://cal.example/book/intro' + search, search },
  innerWidth: 1200,
  addEventListener: () => {},
  __CALNODE_I18N: {},
};

const ctx = vm.createContext({ document, window, fetch, BookingLogic, console, URL, URLSearchParams });
vm.runInContext(pageJS, ctx);

const tick = () => new Promise(r => setImmediate(r));
const visible = id => !$(id).classList.contains('hidden');
const dayBtn = { dataset: { ds: DS, y: String(tomorrow.getFullYear()), m: String(tomorrow.getMonth()), d: String(tomorrow.getDate()) }, disabled: false };
const clickDay = () => $('cal').fire('click', { target: { closest: () => dayBtn } });
const clickSlot = () => $('slots-list').fire('click', { target: { closest: s => (s === '.slot-btn' ? { dataset: { i: '0' }, disabled: false } : null) } });
const submit = () => $('booking-form').fire('submit', { preventDefault() {}, target: form });

// Every way back into a booking must now be inert.
async function assertFinal(label) {
  assert.ok(visible('confirm-view'), `${label}: the confirmation should be showing`);
  assert.ok(card.classList.contains('is-final'), `${label}: the card should be marked final`);
  // On a narrow viewport only one step shows; the confirmation is in the right pane.
  assert.ok(card.classList.contains('m-right') && !card.classList.contains('m-cal'),
    `${label}: the mobile step must be the right pane, where the confirmation is`);
  assert.ok($('submit-btn').disabled, `${label}: the submit button must stay disabled`);
  assert.ok($('tz-select').disabled && $('prev-btn').disabled && $('next-btn').disabled,
    `${label}: timezone and month navigation must be disabled`);

  await clickDay(); await tick();
  assert.ok(!visible('slots-view'), `${label}: a calendar click must not reopen the slots`);
  assert.ok(visible('confirm-view'), `${label}: a calendar click must not leave the confirmation`);
  await clickSlot(); await tick();
  assert.ok(!visible('form-view'), `${label}: a slot click must not reopen the form`);

  const before = posts.length;
  form.name.value = 'Someone Else'; form.email.value = 'other@example.com';
  const again = submit(); await tick(); releasePosts(); await again; await tick();
  assert.equal(posts.length, before, `${label}: a second submit after confirmation must send nothing`);

  const href = $('book-another').href;
  assert.ok(href.startsWith('/book/intro'), `${label}: "Book another time" should reload the page, got ${href}`);
  assert.ok(!/paid|session_id/.test(href), `${label}: "Book another time" must drop the Stripe return params, got ${href}`);
}

(async () => {
  await tick();
  if (scenario === 'paid') {
    await assertFinal('paid return');
    assert.equal(posts.length, 0);
    assert.ok($('book-another').href.includes('lang=pl'), 'other query params (lang) should survive');
  } else {
    await clickDay(); await tick();
    assert.ok(visible('slots-view'), 'setup: picking a day should show its slots');
    await clickSlot(); await tick();
    assert.ok(visible('form-view'), 'setup: picking a slot should show the form');

    form.name.value = 'Ana'; form.email.value = 'ana@example.com';
    const first = submit();
    await tick();
    // Double click / Enter while the first request is in flight. Not awaited: on a page
    // without the guard it would be a second request, held open like the first.
    const second = submit(); await tick();
    assert.equal(posts.length, 1, 'a second submit while the first is in flight must send nothing');

    releasePosts();
    await first; await second; await tick();
    assert.equal(posts.length, 1);
    assert.equal(form.name.value, '', 'the form should be reset once the booking is confirmed');
    await assertFinal('after booking');
  }
  console.log('ok');
})().catch(err => { console.error(err.message); process.exit(1); });
