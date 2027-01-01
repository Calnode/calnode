/* Calnode embeddable booking widget.
 *
 * A dependency-free Web Component that renders the booking flow into a Shadow DOM —
 * real HTML in the host page (no iframe), styles encapsulated. It reuses the SAME
 * stylesheet and class names as the server-rendered /book page (loaded via
 * <link href="<base>/booking.css">) so the two never drift; only the responsive
 * pane layout (container-query driven) and a :host reset are widget-specific.
 *
 * Calls the instance's public, CORS-enabled endpoints: /public, /slots, /questions,
 * POST /bookings.
 *
 * Usage:
 *   <script src="https://booking.example.com/embed.js" async></script>
 *   <calnode-booking slug="intro-call"></calnode-booking>        <!-- inline -->
 *   <button data-calnode-popup="intro-call">Book a call</button>  <!-- popup  -->
 *
 * Optional identity prefill (#255): when the host page already knows the booker, pass
 * name/email and the form opens with those fields filled and read-only.
 *
 *   <calnode-booking slug="intro-call" name="John Doe" email="john@doe.com"></calnode-booking>
 *
 * Read-only is a convenience, not a guarantee: the booking endpoint still accepts
 * whatever a request sends, so this does not prove who booked.
 *
 * Optional metadata: a JSON object of string values the host page attaches to the
 * booking, such as where the visitor came from. It is delivered only to webhooks that
 * select the "metadata" field, never shown to the attendee. If it is invalid the widget
 * warns once in the console and books without it.
 *
 *   <calnode-booking slug="intro-call" metadata='{"utm_source":"linkedin","utm_campaign":"q1"}'></calnode-booking>
 *
 * Optional theme: "light" (the default, today's look), "dark", or "auto" (follows the
 * visitor's prefers-color-scheme). dark and auto apply the built-in dark palette from
 * booking.css as defaults, so any --booking-* the page sets on the element still wins
 * (docs/ARCHITECTURE.md §15). A popup trigger takes it as data-calnode-theme.
 *
 *   <calnode-booking slug="intro-call" theme="auto"></calnode-booking>
 *   <button data-calnode-popup="intro-call" data-calnode-theme="auto">Book a call</button>
 */
