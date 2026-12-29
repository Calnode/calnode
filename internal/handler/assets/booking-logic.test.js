// Run: node --test internal/handler/assets/booking-logic.test.js
const test = require('node:test');
const assert = require('node:assert');
const B = require('./booking-logic.js');

test('dateKeyFromISO uses the SELECTED tz, not the host/browser tz', () => {
  // 02:00 UTC lands on different calendar days depending on the viewer's timezone.
  const iso = '2026-06-15T02:00:00Z';
  assert.equal(B.dateKeyFromISO(iso, 'Pacific/Auckland'), '2026-06-15'); // UTC+12 → 14:00 same day
  assert.equal(B.dateKeyFromISO(iso, 'America/New_York'), '2026-06-14'); // UTC-4 → 22:00 prev day
  assert.equal(B.dateKeyFromISO(iso, 'UTC'), '2026-06-15');
});

test('groupSlotsByDay buckets by tz-correct day and can exclude one slot', () => {
  const slots = [
    { start: '2026-06-15T02:00:00Z' }, // NY → 06-14
    { start: '2026-06-15T20:00:00Z' }, // NY → 06-15
    { start: '2026-06-15T21:00:00Z' }  // NY → 06-15
  ];
  const ny = B.groupSlotsByDay(slots, 'America/New_York');
  assert.deepEqual(Object.keys(ny).sort(), ['2026-06-14', '2026-06-15']);
  assert.equal(ny['2026-06-15'].length, 2);

  const excl = B.groupSlotsByDay(slots, 'America/New_York', '2026-06-15T20:00:00Z');
  assert.equal(excl['2026-06-15'].length, 1); // the excluded current-booking slot is dropped
});

test('dowIndex is Monday-first (0=Mon … 6=Sun)', () => {
  assert.equal(B.dowIndex(new Date(2026, 5, 15)), 0); // 2026-06-15 is a Monday
  assert.equal(B.dowIndex(new Date(2026, 5, 21)), 6); // Sunday
});

test('dowLabels is Monday-first and locale-aware', () => {
  assert.deepEqual(B.dowLabels('en'), ['Mo', 'Tu', 'We', 'Th', 'Fr', 'Sa', 'Su']);
  assert.deepEqual(B.dowLabels('es'), ['lu', 'ma', 'mi', 'ju', 'vi', 'sá', 'do']);
  // No locale passed → falls back to the runtime default rather than throwing.
  assert.equal(B.dowLabels().length, 7);
});

test('month helpers', () => {
  const d = new Date(2026, 5, 15); // June 2026
  assert.equal(B.startOfMonth(d).getDate(), 1);
  assert.equal(B.endOfMonth(d).getDate(), 30);
  assert.equal(B.addMonths(d, 1).getMonth(), 6);  // July
  assert.equal(B.addMonths(d, -6).getMonth(), 11); // prev Dec
  assert.equal(B.addMonths(d, -6).getFullYear(), 2025);
  assert.equal(B.daysInMonth(2024, 1), 29); // leap Feb
  assert.equal(B.daysInMonth(2026, 1), 28);
});


test('formatTime / formatDay respect tz', () => {
  const iso = '2026-06-15T02:00:00Z';
  assert.equal(B.formatTime(iso, 'UTC', 'en-US'), '2:00 AM');
  // NY (UTC-4) → prev day, June 14
  assert.match(B.formatDay(iso, 'America/New_York', 'short', 'en-US'), /Jun 14/);
  assert.match(B.formatDay(iso, 'America/New_York', 'long', 'en-US'), /June 14/);
});

test('mergeDaySlots interleaves taken slots in time order and tags them', () => {
  const free = [{ start: '2026-06-15T09:00:00Z' }, { start: '2026-06-15T11:00:00Z' }];
  const taken = [{ start: '2026-06-15T10:00:00Z' }];

  const merged = B.mergeDaySlots(free, taken);
  assert.deepEqual(merged.map((s) => s.start.slice(11, 16)), ['09:00', '10:00', '11:00']);
  assert.deepEqual(merged.map((s) => s.taken), [false, true, false]);
});