(function () {
  'use strict';
  if (window.customElements && customElements.get('calnode-booking')) return;

  var SELF = document.currentScript;
  var BASE = SELF ? new URL(SELF.src).origin : window.location.origin;

  var TZ = (Intl.DateTimeFormat().resolvedOptions().timeZone) || 'UTC';
  // Max host faces drawn in the info panel; mirrors maxHostFaces in book.go.
  var MAX_HOST_FACES = 3;
  var STEP_BP = 560; // below this width → step-flow (one view at a time)
  // DEFAULT_ACCENT is the accent of an account that never picked one; mirrors
  // accentFallback in booking_accent.go (TestEmbedDefaultAccentMatchesGo).
  var DEFAULT_ACCENT = '#111827';
  // themed: whether a theme attribute value selects the built-in dark palette. Matches
  // the :host([theme="…"]) selectors in booking.css exactly, case included.
  function themed(theme) { return theme === 'dark' || theme === 'auto'; }

  // i18n — the server resolves locale from the browser's own Accept-Language header
  // automatically (fetch() always sends it; not CORS-blocked), so no client-side
  // detection is needed for the default auto-detect path. An explicit lang="" attribute
  // on <calnode-booking> (a host page choosing to force a language) is sent as ?lang= on
  // the /public call, matching the ?lang= override semantics on book.html/manage.html.
  // /public returns the resolved {locale, i18n} once; cached on the instance and reused
  // by every subsequent render, not refetched per-request.
  // The attribute is sent whole: the server tries the exact code first and then the
  // primary language (i18n.getOverride), so lang="de-DE" still selects de while
  // lang="fr-CA" and lang="de-x-neutral" select their own catalogues. Trimming to the
  // primary subtag here made those two unreachable from the widget.
  function langOverride(el) {
    return el.getAttribute('lang') || '';
  }
  // t: pure lookup, not a method — mirrors internal/i18n.Locale.T (falls back to the
  // key itself if the string table hasn't loaded yet or the key is missing).
  function t(i18n, key) { return (i18n && i18n[key]) || key; }
  // redirectTarget: the post-booking redirect, re-checked before use, or '' (#268).
  // Mirrors BookingLogic.redirectTarget in internal/handler/assets/booking-logic.js; this
  // widget does NOT load that module, so the two must be kept in step.
  function redirectTarget(raw, bookingId, withId) {
    if (typeof raw !== 'string' || raw === '' || /[\u0000-\u0020\u007f]/.test(raw)) return '';
    var u;
    try { u = new URL(raw); } catch (e) { return ''; }
    if (u.protocol !== 'https:' || !u.hostname || u.username || u.password) return '';
    if (withId && bookingId) u.searchParams.set('booking_id', String(bookingId));
    return u.href;
  }
  // metadataProblem: why the metadata="" attribute cannot be sent, or '' if it can.
  // Mirrors the limits of booking.EncodeMetadata in internal/booking/metadata.go, so a
  // value the server would refuse is dropped here instead of failing the booking; keep
  // the two in step. Where they could disagree, this side is the stricter one: length
  // counts UTF-16 units (Go counts characters), and the size counts U+2028/U+2029 as
  // the 6-byte escapes Go writes.
  function metadataProblem(obj) {
    if (obj === null || typeof obj !== 'object' || Array.isArray(obj)) return 'it is not a JSON object';
    var keys = Object.keys(obj);
    if (keys.length > 20) return 'it has more than 20 keys';
    for (var i = 0; i < keys.length; i++) {
      if (!/^[a-z0-9_]{1,40}$/.test(keys[i])) return 'key "' + keys[i] + '" is not 1-40 characters of a-z, 0-9 and _';
      if (typeof obj[keys[i]] !== 'string') return 'the value of "' + keys[i] + '" is not a string';
      if (obj[keys[i]].length > 500) return 'the value of "' + keys[i] + '" is longer than 500 characters';
    }
    var json = JSON.stringify(obj).replace(/[\u2028\u2029]/g, '\\u2028');
    if (new TextEncoder().encode(json).length > 4096) return 'it is larger than 4096 bytes';
    return '';
  }
  // parseMetadata: the attribute as an object to send, or null for none. A bad value is
  // dropped with one console.warn: it must never cost the attendee their booking.
  function parseMetadata(raw) {
    if (raw === null || raw.trim() === '') return null;
    var obj, problem;
    try { obj = JSON.parse(raw); problem = metadataProblem(obj); } catch (e) { problem = 'it is not valid JSON'; }
    if (problem) {
      console.warn('<calnode-booking>: ignoring the metadata attribute because ' + problem + '.');
      return null;
    }
    return Object.keys(obj).length ? obj : null;
  }
  // fmt: argument substitution for the translated strings that carry one — %s in order,
  // plus the indexed %[n]s a translation may use to reorder. Mirrors BookingLogic.fmt in
  // internal/handler/assets/booking-logic.js; this widget does NOT load that module (see
  // dowLabels below), so the two must be kept in step. Deliberately not a printf: the keys
  // substituted here carry %s only.
  function fmt(template, args) {
    var list = args || [];
    var next = 0;
    return String(template).replace(/%(?:\[(\d+)\])?s/g, function (_match, index) {
      var pick = index ? Number(index) - 1 : next++;
      var value = list[pick];
      return value === undefined || value === null ? '' : String(value);
    });
  }
  // dowLabels: Monday-first weekday header labels via Intl, matching
  // BookingLogic.dowLabels in booking-logic.js (not literally shared code — this widget
  // doesn't import that module — but the same approach, replacing what used to be a
  // hardcoded English DOW array).
  function dowLabels(locale) {
    var out = [];
    var monday = new Date(Date.UTC(2024, 0, 1));
    for (var i = 0; i < 7; i++) {
      var day = new Date(monday.getTime() + i * 86400000);
      out.push(new Intl.DateTimeFormat(locale || [], { weekday: 'short', timeZone: 'UTC' }).format(day).slice(0, 2));
    }
    return out;
  }

  var SVG_CLOCK = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><polyline points="12 6 12 12 16 14"/></svg>';
  var SVG_PIN = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 10c0 7-9 13-9 13s-9-6-9-13a9 9 0 0 1 18 0z"/><circle cx="12" cy="10" r="3"/></svg>';
  var SVG_CARD = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="5" width="20" height="14" rx="2"/><line x1="2" y1="10" x2="22" y2="10"/></svg>';
  var SVG_PREV = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="15 18 9 12 15 6"/></svg>';
  var SVG_NEXT = '<svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg>';
  var SVG_BACK = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="15 18 9 12 15 6"/></svg>';
  var SVG_CHECK = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';
  var SVG_X = '<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><line x1="6" y1="6" x2="18" y2="18"/><line x1="18" y1="6" x2="6" y2="18"/></svg>';
  var SVG_SPARK = '<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3l1.9 4.8L18.7 9.7l-4.8 1.9L12 16.4l-1.9-4.8L5.3 9.7l4.8-1.9L12 3z"/></svg>';
  var SVG_CHEV2 = '<svg class="asst-link-arrow" width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="13 17 18 12 13 7"/><polyline points="6 17 11 12 6 7"/></svg>';

  function el(tag, attrs, kids) {
    var n = document.createElement(tag);
    if (attrs) for (var k in attrs) {
      if (k === 'class') n.className = attrs[k];
      else if (k === 'text') n.textContent = attrs[k];
      else if (k === 'html') n.innerHTML = attrs[k];
      else n.setAttribute(k, attrs[k]);
    }
    (kids || []).forEach(function (c) { if (c) n.appendChild(c); });
    return n;
  }

  function dayKey(iso) { return new Intl.DateTimeFormat('en-CA', { timeZone: TZ, year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date(iso)); }
  // locale is the resolved server-side locale (this.locale), not the browser's own
  // ([]) — see the matching fix/comment in book.html / internal-docs/i18n-plan.md.
  function timeLabel(iso, locale) { return new Intl.DateTimeFormat(locale || [], { timeZone: TZ, hour: 'numeric', minute: '2-digit' }).format(new Date(iso)); }
  function shortDay(iso, locale) { return new Intl.DateTimeFormat(locale || [], { timeZone: TZ, weekday: 'short', month: 'short', day: 'numeric' }).format(new Date(iso)); }
  function ymd(d) { return d.getFullYear() + '-' + String(d.getMonth() + 1).padStart(2, '0') + '-' + String(d.getDate()).padStart(2, '0'); }
  function startOfMonth(d) { return new Date(d.getFullYear(), d.getMonth(), 1); }
  function endOfMonth(d) { return new Date(d.getFullYear(), d.getMonth() + 1, 0); }
  function addMonths(d, n) { return new Date(d.getFullYear(), d.getMonth() + n, 1); }
  function mondayIndex(d) { return (d.getDay() + 6) % 7; }
  // earliestFreeSlot and monthsToProbe mirror BookingLogic's in booking-logic.js, which this
  // widget does not load; keep them in step. No excludeStart: the widget only books, it
  // never reschedules, so there is no current booking to leave out.
  function earliestFreeSlot(slots) {
    var best = null;
    (slots || []).forEach(function (s) {
      if (best === null || Date.parse(s.start) < Date.parse(best.start)) best = s;
    });
    return best === null ? null : { slot: best, day: dayKey(best.start) };
  }
  function monthsToProbe(now, maxDate, capMonths) {
    var out = [];
    var first = now.getFullYear() * 12 + now.getMonth();
    var last = maxDate ? maxDate.getFullYear() * 12 + maxDate.getMonth() : first + (capMonths || 12) - 1;
    for (var idx = first; idx <= last; idx++) out.push({ year: Math.floor(idx / 12), month: idx % 12 });
    return out;
  }
  function esc(s) { return String(s).replace(/[&<>"]/g, function (c) { return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]; }); }
  // Group host label: "Alex", "Alex & Sam", "Alex, Sam & Jo", "A, B, C & 2 others" — or
  // "Alex, Sam y 2 más" in Spanish. Separator and conjunction come from the locale, not
  // hardcoded punctuation; translating only the trailing noun gives a half-English
  // "Alex, Sam & 2 otros". Mirrors hostsLabel in book.go — keep the two in step.
  function hostsLabel(hosts, i18n) {
    function fn(h) { return String(h.name || '').split(' ')[0]; }
    var sep = t(i18n, 'list_separator'), and = t(i18n, 'list_conjunction');
    var n = hosts.length;
    if (n === 0) return '';
    if (n === 1) return hosts[0].name || '';
    if (n === 2) return fn(hosts[0]) + and + fn(hosts[1]);
    if (n === 3) return fn(hosts[0]) + sep + fn(hosts[1]) + and + fn(hosts[2]);
    return fn(hosts[0]) + sep + fn(hosts[1]) + sep + fn(hosts[2]) + and + (n - 3) + ' ' + (n - 3 === 1 ? t(i18n, 'other') : t(i18n, 'others'));
  }
  function money(cents, cur) {
    var amt = (cents / 100).toFixed(2);
    var c = (cur || 'usd').toUpperCase();
    var sym = { USD: '$', EUR: '€', GBP: '£', AUD: 'A$', CAD: 'C$', NZD: 'NZ$' }[c];
    return sym ? sym + amt : amt + ' ' + c;
  }

  // Widget-only layer: :host reset, container-query responsive layout (3-pane →
  // letterbox banner → stacked), step-flow visibility, powered footer. The visual
  // primitives all come from the shared booking.css <link>.
  var STYLE = '' +
    ':host{all:initial;display:block;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,Helvetica,Arial,sans-serif;color:var(--booking-text,#111827);line-height:1.5;}' +
    '.wrap{container-type:inline-size;}' +
    '.card{box-shadow:0 1px 3px rgba(0,0,0,.06);}' +
    // Constrained widths: info becomes a compact horizontal header bar (avatar left,
    // host name + event + inline meta right) spanning the top; calendar + right below.
    '@container (max-width:719px){' +
      '.card{flex-wrap:wrap;}' +
      // min-width:0 lets the info pane shrink to the card width so its text wraps
      // instead of overflowing to the right.
      '.info{width:100%;flex-basis:100%;min-width:0;border-right:none;border-bottom:1px solid var(--booking-border,#e5e7eb);}' +
      '.info-head{display:flex;align-items:center;gap:14px;}' +
      '.info .host-faces{margin-bottom:0;flex-shrink:0;}' +
      '.info .avatar-img,.info .avatar-initials{width:46px;height:46px;margin-bottom:0;font-size:1.05rem;}' +
      '.titlewrap{min-width:0;}' +
      '.info .host-name{margin-bottom:1px;}' +
      '.info .event-name{margin-bottom:0;}' +
      // meta + description align to the pane's left edge (under the avatar). The
      // 2-line clamp is applied by JS (the shared .clamp class) only when overflowing.
      '.info .meta{flex-direction:row;flex-wrap:wrap;gap:5px 14px;margin-top:12px;}' +
      '.info .description{margin-top:6px;overflow-wrap:break-word;}' +
      '.cal-col{border-right:1px solid var(--booking-border,#e5e7eb);}' +
    '}' +
    // Narrow / mobile: stack the panes; JS shows one at a time (step-flow). The info
    // header stays the horizontal bar (flex-basis reset so it sizes to content).
    '@container (max-width:559px){' +
      '.card{flex-direction:column;flex-wrap:nowrap;}' +
      '.info{flex-basis:auto;}' +
      '.cal-col{border-right:none;border-bottom:1px solid var(--booking-border,#e5e7eb);}' +
      '.cal-grid{grid-template-columns:repeat(7,1fr);width:100%;}' +
      '.ch,.cd{width:100%;}' +
    '}' +
    // Step-flow: when narrow, show one step at a time. Calendar step keeps the info
    // banner (so you see what you are booking); the slot/form/confirm step shows just
    // the right pane with a back button.
    '.card.step-cal .right-col{display:none;}' +
    '.card.step-right .cal-col{display:none;}' +
    '.card.step-right .info{display:none;}' +
    // Next available (#254): booking.css picks between its two copies on the viewport
    // width, but the widget steps on its own width, so the step classes pick here.
    '.right-col .next-available{display:block;}' +
    '.cal-col .next-available{display:none;}' +
    '.card.step-cal .cal-col .next-available{display:block;}' +
    '.powered{text-align:center;font-size:.6875rem;color:var(--booking-text-subtle,#9ca3af);padding:10px;}' +
    '.powered a{color:var(--booking-text-muted,#6b7280);text-decoration:none;font-weight:600;}' +
    '.powered a:hover{text-decoration:underline;}' +
    '.loading{padding:48px 24px;color:var(--booking-text-muted,#6b7280);font-size:.875rem;text-align:center;}' +
    '.infotext{display:block;}' +
    '@media (max-width:560px){:host([data-modal]) .card{min-height:100dvh;border-radius:0;}}';

  function api(path) {
    return fetch(BASE + path, { headers: { 'Accept': 'application/json' } }).then(function (r) {
      if (!r.ok) throw new Error('HTTP ' + r.status);
      return r.json();
    });
  }

  class CalnodeBooking extends HTMLElement {
    connectedCallback() {
      if (this._mounted) return;
      this._mounted = true;
      this.slug = this.getAttribute('slug');
      // Optional identity prefill (#255). Trimmed; empty means "leave the field editable".
      this.prefillName = (this.getAttribute('name') || '').trim();
      this.prefillEmail = (this.getAttribute('email') || '').trim();
      this.metadata = parseMetadata(this.getAttribute('metadata'));
      this.root = this.attachShadow({ mode: 'open' });
      var cssLink = el('link', { rel: 'stylesheet', href: BASE + '/booking.css' });
      // .clamp styling arrives with the stylesheet, so re-measure the description
      // overflow once it loads.
      cssLink.addEventListener('load', this.syncDesc.bind(this));
      this.root.appendChild(cssLink);
      this.root.appendChild(el('style', { text: STYLE }));
      this.wrap = el('div', { class: 'wrap' });
      this.root.appendChild(this.wrap);
      this.state = { month: startOfMonth(new Date()), slotsByDay: {}, noticeDates: [], degraded: false, day: null, view: 'pick', slot: null };
      this.narrow = false;
      this.cw = 9999;
      this.descExpanded = false;
      // Drive step-flow + description clamp off the widget's own width (not viewport).
      if (window.ResizeObserver) {
        this._ro = new ResizeObserver(function (entries) {
          this.cw = entries[0].contentRect.width;
          var n = this.cw < STEP_BP;
          if (n !== this.narrow) { this.narrow = n; this.applyStep(); }
          this.syncDesc();
        }.bind(this));
        this._ro.observe(this.wrap);
      }
      this.load();
    }
    disconnectedCallback() { if (this._ro) this._ro.disconnect(); }
    static get observedAttributes() { return ['theme']; }
    // A site that switches its own theme at runtime can flip the attribute; the palette
    // follows by CSS, the accent by applyAccent.
    attributeChangedCallback(name) { if (name === 'theme') this.applyAccent(); }

    // applyAccent sets the account's accent pair on the host element, where it beats any
    // page rule (it is per account). With theme="dark"/"auto" and the default accent it
    // is left off instead: #111827 would vanish on the dark card, and booking.css carries
    // the matching accent for each half of the theme. Only a value this method set is
    // removed, never one the page wrote into the element's style attribute itself.
    applyAccent() {
      if (!this.info) return;
      var accent = this.info.booking_accent || DEFAULT_ACCENT;
      if (themed(this.getAttribute('theme')) && accent.toLowerCase() === DEFAULT_ACCENT) {
        if (this._accentSet) {
          this.style.removeProperty('--booking-accent');
          this.style.removeProperty('--booking-accent-text');
          this._accentSet = false;
        }
        return;
      }
      this.style.setProperty('--booking-accent', accent);
      this.style.setProperty('--booking-accent-text', this.info.booking_accent_foreground || '#ffffff');
      this._accentSet = true;
    }

    async load() {
      this.wrap.innerHTML = '';
      // Not translated: no string table exists yet until /public resolves below — the
      // widget can't know the language before its first network request completes.
      this.wrap.appendChild(el('div', { class: 'loading', text: 'Loading…' }));
      try {
        var lang = langOverride(this);
        var publicPath = '/v1/event-types/' + encodeURIComponent(this.slug) + '/public' + (lang ? '?lang=' + encodeURIComponent(lang) : '');
        var r = await Promise.all([
          api(publicPath),
          api('/v1/event-types/' + encodeURIComponent(this.slug) + '/questions'),
        ]);
        this.info = r[0];
        this.applyAccent();
        this.locale = this.info.locale || '';
        this.i18n = this.info.i18n || {};
        this.dow = dowLabels(this.locale);
        this.setAttribute('lang', this.locale || 'en'); // accessibility: announce the resolved language
        this.questions = (r[1] && r[1].items) || [];
        this.ensureAsstDrawer();
        var month = this.loadMonth();
        this.loadNextAvailable(); // shares the current month's /slots request with loadMonth
        await month;
        this.render();
      } catch (e) {
        this.wrap.innerHTML = '';
        // Same bootstrapping limitation as the "Loading…" text above — if /public itself
        // failed, there's no string table to translate this with.
        this.wrap.appendChild(el('div', { class: 'loading', text: 'Could not load this booking page.' }));
      }
    }

    // One /slots request per range at a time: on load, loadMonth and loadNextAvailable ask
    // for the current month together and share the answer.
    fetchSlots(from, to) {
      var path = '/v1/event-types/' + encodeURIComponent(this.slug) + '/slots?from=' + ymd(from) + '&to=' + ymd(to) + '&tz=' + encodeURIComponent(TZ);
      var inFlight = this._slotsInFlight = this._slotsInFlight || {};
      return inFlight[path] || (inFlight[path] = api(path).finally(function () { delete inFlight[path]; }));
    }

    // Next available (#254), the same rule as book.html: the soonest FREE slot, walking
    // month by month but never past max_future_days, and nothing at all when a request
    // fails or the calendar check is degraded.
    async loadNextAvailable() {
      if (!this.info.show_next_available) return;
      var today = new Date(); today.setHours(0, 0, 0, 0);
      var days = this.info.max_future_days;
      var months = monthsToProbe(today, days > 0 ? new Date(today.getTime() + days * 86400000) : null);
      for (var i = 0; i < months.length; i++) {
        var first = new Date(months[i].year, months[i].month, 1), r;
        try { r = await this.fetchSlots(first < today ? today : first, endOfMonth(first)); } catch (e) { return; }
        if (r.degraded) return;
        var hit = earliestFreeSlot(r.slots);
        if (hit) {
          this.nextAvailable = hit;
          if (this.card && this.state.view === 'pick') this.render();
          return;
        }
      }
    }

    // nextButton — opens the next available day, or null when there is none to offer.
    nextButton() {
      var self = this, hit = this.nextAvailable;
      if (!hit) return null;
      var b = el('button', {
        type: 'button', class: 'next-available',
        text: fmt(t(this.i18n, 'next_available_hint'), [shortDay(hit.slot.start, this.locale), timeLabel(hit.slot.start, this.locale)]),
      });
      b.addEventListener('click', function () {
        var p = hit.day.split('-').map(Number);
        self.state.month = new Date(p[0], p[1] - 1, 1);
        self.state.day = hit.day; self.state.view = 'pick';
        self.loadMonth().then(function () { self.render(); });
      });
      return b;
    }

    async loadMonth() {
      var first = this.state.month, last = endOfMonth(first);
      var today = new Date(); today.setHours(0, 0, 0, 0);
      var from = first < today ? today : first;
      try {
        var r = await this.fetchSlots(from, last);
        // `taken` is present only when the event type opts into showing booked times.
        // Tag on the way in so the renderer needs no second lookup, and so a taken entry
        // can never be mistaken for a bookable one further down.
        var by = {};
        (r.slots || []).forEach(function (s) {
          s.taken = false;
          (by[dayKey(s.start)] = by[dayKey(s.start)] || []).push(s);
        });
        (r.taken || []).forEach(function (s) {
          s.taken = true;
          (by[dayKey(s.start)] = by[dayKey(s.start)] || []).push(s);
        });
        this.state.slotsByDay = by;
        // Days the minimum-notice policy took starts away from, so an empty or thin day
        // can say why instead of leaving the visitor to guess (#20). Server-side these are
        // already in TZ, so they match dayKey's output.
        this.state.noticeDates = (r.min_notice && r.min_notice.dates) || [];
        // An external calendar check failed: busy data is incomplete, so offered
        // times may be unbookable (booking stays fail-closed at commit time).
        if (r.degraded) this.state.degraded = true;
        // Capture the id→host map so the header can narrow to a slot's actual host once
        // one is picked. Avatar URLs come back relative; make them absolute (the widget
        // runs cross-origin to the Calnode instance).
        this.hostMeta = this.hostMeta || {};
        var hm = this.hostMeta;
        Object.keys(r.hosts || {}).forEach(function (id) {
          var m = r.hosts[id] || {}, av = m.avatar_url || '';
          hm[id] = { name: m.name || '', avatar_url: av && av.charAt(0) === '/' ? BASE + av : av };
        });
      } catch (e) { this.state.slotsByDay = {}; this.state.noticeDates = []; }
    }

    infoPane() {
      // Default: show every host the endpoint returns (round-robin: the whole rotation
      // team; fixed/group: the required set), stacked via .face + z-index — same as the
      // native page. Showing only hosts[0] surfaced one person (often one with no
      // availability) over slots that belong to someone else. Once a slot is picked,
      // narrow to that slot's actual assigned host(s), resolved from the id→host map.
      var hosts, sel = this.state.slot;
      if ((this.state.view === 'form' || this.state.view === 'confirm') && sel && sel.host_ids && this.hostMeta) {
        var hm = this.hostMeta;
        hosts = sel.host_ids.map(function (id) { return hm[id]; }).filter(Boolean);
      }
      if (!hosts || !hosts.length) hosts = (this.info.hosts && this.info.hosts.length) ? this.info.hosts : [];
      // Cap the face stack so it cannot overflow the info panel into the calendar (#166).
      // Keep in step with maxHostFaces in book.go and book.html's copy.
      var shown = hosts.slice(0, MAX_HOST_FACES);
      var faceKids = shown.map(function (host, i) {
        var z = (shown.length - i) * 10;
        var inner = host.avatar_url
          ? el('img', { class: 'avatar-img', src: host.avatar_url, alt: host.name || '' })
          : el('span', { class: 'avatar-initials', text: ((host.name || '?')[0] || '?').toUpperCase() });
        return el('span', { class: 'face', style: 'z-index:' + z }, [inner]);
      });
      if (hosts.length > shown.length) {
        faceKids.push(el('span', { class: 'face face-more', style: 'z-index:100', text: '+' + (hosts.length - shown.length) }));
      }
      // info-head = avatar + title (host name + event name). On compact widths the
      // avatar centers against this title only; meta + description sit below, indented
      // to line up under the title. On desktop these wrappers are plain blocks, so the
      // vertical column is unchanged.
      var titleKids = [];
      var label = hostsLabel(hosts, this.i18n);
      if (label) titleKids.push(el('p', { class: 'host-name', text: label }));
      titleKids.push(el('h1', { class: 'event-name', text: this.info.name }));
      var head = el('div', { class: 'info-head' }, [
        el('div', { class: 'host-faces' }, faceKids),
        el('div', { class: 'titlewrap' }, titleKids),
      ]);
      var meta = el('ul', { class: 'meta' }, [
        el('li', { html: SVG_CLOCK + ' ' + esc(this.info.duration_label || (this.info.duration_minutes + ' min')) }),
        this.info.location_label ? el('li', { html: SVG_PIN + ' ' + esc(this.info.location_label) }) : null,
        this.info.price_cents > 0 ? el('li', { html: SVG_CARD + ' ' + money(this.info.price_cents, this.info.currency) }) : null,
      ]);
      var kids = [head, meta];
      if (this.info.assistant_enabled) {
        var self = this;
        var asstLink = el('button', { class: 'asst-link', type: 'button', html: SVG_SPARK + ' ' + t(this.i18n, 'book_by_chat') + ' ' + SVG_CHEV2 });
        asstLink.addEventListener('click', function () { self.toggleAsst(); });
        kids.push(asstLink);
      }
      if (this.info.description) {
        kids.push(el('div', { class: 'description', text: this.info.description }));
        kids.push(el('button', { class: 'desc-toggle', type: 'button', text: t(this.i18n, 'show_more') }));
      }
      return el('aside', { class: 'info' }, kids);
    }

    // Conversational booking — a drawer appended to the shadow root (so it survives
    // re-renders, which wipe .wrap), opened by the inline "Book by chat" link. No global
    // floating button, to avoid colliding with the host site's own widgets. Uses the same
    // assistant endpoint + shared .asst-* styles as the hosted booking page.
    ensureAsstDrawer() {
      if (this.asstPanel || !this.info || !this.info.assistant_enabled) return;
      var self = this;
      var log = el('div', { class: 'asst-log' }, [
        el('div', { class: 'asst-msg bot', text: this.info.assistant_greeting || t(this.i18n, 'assistant_greeting') }),
      ]);
      var input = el('input', { class: 'asst-input', type: 'text', placeholder: t(this.i18n, 'assistant_input_placeholder'), maxlength: '500', 'aria-label': t(this.i18n, 'assistant_input_aria') });
      var sendBtn = el('button', { class: 'asst-send', type: 'submit', text: t(this.i18n, 'send') });
      var form = el('form', { class: 'asst-row', autocomplete: 'off' }, [input, sendBtn]);
      var closeBtn = el('button', { class: 'asst-close', type: 'button', 'aria-label': t(this.i18n, 'close'), html: SVG_X });
      var headRow = el('div', { class: 'asst-head-row' }, [el('span', { class: 'asst-title', html: SVG_SPARK + ' ' + t(this.i18n, 'book_by_chat') }), closeBtn]);
      // Persistent AI-disclosure notice (EU AI Act Art. 50(1)) — text must match the
      // "assistant_disclosure" key in internal/i18n/locales/en.json; keep in sync on edit.
      var disclosure = el('p', { class: 'asst-disclosure', role: 'note', text: t(this.i18n, 'assistant_disclosure') });
      var head = el('div', { class: 'asst-head' }, [headRow, disclosure]);
      var panel = el('div', { class: 'asst-panel', role: 'dialog', 'aria-label': t(this.i18n, 'book_by_chat') }, [head, log, form]);
      panel.hidden = true;
      this.root.appendChild(panel);
      this.asstPanel = panel; this.asstLog = log; this.asstInput = input; this.asstSend = sendBtn;
      this.asstMessages = []; this.asstBusy = false;
      closeBtn.addEventListener('click', function () { self.toggleAsst(false); });
      form.addEventListener('submit', function (e) { e.preventDefault(); self.asstSubmit(); });
    }

    toggleAsst(force) {
      if (!this.asstPanel) return;
      var show = (force === undefined) ? this.asstPanel.hidden : force;
      this.asstPanel.hidden = !show;
      if (show) this.asstInput.focus();
    }

    asstAdd(text, cls) {
      var d = el('div', { class: 'asst-msg ' + cls, text: text });
      this.asstLog.appendChild(d);
      this.asstLog.scrollTop = this.asstLog.scrollHeight;
      return d;
    }

    async asstSubmit() {
      var self = this;
      var text = (this.asstInput.value || '').trim();
      if (!text || this.asstBusy) return;
      this.asstMessages.push({ role: 'user', content: text });
      this.asstAdd(text, 'user');
      this.asstInput.value = ''; this.asstBusy = true; this.asstSend.disabled = true;
      var typing = this.asstAdd('…', 'asst-typing');
      var botEl = null, booking = null;
      var onEvent = function (obj) {
        if (obj.type === 'token') {
          if (!botEl) { typing.remove(); botEl = self.asstAdd('', 'bot'); }
          botEl.textContent += obj.text;
          self.asstLog.scrollTop = self.asstLog.scrollHeight;
        } else if (obj.type === 'status') {
          typing.textContent = obj.text;
        } else if (obj.type === 'fallback') {
          if (typing.parentNode) typing.remove();
          self.asstAdd(obj.text, 'note');
        } else if (obj.type === 'done') {
          booking = obj.booking || null;
        }
      };
      try {
        var res = await fetch(BASE + '/v1/event-types/' + encodeURIComponent(this.slug) + '/assistant', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Accept': 'text/event-stream' },
          body: JSON.stringify({ messages: this.asstMessages, timezone: TZ, language: this.locale }),
        });
        if (!res.ok || !res.body) throw new Error('http ' + res.status);
        var reader = res.body.getReader(), dec = new TextDecoder(), buf = '';
        while (true) {
          var chunk = await reader.read();
          if (chunk.done) break;
          buf += dec.decode(chunk.value, { stream: true });
          var parts = buf.split('\n\n'); buf = parts.pop();
          for (var i = 0; i < parts.length; i++) {
            var line = parts[i].trim();
            if (line.indexOf('data:') !== 0) continue;
            try { onEvent(JSON.parse(line.slice(5).trim())); } catch (e) {}
          }
        }
        if (typing.parentNode) typing.remove();
        if (botEl && botEl.textContent) {
          this.asstMessages.push({ role: 'assistant', content: botEl.textContent });
          if (booking) botEl.className = 'asst-msg ok';
        }
        if (booking) {
          // A chat booking ends the widget the same way as the form: the final state, with
          // "Continue" when a redirect is configured (#268).
          if (booking.id && this.state.view !== 'confirm') {
            this.state.slot = { start: booking.start_at };
            this.state.bookingId = booking.id;
            this.state.view = 'confirm';
            this.render();
          }
          this.dispatchEvent(new CustomEvent('calnode:booked', { bubbles: true, composed: true, detail: booking }));
        }
      } catch (e) {
        if (typing.parentNode) typing.remove();
        this.asstAdd(t(this.i18n, 'assistant_error'), 'note');
      } finally {
        this.asstBusy = false; this.asstSend.disabled = false; this.asstInput.focus();
      }
    }

    // syncDesc clamps the description to 2 lines (via the shared .clamp class) only
    // when the widget is too narrow for the 3-column layout; the toggle shows only
    // when the clamped text overflows. (Local var renamed toggle, not t — t is the
    // module-level i18n lookup function and would otherwise be shadowed here.)
    syncDesc() {
      var d = this.card && this.card.querySelector('.description');
      var toggle = this.card && this.card.querySelector('.desc-toggle');
      if (!d || !toggle) return;
      if (this.cw > 719) { d.classList.remove('clamp'); toggle.classList.remove('visible'); return; }
      if (this.descExpanded) { d.classList.remove('clamp'); toggle.textContent = t(this.i18n, 'show_less'); toggle.classList.add('visible'); return; }
      d.classList.add('clamp');
      toggle.textContent = t(this.i18n, 'show_more');
      toggle.classList.toggle('visible', d.scrollHeight > d.clientHeight + 1);
    }

    calPane() {
      var self = this, st = this.state, first = st.month;
      // A confirmed booking is final (#268): the calendar renders but no longer responds,
      // so a second booking cannot start from it. "Book another time" is the way back.
      var isFinal = st.view === 'confirm';
      var grid = el('div', { class: 'cal-grid' });
      this.dow.forEach(function (d) { grid.appendChild(el('div', { class: 'ch', text: d })); });
      for (var i = 0; i < mondayIndex(first); i++) grid.appendChild(el('div', { class: 'cd', text: '' }));
      var days = endOfMonth(first).getDate(), todayKey = ymd(new Date());
      for (var d = 1; d <= days; d++) {
        var key = ymd(new Date(first.getFullYear(), first.getMonth(), d));
        var has = !!st.slotsByDay[key] && key >= todayKey;
        var cls = 'cd' + (has ? ' available' : '') + (st.day === key ? ' sel' : '') + (key === todayKey ? ' today' : '');
        var btn = el('button', { class: cls, text: String(d) });
        if (!has || isFinal) btn.disabled = true;
        else btn.addEventListener('click', (function (k) { return function () { self.state.day = k; self.state.view = 'pick'; self.render(); }; })(key));
        grid.appendChild(btn);
      }
      var prev = el('button', { 'aria-label': t(this.i18n, 'prev_month_aria'), html: SVG_PREV });
      prev.disabled = isFinal || !(startOfMonth(first) > startOfMonth(new Date()));
      prev.addEventListener('click', function () { self.nav(-1); });
      var next = el('button', { 'aria-label': t(this.i18n, 'next_month_aria'), html: SVG_NEXT });
      next.disabled = isFinal;
      next.addEventListener('click', function () { self.nav(1); });
      var nav = el('div', { class: 'cal-nav' }, [
        el('span', { class: 'month-label', text: first.toLocaleDateString(this.locale, { month: 'long', year: 'numeric' }) }),
        prev, next,
      ]);
      return el('section', { class: 'cal-col' }, [this.nextButton(), nav, grid, el('p', { class: 'tz-label', text: t(this.i18n, 'times_shown_in') + TZ })]);
    }

    // noticeHint — the minimum-notice explanation, or '' when the event type sets none.
    // The label is translated server-side and arrives on /public: the /slots call carries
    // no language of its own, and rebuilding a plural-aware duration here would duplicate
    // what the server already knows (#20).
    noticeHint() {
      var label = this.info && this.info.min_notice_label;
      return label ? fmt(t(this.i18n, 'min_notice_hint'), [label]) : '';
    }

    // emptyDayText — "Alex has no available times on Mon, 15 Jun", or the date-only form
    // when the event type has several hosts (a group label cannot be the subject of that
    // sentence in any of the shipped locales).
    emptyDayText(dayKeyStr) {
      var hosts = (this.info && this.info.hosts) || [];
      // 'T00:00:00' (not the bare date) so the browser reads it as local midnight rather
      // than UTC, which would name the previous day west of Greenwich.
      var label = new Intl.DateTimeFormat(this.locale || [], {
        weekday: 'long', month: 'long', day: 'numeric'
      }).format(new Date(dayKeyStr + 'T00:00:00'));
      if (hosts.length === 1 && hosts[0].name) {
        return fmt(t(this.i18n, 'no_available_times_host'), [hosts[0].name, label]);
      }
      return fmt(t(this.i18n, 'no_available_times'), [label]);
    }

    rightPane() {
      var self = this, st = this.state;
      var inner;
      var notice = this.noticeHint();
      if (st.view === 'form') inner = this.formView(st.slot);
      else if (st.view === 'confirm') inner = this.confirmView(st.slot);
      else if (st.day) {
        var list = (st.slotsByDay[st.day] || []).slice().sort(function (a, b) { return a.start < b.start ? -1 : 1; });
        var listEl = el('div', { class: 'slots-list' });
        var periodFor = function (slot) {
          var hour = Number(new Intl.DateTimeFormat('en-GB', {timeZone: TZ, hour: 'numeric', hourCycle: 'h23'}).format(new Date(slot.start)));
          return hour < 12 ? 0 : hour < 17 ? 1 : 2;
        };
        var periods = Array.from(new Set(list.map(periodFor))).sort();
        if (periods.indexOf(st.period) === -1) st.period = periods[0];
        var choices = el('div', { class: 'time-periods', role: 'group', 'aria-label': t(this.i18n, 'time_period') });
        periods.forEach(function (period) {
          var button = el('button', { type: 'button', 'data-period': String(period), 'aria-pressed': String(period === st.period), text: t(self.i18n, ['time_morning', 'time_afternoon', 'time_evening'][period]) });
          button.addEventListener('click', function () {
            st.period = period;
            self.render();
            self.shadowRoot.querySelector('[data-period="' + period + '"]').focus();
          });
          choices.appendChild(button);
        });
        var grid = el('div', { class: 'time-grid' });
        if (list.length) listEl.appendChild(choices);
        listEl.appendChild(grid);
        list.filter(function (s) { return periodFor(s) === st.period; }).forEach(function (s) {
          if (s.taken) {
            // Disabled rather than click-guarded: it keeps the same box as a bookable
            // slot and is announced as unavailable instead of read out as a plain time.
            var d = el('button', {
              class: 'slot-btn taken',
              text: timeLabel(s.start, self.locale),
              'aria-label': timeLabel(s.start, self.locale) + ' - ' + t(self.i18n, 'slot_taken'),
            });
            d.disabled = true;
            grid.appendChild(d);
            return;
          }
          var b = el('button', { class: 'slot-btn', text: timeLabel(s.start, self.locale) });
          b.addEventListener('click', function () { self.state.slot = s; self.state.view = 'form'; self.render(); });
          grid.appendChild(b);
        });
        if (!list.length) {
          // Name the day, and the host when there is one: a bare "No available times."
          // never said whether another day would help.
          listEl.appendChild(el('p', { class: 'hint', text: this.emptyDayText(st.day) }));
        }
        if (list.length && !list.some(function (s) { return !s.taken; })) {
          listEl.appendChild(el('p', { class: 'hint', text: t(self.i18n, 'all_times_taken') }));
        }
        // Only on a day the policy actually thinned - including one it emptied, and one
        // that still shows later times, which is the commonest "why can't I see those
        // times" case.
        if (notice && st.noticeDates && st.noticeDates.indexOf(st.day) !== -1) {
          listEl.appendChild(el('p', { class: 'hint notice-hint', text: notice }));
        }
        // Shown whenever an external calendar check failed: the busy data behind
        // this list is incomplete.
        if (st.degraded) {
          listEl.appendChild(el('p', { class: 'hint notice-hint', text: t(self.i18n, 'calendar_degraded_notice') }));
        }
        inner = el('div', {}, [el('p', { class: 'slots-header', text: list[0] ? shortDay(list[0].start, self.locale) : this.dayHeader(st.day) }), listEl]);
      } else {
        // Before a day is chosen. The notice line belongs here as well as in the list: a
        // day the policy emptied completely is greyed out in the calendar, so this is the
        // only place the explanation can be reached.
        var kids = [el('p', { class: 'hint', text: t(this.i18n, 'select_day_hint') })];
        if (notice && st.noticeDates && st.noticeDates.length) {
          kids.push(el('p', { class: 'hint notice-hint', text: notice }));
        }
        inner = el('div', {}, kids);
      }
      return el('section', { class: 'right-col' }, [st.view === 'pick' ? this.nextButton() : null, inner]);
    }

    // dayHeader — the selected day's short label when no slot is available to derive it
    // from, so an empty day still gets the same header as a full one.
    dayHeader(dayKeyStr) {
      if (!dayKeyStr) return '';
      return new Intl.DateTimeFormat(this.locale || [], {
        weekday: 'short', month: 'short', day: 'numeric'
      }).format(new Date(dayKeyStr + 'T00:00:00'));
    }

    formView(slot) {
      var self = this;
      var back = el('button', { class: 'back-btn', html: SVG_BACK + ' ' + t(this.i18n, 'back') });
      back.addEventListener('click', function () { self.state.view = 'pick'; self.render(); });
      // Check native constraints on submit, but present errors in the widget locale.
      var form = el('form', { novalidate: 'novalidate' });
      // readonly: browser autofill skips it, so it cannot reject a real person (#33).
      var hp = el('input', { type: 'text', name: 'hp_extra', tabindex: '-1', autocomplete: 'off', readonly: 'readonly' });
      form.appendChild(el('div', { 'aria-hidden': 'true', style: 'position:absolute;left:-5000px;height:0;width:0;overflow:hidden;' }, [hp]));
      // Pre-filled and locked when the host page supplied them. `readonly`, not
      // `disabled`: the value still submits and the field stays focusable for screen
      // readers, which disabled would remove from the tab order.
      var nameAttrs = { type: 'text', required: 'required', autocomplete: 'name', placeholder: t(this.i18n, 'name_placeholder') };
      if (self.prefillName) { nameAttrs.value = self.prefillName; nameAttrs.readonly = 'readonly'; }
      var emailAttrs = { type: 'email', required: 'required', autocomplete: 'email', placeholder: t(this.i18n, 'email_placeholder') };
      if (self.prefillEmail) { emailAttrs.value = self.prefillEmail; emailAttrs.readonly = 'readonly'; }
      var name = el('input', nameAttrs);
      var email = el('input', emailAttrs);
      form.appendChild(el('div', { class: 'field' }, [el('label', { text: t(this.i18n, 'name_label') }), name]));
      form.appendChild(el('div', { class: 'field' }, [el('label', { text: t(this.i18n, 'email_label') }), email]));
      var phone = el('input', { type: 'tel', maxlength: '40', autocomplete: 'tel', id: 'phone-call-number' });
      // "We'll call you" event types require the number; allow_phone_call ones ask video or
      // phone first. Same rules as book.html, checked again on the server.
      var phoneRequired = !!this.info.phone_required;
      // '' when the form offers no video / phone choice: the request keeps its old shape.
      var locationChoice = function () { return ''; };
      if (phoneRequired) {
        phone.required = true;
        form.appendChild(el('div', { class: 'field' }, [el('label', { for: 'phone-call-number', html: esc(t(this.i18n, 'phone_outbound_number')) + ' <span class="required-star">*</span>' }), phone]));
      } else if (this.info.allow_phone_call) {
        // An explicit video / phone choice (#263), as on book.html: the number is shown,
        // and required, only once the attendee picks a phone call, and the choice is sent
        // as location_choice so the server refuses a phone call without a number instead
        // of booking the online meeting.
        var choiceVideo = el('input', { type: 'radio', name: 'location_choice', value: 'video', id: 'location-choice-video' });
        var choicePhone = el('input', { type: 'radio', name: 'location_choice', value: 'phone', id: 'location-choice-phone' });
        choiceVideo.checked = true;
        form.appendChild(el('fieldset', { class: 'field location-choice' }, [
          el('legend', { text: t(this.i18n, 'location_choice_label') }),
          el('div', { class: 'field-radio' }, [choiceVideo, el('label', { for: 'location-choice-video', text: t(this.i18n, 'location_choice_video') })]),
          el('div', { class: 'field-radio' }, [choicePhone, el('label', { for: 'location-choice-phone', text: t(this.i18n, 'location_choice_phone') })]),
        ]));
        var phoneField = el('div', { class: 'field hidden' }, [el('label', { for: 'phone-call-number', html: esc(t(this.i18n, 'phone_outbound_number')) + ' <span class="required-star">*</span>' }), phone]);
        form.appendChild(phoneField);
        var syncChoice = function () {
          var isPhone = choicePhone.checked;
          phoneField.classList.toggle('hidden', !isPhone);
          phone.required = isPhone;
        };
        choiceVideo.addEventListener('change', syncChoice);
        choicePhone.addEventListener('change', syncChoice);
        locationChoice = function () { return choicePhone.checked ? 'phone' : 'video'; };
      }
      var qInputs = [];
      this.questions.forEach(function (q) {
        var inp, field;
        if (q.type === 'checkbox') {
          inp = el('input', { type: 'checkbox' });
          // Native required on a checkbox means "must be ticked" — the browser blocks
          // submit with its own prompt. This was the only branch not setting it, so a
          // required consent box relied entirely on the server to reject it.
          if (q.required) inp.required = true;
          field = el('div', { class: 'field' }, [el('div', { class: 'field-checkbox' }, [inp, el('label', { html: esc(q.label) + (q.required ? ' <span class="required-star">*</span>' : '') })])]);
        } else if (q.type === 'select') {
          inp = el('select', {}, [el('option', { value: '', text: t(self.i18n, 'choose_option') })].concat((q.options || []).map(function (o) { return el('option', { value: o, text: o }); })));
          if (q.required) inp.required = true;
          field = el('div', { class: 'field' }, [el('label', { html: esc(q.label) + (q.required ? ' <span class="required-star">*</span>' : '') }), inp]);
        } else if (q.type === 'phone') {
          // A phone question (#260): a tel input like book.html's. The server normalises
          // the answer to E.164 and refuses what it can't; the placeholder shows the
          // default country code, so a national number reads as fine.
          var telAttrs = { type: 'tel', inputmode: 'tel', autocomplete: 'tel', maxlength: '40' };
          if (q.default_country_code) telAttrs.placeholder = q.default_country_code + ' …';
          inp = el('input', telAttrs);
          if (q.required) inp.required = true;
          field = el('div', { class: 'field' }, [el('label', { html: esc(q.label) + (q.required ? ' <span class="required-star">*</span>' : '') }), inp]);
        } else {
          inp = el('textarea', { rows: '3' });
          if (q.required) inp.required = true;
          field = el('div', { class: 'field' }, [el('label', { html: esc(q.label) + (q.required ? ' <span class="required-star">*</span>' : '') }), inp]);
        }
        form.appendChild(field);
        qInputs.push({ q: q, inp: inp });
      });
      var errBox = el('p', { class: 'form-error', role: 'alert' });
      var cta = el('button', { class: 'btn-primary', type: 'submit', text: t(this.i18n, 'confirm_booking') });
      form.appendChild(errBox); form.appendChild(cta);
      form.addEventListener('input', function () { errBox.textContent = ''; });
      form.addEventListener('submit', function (e) {
        e.preventDefault();
        // In flight already (double click, Enter), or already booked: never send twice.
        if (cta.disabled || self.state.view === 'confirm') return;
        errBox.textContent = '';
        var invalid = !name.value.trim() ? name : form.querySelector(':invalid');
        if (invalid) {
          errBox.textContent = t(self.i18n, 'required_fields_error');
          invalid.focus();
          return;
        }
        var choice = locationChoice();
        if ((phoneRequired || choice === 'phone') && !phone.value.trim()) {
          errBox.textContent = t(self.i18n, 'required_fields_error');
          return;
        }
        cta.disabled = true; cta.textContent = t(self.i18n, 'confirming');
        var answers = [];
        qInputs.forEach(function (x) {
          // Checkboxes always send an explicit yes/no, matching book.html — this used to
          // send 'Yes' or omit the answer entirely, which both diverged from the booking
          // page's stored value and made "declined" indistinguishable from "never asked".
          if (x.inp.type === 'checkbox') {
            answers.push({ question_id: x.q.id, value: x.inp.checked ? 'yes' : 'no' });
          } else if (x.inp.value) {
            answers.push({ question_id: x.q.id, value: x.inp.value });
          }
        });
        var payload = { event_type_slug: self.slug, start_at: slot.start, name: name.value.trim(), email: email.value.trim().toLowerCase(), phone: choice === 'video' ? '' : phone.value.trim(), location_choice: choice, timezone: TZ, language: self.locale, hp_extra: hp.value, answers: answers };
        if (self.metadata) payload.metadata = self.metadata;
        fetch(BASE + '/v1/bookings', {
          method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(payload),
        }).then(function (r) {
          return r.json().then(function (data) { return { ok: r.ok, status: r.status, data: data }; });
        }).then(function (res) {
          // 409 = the slot went while the form was open. Substitute our own translated
          // copy, matching book.html/manage.html — this is the most common booking
          // failure, and it used to surface the API's raw English message here.
          if (res.status === 409) throw new Error(t(self.i18n, 'slot_taken_error'));
          // Other failures: the API's message is translated server-side from the
          // "language" field sent above (booker-reachable errors only — malformed-request
          // messages stay English for API consumers), so showing it directly is correct.
          if (!res.ok) throw new Error(res.data && res.data.error ? res.data.error : t(self.i18n, 'booking_failed_error'));
          // Paid event types: the server returns a Stripe Checkout URL. Send the visitor
          // there (top window, so it isn't trapped in the host page's frame).
          if (res.data && res.data.checkout_url) { (window.top || window).location.href = res.data.checkout_url; return; }
          self.state.bookingId = (res.data && res.data.id) || '';
          self.state.view = 'confirm'; self.render();
          self.dispatchEvent(new CustomEvent('calnode:booked', { bubbles: true, composed: true, detail: res.data }));
        }).catch(function (err) {
          errBox.textContent = err.message || t(self.i18n, 'booking_failed_error');
          cta.disabled = false; cta.textContent = t(self.i18n, 'confirm_booking');
        });
      });
      return el('div', {}, [back, el('p', { class: 'slot-label', text: shortDay(slot.start, this.locale) + ' · ' + timeLabel(slot.start, this.locale) }), form]);
    }

    // confirmView is the final state (#268). The widget never navigates the host page, so
    // "Book another time" resets the widget's own state instead, and reloads the month,
    // which no longer offers the slot just taken.
    confirmView(slot) {
      var self = this;
      var again = el('button', { class: 'book-another', type: 'button', text: t(this.i18n, 'book_another_time') });
      again.addEventListener('click', function () { self.bookAnother(); });
      // A configured redirect is offered, never followed: navigating would take the
      // customer's own site away. "Continue" opens it in a new tab instead (#268).
      var info = this.info || {};
      var target = redirectTarget(info.redirect_url, this.state.bookingId, info.redirect_with_booking_id);
      var cont = null;
      if (target) {
        cont = el('button', { class: 'btn-primary continue-link', type: 'button', text: t(this.i18n, 'continue') });
        cont.addEventListener('click', function () { window.open(target, '_blank', 'noopener'); });
      }
      return el('div', {}, [
        el('div', { class: 'confirm-icon', html: SVG_CHECK }),
        el('div', { class: 'confirm-view' }, [
          el('h3', { text: t(this.i18n, 'booking_confirmed') }),
          el('p', { class: 'when', text: shortDay(slot.start, this.locale) + ' · ' + timeLabel(slot.start, this.locale) }),
          el('p', { class: 'sub', text: t(this.i18n, 'confirmation_email_sent') }),
        ].concat(cont ? [cont] : [], [again])),
      ]);
    }

    bookAnother() {
      this.state.day = null; this.state.slot = null; this.state.bookingId = ''; this.state.view = 'pick';
      var self = this;
      this.loadMonth().then(function () { self.render(); });
    }

    nav(delta) {
      if (this.state.view === 'confirm') return;
      this.state.month = addMonths(this.state.month, delta);
      this.state.day = null; this.state.view = 'pick';
      var self = this;
      this.loadMonth().then(function () { self.render(); });
    }

    // applyStep toggles which panes show when narrow (step-flow). Wide = all visible.
    applyStep() {
      if (!this.card) return;
      this.card.classList.remove('step', 'step-cal', 'step-right');
      if (!this.narrow) return;
      this.card.classList.add('step');
      // calendar step = day not yet chosen and not in form/confirm; else right pane.
      var onRight = this.state.view === 'form' || this.state.view === 'confirm' || (this.state.view === 'pick' && this.state.day);
      this.card.classList.add(onRight ? 'step-right' : 'step-cal');
    }

    render() {
      var self = this;
      this.wrap.innerHTML = '';
      this.card = el('div', { class: 'card' + (this.state.view === 'confirm' ? ' is-final' : '') }, [this.infoPane(), this.calPane(), this.rightPane()]);
      // In step-flow, a slots/form view needs a back-to-calendar affordance.
      if (this.narrow && (this.state.view === 'pick' && this.state.day)) {
        var rc = this.card.querySelector('.right-col');
        var back = el('button', { class: 'back-btn', html: SVG_BACK + ' ' + t(this.i18n, 'back') });
        back.addEventListener('click', function () { self.state.day = null; self.render(); });
        rc.insertBefore(back, rc.firstChild);
      }
      var toggle = this.card.querySelector('.desc-toggle');
      if (toggle) toggle.addEventListener('click', function () { self.descExpanded = !self.descExpanded; self.syncDesc(); });
      this.wrap.appendChild(this.card);
      if (!this.info.hide_powered_by) {
        this.wrap.appendChild(el('div', { class: 'powered', html: t(this.i18n, 'powered_by') + ' <a href="https://calnode.com" target="_blank" rel="noopener">Calnode</a>' }));
      }
      this.applyStep();
      this.cw = this.wrap.getBoundingClientRect().width || this.cw;
      requestAnimationFrame(function () { self.syncDesc(); });
    }
  }

  customElements.define('calnode-booking', CalnodeBooking);

  // ── popup mode (isolated in its own Shadow DOM so host CSS can't break it) ──
  // That isolation also means no page rule reaches the popup's widget or this chrome:
  // both sit inside the popup's shadow root. openPopup therefore copies the --booking-*
  // colours from the trigger (see POPUP_THEME_PROPS); values on :root inherit anyway.
  // The fallbacks below are the popup's own pre-existing colours.
  var POPUP_STYLE = '' +
    ':host{all:initial;}' +
    '*{box-sizing:border-box;}' +
    '.ovl{position:fixed;inset:0;background:var(--booking-overlay,rgba(15,23,42,.55));display:flex;align-items:flex-start;justify-content:center;overflow:auto;padding:5vh 16px;}' +
    '.wrap{position:relative;width:100%;max-width:860px;}' +
    '.x{position:absolute;top:14px;right:14px;z-index:2;width:32px;height:32px;border-radius:50%;border:none;background:var(--booking-bg,#fff);box-shadow:0 1px 5px rgba(15,23,42,.2);cursor:pointer;color:var(--booking-text,#334155);display:flex;align-items:center;justify-content:center;}' +
    '.x:hover{background:var(--booking-surface-muted,#f1f5f9);}' +
    '@media (max-width:560px){.ovl{padding:0;}.wrap{max-width:none;min-height:100%;}}';

  // The colour properties a popup takes over from its trigger (docs/ARCHITECTURE.md §15).
  // The accent pair is left out: the widget sets it per account from /public.
  // TestPopupThemePropsMatchTheList keeps this in step with the Go list.
  var POPUP_THEME_PROPS = ['bg', 'surface', 'surface-muted', 'text', 'text-muted', 'text-subtle',
    'border', 'overlay', 'danger', 'danger-bg', 'success', 'success-bg', 'warning', 'warning-bg',
    'info', 'info-bg'];

  // copyTheme sets on the popup host every --booking-* colour the trigger resolves, so a
  // site styles a popup with the same kind of rule as an inline widget, e.g.
  // `[data-calnode-popup] { --booking-bg: … }`. Empty values are skipped, which leaves
  // the popup on what it inherits from :root, or on its fallbacks.
  // color-scheme is copied only when a rule on the trigger itself sets it, i.e. when its
  // value differs from what the trigger inherits from its parent: the same value a host
  // rule on an inline widget would win with. An inherited value is left alone, so without
  // such a rule the popup keeps the palette's color-scheme (or none) exactly as before.
  function copyTheme(from, to) {
    if (!from || !from.isConnected) return;
    var cs = getComputedStyle(from);
    POPUP_THEME_PROPS.forEach(function (n) {
      var v = cs.getPropertyValue('--booking-' + n).trim();
      if (v) to.style.setProperty('--booking-' + n, v);
    });
    var parent = from.parentElement;
    var scheme = cs.colorScheme;
    if (parent && scheme && scheme !== getComputedStyle(parent).colorScheme) {
      to.style.colorScheme = scheme;
    }
  }

  // lang: optional explicit language override, same semantics as the inline
  // <calnode-booking lang=""> attribute — for popup mode there's no persistent element
  // to put it on ahead of time, so it's read off the trigger button instead (see
  // wirePopups) and forwarded here. window.Calnode.openPopup(slug, lang) also accepts
  // it directly for callers driving the popup from their own JS rather than a
  // data-calnode-popup button.
  // trigger: optional element whose --booking-* colours the popup takes over (the button
  // for data-calnode-popup; callers of window.Calnode.openPopup may pass their own).
  // theme: optional "dark" or "auto", the inline widget's theme attribute (read off the
  // trigger's data-calnode-theme). The popup host carries it too, with booking.css linked
  // into its shadow root, so the overlay and close button take the same built-in palette.
  // The trigger's colours are copied onto the widget as well: its own :host([theme]) rule
  // would otherwise replace the values it inherits from the popup host.
  function openPopup(slug, lang, trigger, theme) {
    var hostEl = el('div', {});
    hostEl.setAttribute('style', 'position:fixed;inset:0;z-index:2147483647;');
    copyTheme(trigger, hostEl);
    var sr = hostEl.attachShadow({ mode: 'open' });
    if (themed(theme)) {
      hostEl.setAttribute('theme', theme);
      sr.appendChild(el('link', { rel: 'stylesheet', href: BASE + '/booking.css' }));
    }
    sr.appendChild(el('style', { text: POPUP_STYLE }));
    var widget = document.createElement('calnode-booking');
    widget.setAttribute('slug', slug);
    widget.setAttribute('data-modal', '');
    if (lang) widget.setAttribute('lang', lang);
    if (themed(theme)) {
      widget.setAttribute('theme', theme);
      copyTheme(trigger, widget);
    }
    // This popup-chrome close button is created synchronously, before the inner
    // <calnode-booking> has fetched /public and resolved a locale, so it starts English.
    // The widget sets its own lang attribute once loaded (and has populated .i18n by
    // then — it assigns i18n first), so re-label off that mutation: a screen reader on a
    // Spanish booking then announces "Cerrar" rather than "Close". If the widget never
    // loads, the observer simply never fires and the English label stands.
    var close = el('button', { class: 'x', html: SVG_X, 'aria-label': 'Close' });
    new MutationObserver(function (_, obs) {
      if (!widget.i18n) return;
      close.setAttribute('aria-label', t(widget.i18n, 'close'));
      obs.disconnect();
    }).observe(widget, { attributes: true, attributeFilter: ['lang'] });
    var overlay = el('div', { class: 'ovl' }, [el('div', { class: 'wrap' }, [close, widget])]);
    function shut() { hostEl.remove(); document.removeEventListener('keydown', onKey); }
    function onKey(e) { if (e.key === 'Escape') shut(); }
    overlay.addEventListener('click', function (e) { if (e.target === overlay) shut(); });
    close.addEventListener('click', shut);
    document.addEventListener('keydown', onKey);
    sr.appendChild(overlay);
    document.body.appendChild(hostEl);
  }

  function wirePopups(scope) {
    (scope || document).querySelectorAll('[data-calnode-popup]:not([data-calnode-wired])').forEach(function (b) {
      b.setAttribute('data-calnode-wired', '1');
      b.addEventListener('click', function (e) { e.preventDefault(); openPopup(b.getAttribute('data-calnode-popup'), b.getAttribute('lang'), b, b.getAttribute('data-calnode-theme')); });
    });
  }
  if (document.readyState !== 'loading') wirePopups();
  else document.addEventListener('DOMContentLoaded', function () { wirePopups(); });
  window.Calnode = { openPopup: openPopup, wirePopups: wirePopups };
})();