test('mergeDaySlots does not mutate the arrays it was given', () => {
  const free = [{ start: '2026-06-15T09:00:00Z' }];
  const taken = [{ start: '2026-06-15T10:00:00Z' }];
  B.mergeDaySlots(free, taken);
  assert.equal('taken' in free[0], false, 'the caller still holds the API response');
  assert.equal('taken' in taken[0], false);
});

test('mergeDaySlots handles a missing taken array (the opt-in is off)', () => {
  const free = [{ start: '2026-06-15T09:00:00Z' }];
  assert.deepEqual(B.mergeDaySlots(free, undefined).map((s) => s.taken), [false]);
  assert.deepEqual(B.mergeDaySlots(undefined, undefined), []);
});

test('fmt substitutes %s in order', () => {
  assert.equal(B.fmt('No available times on %s.', ['Monday, 15 June']), 'No available times on Monday, 15 June.');
  assert.equal(B.fmt('%s has no available times on %s.', ['Alex', 'Monday']), 'Alex has no available times on Monday.');
  assert.equal(B.fmt('Bookings must be made at least %s in advance.', ['4 hours']),
    'Bookings must be made at least 4 hours in advance.');
});

test('fmt honours indexed %[n]s, so a translation can reorder its arguments', () => {
  // German and Swedish put the date before the verb; the locale files are allowed to
  // reorder as long as the verbs match English (internal/i18n's parity test).
  assert.equal(B.fmt('%[2]s: %[1]s hat keine Termine.', ['Alex', 'Montag']), 'Montag: Alex hat keine Termine.');
  // An index may repeat an argument, and mixing forms keeps the sequential counter
  // independent of the indexed reads.
  assert.equal(B.fmt('%[1]s / %[1]s / %s', ['a', 'b']), 'a / a / a');
});

test('fmt leaves no format verb on screen when an argument is missing', () => {
  assert.equal(B.fmt('No available times on %s.', []), 'No available times on .');
  assert.equal(B.fmt('No available times on %s.'), 'No available times on .');
  assert.equal(B.fmt('%[3]s missing', ['a']), ' missing');
});

test('fmt leaves a string with no verbs untouched', () => {
  assert.equal(B.fmt('No available times.', ['unused']), 'No available times.');
  assert.equal(B.fmt('Inga lediga tider.'), 'Inga lediga tider.');
});

test('redirectTarget: https only, no credentials, optional booking_id', () => {
  assert.equal(B.redirectTarget('https://example.com/thanks', 'b1', false), 'https://example.com/thanks');
  assert.equal(B.redirectTarget('https://example.com/thanks?src=cal', 'b 1', true),
    'https://example.com/thanks?src=cal&booking_id=b+1');
  assert.equal(B.redirectTarget('https://example.com/thanks', '', true), 'https://example.com/thanks');
  for (const bad of ['', 'http://example.com/', 'javascript:alert(1)', '//example.com/x', '/thanks',
    'https://user:pw@example.com/', 'https://trusted.example@evil.example/', 'https://exa mple.com/',
    'https://example.com/\nx', 'data:text/html,hi', null, undefined]) {
    assert.equal(B.redirectTarget(bad, 'b1', true), '', String(bad));
  }
});

test('earliestFreeSlot picks the soonest slot and the day it falls on in the selected tz', () => {
  const slots = [
    { start: '2026-06-16T09:00:00Z' },
    { start: '2026-06-15T02:00:00Z' }, // NY → 06-14 22:00
    { start: '2026-06-15T20:00:00Z' }
  ];
  const ny = B.earliestFreeSlot(slots, 'America/New_York');
  assert.equal(ny.slot.start, '2026-06-15T02:00:00Z');
  assert.equal(ny.day, '2026-06-14'); // the day key follows the selected tz, not UTC
  assert.equal(B.earliestFreeSlot(slots, 'UTC').day, '2026-06-15');
});

test('earliestFreeSlot orders by instant, not by string, across offsets', () => {
  // As strings "…T10:00:00+02:00" sorts after "…T09:30:00Z", but it is the earlier instant.
  const slots = [{ start: '2026-06-15T09:30:00Z' }, { start: '2026-06-15T10:00:00+02:00' }];
  assert.equal(B.earliestFreeSlot(slots, 'UTC').slot.start, '2026-06-15T10:00:00+02:00');
});

test('earliestFreeSlot skips the excluded slot and returns null when nothing is left', () => {
  const slots = [{ start: '2026-06-15T09:00:00Z' }, { start: '2026-06-15T10:00:00Z' }];
  assert.equal(B.earliestFreeSlot(slots, 'UTC', '2026-06-15T09:00:00Z').slot.start, '2026-06-15T10:00:00Z');
  assert.equal(B.earliestFreeSlot([], 'UTC'), null);
  assert.equal(B.earliestFreeSlot(undefined, 'UTC'), null);
  assert.equal(B.earliestFreeSlot([{ start: '2026-06-15T09:00:00Z' }], 'UTC', '2026-06-15T09:00:00Z'), null);
});

test('earliestFreeSlot excludes by instant, so an offset spelling that differs does not defeat it', () => {
  // /slots spells starts in the requested timezone ("+02:00"); the booking's own start is UTC ("Z").
  const slots = [{ start: '2026-06-15T11:00:00+02:00' }, { start: '2026-06-15T10:00:00Z' }];
  assert.equal(B.earliestFreeSlot(slots, 'UTC', '2026-06-15T09:00:00Z').slot.start, '2026-06-15T10:00:00Z');
});

test('earliestFreeSlot ignores a taken slot because it is only ever given the free list', () => {
  // The caller passes data.slots (free), never mergeDaySlots output. If it did pass merged
  // entries, a taken one would win; this pins that the free list is the contract.
  const free = [{ start: '2026-06-15T11:00:00Z' }];
  const taken = [{ start: '2026-06-15T09:00:00Z' }];
  assert.equal(B.earliestFreeSlot(free, 'UTC').slot.start, '2026-06-15T11:00:00Z');
  assert.equal(B.earliestFreeSlot(B.mergeDaySlots(free, taken), 'UTC').slot.start, '2026-06-15T09:00:00Z');
});

test('monthsToProbe walks from this month to maxDate\'s month and never past it', () => {
  const now = new Date(2026, 10, 18); // 18 Nov 2026
  const max = new Date(2027, 0, 20);  // 20 Jan 2027
  assert.deepEqual(B.monthsToProbe(now, max), [
    { year: 2026, month: 10 }, { year: 2026, month: 11 }, { year: 2027, month: 0 }
  ]);
});

test('monthsToProbe is one month when maxDate falls in this month', () => {
  assert.deepEqual(B.monthsToProbe(new Date(2026, 10, 18), new Date(2026, 10, 30)), [{ year: 2026, month: 10 }]);
});

test('monthsToProbe is bounded by the cap when there is no maxDate', () => {
  const m = B.monthsToProbe(new Date(2026, 10, 18), null, 3);
  assert.deepEqual(m, [{ year: 2026, month: 10 }, { year: 2026, month: 11 }, { year: 2027, month: 0 }]);
  assert.equal(B.monthsToProbe(new Date(2026, 10, 18), null).length, 12);
});

test('dayIsAvailable stays closed until the month fetch lands', () => {
  const open = new Set(['2026-12-24']);
  // The old optimistic render treated every in-window day as available while
  // availabilityLoaded was false, then redrew. That flash is the bug.
  assert.equal(B.dayIsAvailable(false, open, '2026-12-24'), false);
  assert.equal(B.dayIsAvailable(false, open, '2026-12-25'), false);
  assert.equal(B.dayIsAvailable(true, open, '2026-12-24'), true);
  assert.equal(B.dayIsAvailable(true, open, '2026-12-25'), false);
});
