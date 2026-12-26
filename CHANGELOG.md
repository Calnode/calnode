# Changelog

All notable changes to Calnode are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/), and versions follow
[Semantic Versioning](https://semver.org/).

**Pre-1.0 note:** while Calnode is in the `0.x` series, a **minor** bump (e.g.
`0.1` → `0.2`) may include breaking changes to the API, schema, or config. Pin an
exact tag (`ghcr.io/calnode/calnode:0.1.0`) if you need stability between upgrades.
`1.0.0` will mark the point at which the API and schema are declared stable.

## [Unreleased]

### Upgrading

- **API break: `is_public` is gone.** Event types now expose `visibility`
  (`public` | `unlisted` | `private`) instead of the `is_public` boolean, in both REST and
  MCP payloads. An external client reading `is_public` will get `undefined` and must
  switch to `visibility`. Migration `00079` backfills `is_public = 0` to `private`, so
  event types that were unpublished stay unbookable — nothing becomes public by
  upgrading. A fourth value, `internal`, exists in the schema but cannot be set yet.

- **Back up the database before upgrading.** This release includes a migration (`00072`)
  that renames two columns on `bookings` and adds one. Migrations run automatically at
  boot, so the upgrade is the moment to want a restore point that predates it.

  - **Docker or Railway.** Take the backup deliberately rather than assuming a replica
    exists somewhere, and prove it restores while the app is still on the old version: the
    non-destructive drill in `DEPLOY.md` §6 restores to a scratch path without touching the
    live database. If you run without `CALNODE_ENCRYPTION_KEY`, also copy
    `/data/calnode.key`. The replica holds the database, not the key, and a restore without
    it will not start.
  - **NS8 module.** Run a module backup before pulling the new image. It captures
    `volumes/calnode-data` and `state/calnode.env`, which is where the encryption key lives.

  The migration has a down path that restores both column names and keeps the data, but a
  backup is the only safety net for anything that goes wrong between the migration running
  and your first check that existing bookings still look right.

  Migration `00073` also rebuilds `event_types` to accept the new `phone_outbound`
  location type (the same table rebuild as `00042`), which is one more reason to want that
  restore point.

### Added

- **Booking colours can be themed with CSS custom properties.** Every colour on the booking
  page, the manage page, the directory and the embed widget now reads a `--booking-*`
  property (`--booking-bg`, `--booking-text`, `--booking-border`, ...) whose fallback is
  the colour it had before, so nothing looks different until a site sets one. An embedder
  themes the widget with one rule, `calnode-booking { --booking-bg: ...; }`; a popup takes
  the colours of its trigger (`[data-calnode-popup]`) or `:root`, the hosted pages read
  them from `:root`. List and fallbacks in
  `docs/ARCHITECTURE.md` §15 (#321).
- **Two-factor authentication (TOTP) for the admin sign-in.** Opt-in per user under
  Settings, Profile, with any authenticator app, plus ten single-use recovery codes. Once on,
  the code is asked for after the password, after an emailed login link and after a password
  reset. Google and Microsoft sign-in rely on the provider's own second factor; API keys and
  MCP connections are unchanged. Every ten wrong codes in a row lock the code check, for
  15 minutes at first and doubling up to a day; recovery codes keep working meanwhile.
  If both the authenticator and the recovery codes are lost,
  `calnode reset-totp <email>` turns it off. The secret is encrypted with the vault key.
  Migration `00083` adds three tables and changes no existing one.
- **Phone or video on any online location.** "Let invitees choose a phone call" was limited
  to Google Meet and Teams. It now also works with a fixed video link (a self-hosted Jitsi
  room, say), Zoom and the built-in video. An event type that still has the option set from
  an earlier Meet or Teams location offers it on those locations too.
- **Booking metadata from the embed and the API, delivered in webhooks.** A booking can
  carry integration data such as UTM values, ad click ids or the landing page, so the
  embedding site's CRM can record where the lead came from. Send `metadata` (a flat JSON
  object of string values) with `POST /v1/bookings`, or set it on the widget:
  `<calnode-booking slug="intro" metadata='{"utm_source":"linkedin","utm_campaign":"q1"}'>`.
  Limits: 20 keys matching `^[a-z0-9_]{1,40}$`, values up to 500 characters, 4096 bytes in
  all; the API refuses anything else with a `400`, and the widget drops an invalid
  attribute with a console warning and still books. It is stored on the booking
  (migration `00082`, nullable), kept through reschedule, reassign and cancel, and sent
  only to webhooks that select the new `metadata` field, which is not in the default set,
  so existing webhook payloads are unchanged. The attendee never sees it: not on the
  booking or manage page, in emails, the dataLayer, MCP or the booking assistant.
- **Hide the "Powered by Calnode" notice.** A switch under Settings, Branding removes it
  from the booking, manage and directory pages and from the embed widget. It is shown by
  default, and emails are unchanged.
- **The default email notes are translated.** The four notes every new event type starts with
  (confirmation, cancellation, reschedule, reminder) are now sent in the recipient's language
  (English and German). A note the host has changed goes out exactly as written.
- **Release archives carry signed build provenance.** The release job now creates a
  [GitHub artifact attestation](https://docs.github.com/en/actions/how-tos/secure-your-work/use-artifact-attestations/use-artifact-attestations)
  (SLSA build provenance, signed through Sigstore) for the standalone `.tar.gz`
  archives, and attaches the bundle to the release as `calnode_<version>.sigstore.json`.
  `gh attestation verify` checks that an archive was built by `docker-publish.yml`
  in this repository from its release tag; the full command is in
  [DEPLOY.md](DEPLOY.md#standalone-binary).
- **German for the admin interface.** The SvelteKit admin now ships `de` alongside `en`
  and `fr` (`frontend/src/lib/i18n/de.json`, formal *Sie*, terse). Like every non-English
  catalogue it is a translation without a separate native review. Only English is bundled
  now; `fr` and `de` are fetched when selected, so an English admin no longer downloads
  them. The event-type preview's
  end time now uses a 24-hour clock for every non-English admin locale, not only French.
- **Dutch for the admin interface.** The admin now also ships `nl`
  (`frontend/src/lib/i18n/nl.json`, informal *je*, like the Dutch booking pages). Pick it
  in Settings → Profile → Preferences; a Dutch browser gets it by default. It is a
  translation without a separate native review.
- **Operator- and host-facing emails follow the configured fallback language.** The host
  notifications (new booking, cancellation, reschedule), the login link, password reset,
  team invitation and the email-settings test message now read their text from the booker
  catalogue in the operator's fallback language (`server_settings.fallback_locale`). With no
  fallback set, or English, the output is byte-identical to before. Attendee emails still
  follow the attendee's own locale.
  The new copy exists in English, German and Polish (Polish reviewed by a native speaker).
  Where the fallback language is another shipped locale (`fr`, `fr-CA`, `es`, `it`, `nl`,
  `pt`, `sv`, `el`), these emails mix languages: the greeting and field labels are
  translated, while the subject and lead sentence fall back to English until that locale
  adds the 22 new keys (`email_host_*`, `email_magic_*`, `email_reset_*`, `email_invite_*`,
  `email_test_*`, `email_link_paste`, `email_ignore_unrequested`). Before, they were English
  throughout.
- **Change feed for `GET /v1/bookings`: `updated_since` (+ `after_id`).** Returns every booking
  changed at or after an RFC 3339 instant, cancelled ones included, ordered by
  `(updated_at, id)`. Pass the last item's `updated_at` and `id` back as `updated_since` and
  `after_id` to resume without repeats or gaps. It combines with the existing filters and
  `limit`/`offset`. A poller no longer has to refetch the whole window and infer cancellations
  from bookings disappearing, and a webhook consumer can use it to catch up on missed
  deliveries. Migration `00075` normalises `bookings.updated_at` to whole-second RFC 3339 and
  hands it to triggers, so every change to a booking (payment transitions, meeting links,
  RSVPs included) now moves it.
- **Redirect after booking.** An event type can send the booker to a page of your own once
  a booking is confirmed (Event type → General, `redirect_url`), typically a thank-you page
  where site analytics count the conversion, optionally with `?booking_id=` appended. The
  booking page shows a "Continue" button and moves on after a moment, also after paying
  through Stripe. The embedded widget never leaves the host site: it offers "Continue" in a
  new tab instead. Only absolute `https://` URLs without credentials are accepted, checked
  when saved, when served and again in the browser. Migration `00077` adds the columns.
- **Delete a booking for an erasure request.** Owners and admins can now permanently remove a
  booking from the Bookings list (trash icon, confirmation dialog; `DELETE /v1/bookings/{id}`).
  It removes the booking with its attendees, answers, manage links and host assignments, plus the
  rows that name the person without a cascade: webhook deliveries and their queued jobs, reminder
  jobs, idempotency records, transcripts and notes. It sends no email and fires no webhook.
  Offered only where it is safe: an upcoming booking must be cancelled first (so the booker is
  told and the calendar event goes); paid bookings keep their record; recordings must be deleted
  first (they are files in object storage); and a cancelled booking whose calendar event removal
  is still pending is refused until the reconciler has removed it. A past meeting's event stays on
  the host's calendar, because removing it through the provider would email the guest; the
  dialog says so. Database backups keep the data until their own retention ends.
- **Intake answers in the host's booking email.** A per-event-type option (Notifications
  tab, `answers_in_host_email`, off by default) lists the attendee's answers to the intake
  questions in each host's new-booking email, and in the new host's email when a booking is
  reassigned, so the context is at hand before the call. Only hosts get them. The
  attendee's emails and the calendar event do not, because on Google, Microsoft and CalDAV
  the attendee sees the event description in their own invite. Migration `00076` adds the
  column.
- **German without du or Sie (`de-x-neutral`).** An opt-in wording variant of the German
  booker catalogue that addresses nobody: "Tag auswählen" rather than "Wählen Sie einen
  Tag". It is for operators whose own site is informal, where the formal widget stands out
  and an informal one would be wrong for everyone else. `de` is unchanged and stays formal.
  The variant is never offered in the language switcher or matched from `Accept-Language`;
  select it with `?lang=de-x-neutral` or `<calnode-booking lang="de-x-neutral">`.
- **"We'll call you" phone location (`phone_outbound`).** For phone calls the host places:
  the booking form asks the attendee for their number, required and validated, and the
  booking is stored as a phone booking with `tel:<number>`, so tap-to-call, the calendar
  event location and the emails work as they do for the existing phone option. No host
  number is needed on the event type. A missing or invalid number is refused rather than
  silently turning the call into an online meeting. The field is on the booking page and
  in the embed widget; the manage page has no booking form and shows the stored number
  like any other phone booking, and a reschedule keeps it.
- **`booking.reminder` webhook event.** Fires with each configured reminder, carrying
  `hours_before` in `data` whatever fields the webhook selected, so an external SMS or push
  sender can stay stateless while Calnode keeps owning scheduling, reschedules and
  cancellations. It passes the same checks as the reminder email (booking still confirmed,
  host's reminder notifications on). Its delivery ID is derived from the booking,
  `hours_before` and the meeting start, so a retried job does not deliver twice and
  `X-Calnode-Delivery` can be used to dedupe; a reschedule gets its own event.
- **`WEBHOOK_ALLOWED_CIDRS` for webhook receivers on a private network.** Webhooks still
  refuse private, loopback, CGNAT and ULA targets by default. This operator-only env var
  (empty by default, not an in-app setting) lists private networks they may reach, typically
  a receiver in a sibling container. The same rule applies when the URL is saved and when it
  is dialled. Link-local and cloud metadata addresses stay blocked whatever is listed. Only
  list networks you control: webhook payloads carry attendee details, so a listed range is
  trusted with that data. See `DEPLOY.md`.
- **Phone-number intake questions.** A new question type, Phone number, renders a `tel`
  input on the booking page and the widget, and stores the answer in international format
  (E.164, `+48600100200`) with what the attendee typed kept alongside (`raw_value` on
  `GET /v1/bookings/{id}/answers`). Each question can set a default country code, applied
  only to numbers typed without one: `600 100 200` becomes `+48600100200`, while
  `+44 20 7946 0958` keeps its own country. A number that can't be normalised is refused
  with a message naming the question, never stored as typed. Migration `00078` rebuilds
  `event_type_questions` to accept the new type (existing questions and answers are kept)
  and adds the two columns.

- **Next available time on the booking page.** A per-event-type setting, off by default,
  adds a button above the time list, such as "Next available: Wed, Nov 18, 10:00 AM", that
  opens that day. It is worked out from the free times only, walks forward month by month
  but never past `max_future_days`, and shows nothing when the availability check failed or
  was degraded, rather than implying there is none. It appears on the booking and reschedule
  pages and in the embed widget. Proposed in discussion #254.
- **Russian for the booker surfaces.** A `ru` catalogue for the booking page, manage page,
  embed widget, attendee emails and calendar invite: 177 of the 203 booker keys, above the
  80% floor, with a 24-hour clock. The 26 keys added later for operator-facing emails are
  not translated, so those fall back to English in a Russian instance. The contributor
  reports a native review; it is not independently verified, like every non-English
  locale here.

### Changed

- **German booker wording.** A booking is now *verschoben* (moved) rather than *umgebucht*,
  which reads as travel rebooking; a few other strings were made more idiomatic. The same
  changes are mirrored in `de-x-neutral`.
- **Booking outside availability through MCP (`skip_availability`).** A workspace owner or
  admin can pass `skip_availability` to the `create_booking` and `reschedule_booking` MCP
  tools to book, or move a booking to, a time the
  public calendar would not offer: outside the hosts' working hours, inside the minimum
  notice or beyond the booking window. It is for the appointment agreed on the phone that
  still needs its calendar event and confirmation. The double-booking check is not affected;
  a time that collides with an existing booking is refused either way, and so is a start that
  has already passed. Anyone else sending
  the flag gets an explicit error and no booking, as does the stdio transport, which has no
  user to record. The acting user is stored in the new `bookings.availability_override_by`
  column (migration `00080`), which is cleared again when a normal reschedule, by anyone,
  moves the booking into a regular slot. It is recorded only when it was needed: with the
  flag on a time that is bookable anyway, the column stays empty. For a round-robin event
  type this includes the case where the hosts within their hours are all taken: with the
  flag the booking goes to a rotation host outside their hours, and that is recorded. While a
  host within their hours is free, the rotation stays with them, also when the flag waived
  the minimum notice or the booking window. `reschedule_booking` now also says so when a
  target is refused for being outside availability, instead of reporting it as taken.
  MCP only: REST, the booking page and the admin UI do not
  accept the flag. Requested in #270.

### Fixed

- **Browser autofill can no longer get a real attendee rejected as a bot.** The hidden
  honeypot field on the booking page and in the embed widget is now read-only, which
  browsers skip when they autofill a form. (#33)
- **Time-of-day tabs no longer overlap.** In the three-column layout the slot column is
  narrow enough that longer labels (German "Nachmittag") ran into each other; the tabs now
  keep their label width and wrap onto a second row when they don't fit. (#274)
- The first account created in the browser is now the workspace owner. Before, it was only an
  admin, so the instance had no owner and roles could not be changed. Affected instances are
  repaired at the next start: the earliest active admin becomes the owner.
- **"Allow phone call" asks video or phone, and a phone call needs the number.** On a
  Google Meet or Teams event type with the phone option, the number was an optional field
  and leaving it empty meant "video", so an attendee who wanted a call but skipped the
  field quietly got an online meeting. The booking page and the embed widget now show an
  explicit choice, video by default; picking a phone call reveals the number field and
  makes it required. The choice is sent as an optional `location_choice` (`video` |
  `phone`) on `POST /v1/bookings`: `phone` with a missing or invalid number, or on an event
  type without the phone option, is refused with 400; `video` always books the online
  meeting and ignores any number sent with it. Requests without `location_choice` (API
  clients, MCP, a cached copy of the widget) behave exactly as before. `phone_outbound`
  event types ignore the field.
- **The host's calendar event now shows where to meet.** For a fixed video link or an
  in-person address, the event Calnode wrote to the host's calendar had an empty location;
  the link was only in the emails and the admin. Bookings made before the upgrade are not
  rewritten.
- **Reminders whose time has already passed are skipped, not sent at once.** A booking made
  five hours ahead with reminders at 24 h and 2 h used to get the 24-hour reminder
  immediately, next to the confirmation, as if the meeting were still a day away.
  A reminder more than five minutes late at scheduling time is now dropped, both when the
  booking is made and when it is rescheduled; the confirmation email covers that window.
- **Buttons and inputs in the booking UI now use the surrounding font.** Form controls
  take their font family from the browser stylesheet, so day cells, time slots and the
  confirm button rendered in the system font beside text in the page font. An embedder who
  set `calnode-booking { font-family: … }` got the brand font everywhere except on the
  controls. Sizes, weights and control heights are unchanged.
- **The embed widget's `lang` attribute accepts hyphenated locales.** The widget trimmed
  the attribute to its primary subtag before sending it, so `lang="fr-CA"` loaded France
  French. The attribute is now sent whole and the server falls back to the primary
  language when there is no exact match, so `lang="de-DE"` still selects German.
- **A confirmed booking is final on the booking page, the embed widget and the manage
  page.** After confirming, the booking page left its calendar clickable and re-enabled the
  submit button, which invited a second booking under a different email (the per-invitee cap
  cannot catch that). Now the calendar, month navigation, timezone and form stop responding,
  a second submit sends nothing (including a double click while the first is in flight), and
  a "Book another time" link starts over from a fresh page. The widget does the same without
  ever navigating the host page, and the manage page's rescheduled and cancelled screens no
  longer lead back to actions on a booking that has changed.
- **No reminder once the meeting has started.** A reminder job that ran late, after the server
  or the mail server had been down, still reminded the booker of a meeting that was under way or
  over. It now ends without an email and without the `booking.reminder` webhook, and so does one
  for a booking that is not paid yet.
- **Deleting a booking no longer reads three tables to the end.** Attendees, answers and webhook
  deliveries had no index on their booking, so each delete, and each look at a booking's
  attendees or answers, read the whole table. Migration `00086` adds the three indexes.
- **No calendar event for a booking that is not paid yet.** The calendar sweep created the event of
  a paid event type's booking five minutes after it was made, whether it was paid or not. The
  booker got an invite for a booking they had not paid for, and the payment then created a second
  event while the first stayed on the calendar. The sweep now waits for the payment. It also keeps
  away from a booking for five minutes after any change, not only after it was made, so it does not
  create a second event while a reassignment is creating one.
- **Moving a booking that is not paid yet tells nobody.** Rescheduling or reassigning one while the
  booker was still paying emailed them about a booking nothing had confirmed, queued reminders and
  sent `booking.rescheduled`. It is silent now; the payment sends the confirmation, for the time
  and the host the booking has by then.
- **A reassigned booking no longer stays on the old host's calendar.** The old host's event was
  deleted with a single call, and nothing remembered the event if that call failed or the server
  stopped first. Its deletion is now a job, saved together with the reassignment and retried up to
  ten times. Reassigning a booking to the host it already has changes nothing, so it no longer
  recreates the event and emails the booker again.
- **A calendar event is saved completely or not at all.** The id of a new event was written in two
  separate steps, and with the time limit of the calendar call, which a slow calendar could have
  used up. When a step was lost, the next sweep created the event a second time and nobody could
  remove the first. Both steps are one now, and an event that cannot be saved is deleted again.
- **The calendar follows a booking that moves at the wrong moment.** A booking rescheduled while its
  calendar event was still being created, or while an earlier move was still under way, could
  leave the event at the old time for good. The event's time is now compared with the booking's
  after each of these calls, and corrected.
- **A mail server or calendar that does not answer no longer takes the rest down.** Rescheduling,
  cancelling and reassigning gave all their work 30 seconds together, with the webhook and a
  reschedule's reminders at the end. A stalled mail server meant no webhook, no new reminders and,
  on a cancellation, calendar events that stayed until the next sweep. As for a new booking, the
  emails now come last, and the calendar and the emails have a time limit each.
- **A failed call no longer leaves the Zoom meeting of a cancelled booking behind.** The meeting was
  deleted with a single call, so after a failed one or a restart it stayed on the host's account
  and its join link kept working. The deletion is now a job, saved together with the cancellation and retried
  up to ten times. A meeting that was still being created when its booking was cancelled, or
  deleted after that, is deleted too.
- **The timezone picker offers the full IANA list.** Settings → Profile built its list from
  a short hardcoded set, so a timezone outside it could not be chosen. It now uses
  `Intl.supportedValuesOf('timeZone')` where available, with a fallback list that includes
  UTC and modern aliases; a stored value outside the list is kept and shown.
- **A CalDAV account reconnected with different username casing no longer forks.** The
  username is stored as typed, because a case-sensitive server treats a different casing
  as a different principal. Reconnecting with corrected casing now absorbs the old
  connection, its conflict/destination flags and its per-calendar choices, instead of
  leaving a dead account that still received free/busy REPORT requests.
- **A long event line no longer splits an accented letter or emoji.** Lines sent to a
  CalDAV server, and lines in the `.ics` invite attached to booking emails, are folded at
  75 octets, and a fold could fall inside a multi-octet UTF-8 character, which a strict
  client shows as replacement characters or refuses. A fold now moves back to the start of
  the character (RFC 5545 section 3.1). Fixes #336.
- **German strings for the phone options.** The video/phone choice, the "we'll call you"
  location and its telephone field showed in English on German pages.

## [0.14.0] - 2026-11-08

### Added
- **French for the admin interface.** The SvelteKit admin (`frontend/`) now has a
  lightweight i18n layer (`frontend/src/lib/i18n/`) with English as the source of truth
  and a complete French catalogue. The language is chosen in Settings → Profile (remembered
  in the browser) and falls back to the browser language, then to English. Dates and times in
  the admin follow that locale. Public booking pages and emails still use the existing
  booker catalogues; the LiveKit room stays English. The wording reads as native French
  rather than machine translation, but it has not had a separate review, so treat it like
  every other non-English locale here until a speaker confirms it.
- **Polish.** The booker-facing surfaces now ship a `pl` locale: booking page, manage and
  reschedule page, embed widget, the confirmation and reminder emails, and the calendar invite
  text. It is selected from `Accept-Language`, a `?lang=pl` override, or the operator's
  fallback setting, and the switcher lists it automatically. Like every non-English locale
  here it is a contribution rather than a reviewed translation, so the wording is worth a
  native check before it is advertised.

### Changed

- **Partial locale catalogues are allowed, so a language can be translated in stages.** A
  locale file no longer has to contain every English key before it can merge: a missing key
  falls back to English at lookup time (`Locale.T`). This was previously blocked by
  `TestAllLocalesHaveTheSameKeys`, which asserted exact set equality in both directions, so a
  half-finished locale was unmergeable and a volunteer had to produce all 169 strings before
  contributing anything. That is the practical reason community translations stall.
  A locale is now offered to visitors - language switcher, `Accept-Language` matching and the
  public API payload - only at or above `MinCoverage` (80% of the English keys), so nobody is
  served a mostly-English booking page by accident. Below the floor `?lang=<code>` still
  resolves, so whoever is translating it can check their work, and startup logs which locales
  are withheld and why. The unknown-key check survives as `TestLocalesHaveNoUnknownKeys`,
  since a key English does not have is always a typo, and the floor is pinned by
  `TestOfferedLocalesMeetCoverageFloor`. No shipped locale changes: all 11 are complete and
  remain offered.
- **The admin is usable on a phone.** Below the `md` breakpoint the sidebar becomes a drawer
  with a compact header. Focus moves into the drawer on open and back to the trigger on close,
  Escape and any navigation close it, `<main>` is inert while it is open, and content scrolls
  instead of clipping. On 0.13.0 the fixed 224px sidebar left almost nothing of a 390px
  screen and the wrapper clipped rather than scrolled, so every admin page was unusable at
  that width.
- **Documentation for translators.** `docs/i18n-glossary.md` fixes one term per concept per
  language, including the places where the booker and admin catalogues currently disagree.
  `CONTRIBUTING.md` explains how to add or extend a language, what the coverage floor means,
  and what passing tests does not prove. `make i18n-coverage` prints per-language coverage for
  both catalogues, and CI prints the same table.

### Fixed
- **Catalogue text is no longer rendered as HTML.** The report-issue dialog used `{@html}` on
  a catalogue string, which contradicted the catalogue's own rule and left a path where a
  future locale file could put markup, and therefore script, into an operator's admin session.
  It now renders the plain string. A new CI check fails if any call site renders catalogue text
  as HTML, or passes a key that does not exist in the English catalogue, which previously
  printed the dotted key on screen with every test still green.
- **SvelteKit 2.70.4**, the 2.x security release.

There are no database migrations in this release.

## [0.13.0] - 2026-11-03

### Added
- **Greek.** The public surfaces now ship an `el` locale: the booking and manage pages, the
  embed widget, the booking emails and calendar invite text. Locale resolution is unchanged,
  so it is chosen from `Accept-Language`, a `?lang=el` override, or the operator's fallback
  setting, and the switcher lists it automatically. Like every non-English locale here it is
  a contribution rather than a reviewed translation, so the wording is worth a native check
  before it is advertised.

### Changed
- **Dependency maintenance.** Go 1.27.3 build image, `modernc.org/sqlite` 1.61.0,
  `goose` 3.29.0, `x/crypto` 0.58.0, `x/text`, `x/image`, Svelte 5.57.3, Lucide,
  shadcn-svelte, Playwright and vitest-browser-svelte, plus the GitHub Actions majors
  (`setup-go` 7, `cache` 6, `codeql-action` 4, `upload`/`download-artifact` 7/8). No
  application behaviour changed, and there are no database migrations in this release.
- **The visual smoke tests run in CI.** They mount components in a real browser and assert
  computed styles, which is what catches a shadcn `data-state` that lost its variant remap.
  They were previously a manual step and had been skipped for these dependency bumps.
- **The release job can be rehearsed without a tag.** A `workflow_dispatch` with
  `dry_run=true` builds and runs the release steps, then stops before publishing, so a change
  to the release path is no longer first exercised by a real release.

## [0.12.0] - 2026-10-30

### Fixed
- **Microsoft calendars stop treating free and cancelled entries as busy.** Outlook's calendar
  view lists entries that leave the owner available: reminders, all-day holidays from
  subscribed calendars, cancelled meetings still on the calendar, and invitations that were
  declined. Calnode counted all of them, so a single all-day "free" entry could block a
  collective's whole day. None of those block now; tentative, busy, out-of-office and
  working-elsewhere still do, which matches Outlook's own scheduling assistant.
- **The notetaker enqueues jobs again.** Migration 00065 replaced the jobs table's full unique
  index with a partial one over live jobs, and SQLite only accepts a partial index as an
  upsert target when the `ON CONFLICT` clause repeats its predicate. The bare target matched
  no constraint, so every transcribe and summarize enqueue failed. A pending duplicate is
  still pulled forward to run now, a running job is left alone rather than run twice, and a
  finished one starts a fresh run.
- **Slots align to the host's wall clock, not the UTC epoch.** In a timezone offset by half an
  hour or 45 minutes, hourly slots started at :30 or :45 local, so a 09:00-17:00 day never
  offered 09:00; intervals that do not divide a day also drifted from day to day. Alignment
  now counts from local midnight on the lead host's clock, on one shared clock because
  collective and round-robin routing joins hosts on identical instants, and wall-clock
  arithmetic keeps the grid stable across DST changes.
- **A slow mail server no longer drops other hosts' calendar events or the webhook.**
  Post-booking work shared a single 30-second deadline, so a stalled SMTP server could spend
  it before the remaining hosts were handled. Reminders are queued first because they are
  durable and need no calendar, the calendar phase has its own budget, the webhook is
  enqueued after it on an uncancelled context so it still carries the minted link, and email
  runs under a separate budget.
- **Booking checks host calendars concurrently.** Hosts were read in sequence, so the budget
  covered one provider round trip per host and a multi-host event could fail with a calendar
  availability error. Checks now run concurrently and remain all-or-nothing, because a
  partial union would read an unchecked provider's meetings as free time.
- **Reassigning a booking moves the primary seat atomically.** The new host could end up with
  two seats on the same booking. The seat now moves in the same transaction as `host_id`, a
  legacy booking without a seat gets one, and reassigning onto an existing co-host returns
  409 instead of creating a duplicate.
- **Mail sent over SMTP carries `Date` and `Message-ID`.** Messages went out with only
  `From`, `To` and `Subject`. RFC 5322 requires an origination date on every message and
  expects a message identifier; some relays add what is missing, but not all do, and
  receiving servers and spam filters score mail without them as suspicious — so
  confirmations and reminders could land in spam. The identifier's domain comes from the
  configured sender address, falling back to the SMTP host when that address is unset or
  unusable. The Resend transport was unaffected; it sets both headers itself.
- **A plain `docker run` no longer loses stored credentials on restart.** The documented
  first install starts Calnode with no `CALNODE_ENCRYPTION_KEY`. With `BASE_URL` on
  `http://`, the vault treated that as development mode and generated an ephemeral data key,
  so every credential stored in the database — the SMTP password, Stripe keys, Zoom and
  LiveKit secrets, OAuth client secrets — became unreadable at the next restart, while the
  volume made the data look persisted. The only signal was the `BASE_URL` scheme, so a
  production deployment behind a TLS-terminating proxy (`BASE_URL http`, TLS at the edge)
  took the same silent path. A secret is now resolved before the vault opens: an explicit
  `CALNODE_ENCRYPTION_KEY` still wins and writes nothing, an existing key file beside the
  database is reused, and only a genuinely fresh install generates one, written `0600` with
  `O_EXCL` so two starts cannot overwrite each other. An empty key file is now an error
  rather than a cue to generate a replacement.
- **A restore that is missing the encryption key now fails instead of starting fresh over an
  encrypted database.** If the database already holds a wrapped data key but no key file is
  present, Calnode generates one and then refuses to start, because it cannot unwrap the
  existing data key — it never re-keys the data. The generated file is useless: replace it
  with the real key, or set `CALNODE_ENCRYPTION_KEY`, before retrying the restore.
- **An NS8 module release can no longer mix architectures.** The module build pushes each
  architecture to a fixed staging tag (`:build-amd64`, `:build-arm64`) and then assembles the
  multi-arch index from them. The workflow's concurrency group included the git ref, so a
  push to `main` and a release tag — which are cut seconds apart — ran concurrently and
  overwrote each other's staging images, publishing a manifest whose amd64 and arm64 came
  from different releases. This is exactly what happened while cutting 0.11.2: `:edge`
  carried amd64 from the tag (app `0.11.2`) and arm64 from `main` (app `edge`). The release
  tags themselves were coherent; `:edge` was rebuilt. All module publishes now share one
  concurrency group and serialise, with `cancel-in-progress` off so a release build cannot be
  cancelled by an unrelated push. The post-publish architecture assertion is what caught it
  and remains in place.

### Changed
- **The encryption key is persisted beside the database, and must be backed up with it.**
  When Calnode generates the platform secret itself it writes `calnode.key` next to the
  database (`/data/calnode.key` in the container). Litestream replicates the database, not
  that file, so the two must be kept together: restoring the database alone will not start.
  Deployments that set `CALNODE_ENCRYPTION_KEY` in the environment are unchanged and write
  no key file.

### Added
- **Admins can manage every event type, not just their own.** Until now only an event
  type's owner could edit or delete it; admins and the instance owner got the same
  read-only view as an assigned host. A shared round-robin event type owned by a shared
  account could only be changed by signing in as that account. Admins now get an
  *All event types* view (`GET /v1/event-types?scope=all`, ignored for members, like
  bookings' `scope=all`) with an Owner column, and can edit, duplicate and delete any
  event type, including its hosts and questions. The event type stays its owner's: the
  owner does not change, a copy belongs to the same owner, and a Zoom/Teams/Meet location
  without a link is still checked against the owner's connected accounts, not the
  admin's. Members and hosts see exactly what they did before. Event types in API
  responses gain `can_edit` and `owner_id`; `owned` keeps its meaning (the caller is the
  owner). Changes an admin makes to someone else's event type are logged.
- **The published arm64 image is now exercised on native hardware on every PR and every
  publish.** A new `arm64-smoke` job runs on an ARM runner, asserts the image and the
  container really are `aarch64`, checks the app serves over HTTP, and — the part that
  matters for this release — verifies the key file is persisted and that a restart unwraps
  the existing data key rather than generating a new one. On a publish it pulls the exact
  digest the build job produced, so it cannot pass against a stale tag.
- **Calendar invites can be left to your own system.** *Calendar invite → Sent by* gains a
  third choice, *Your own system*. Hosts still get the meeting, with its Meet/Teams link, on their
  own calendar, but the booker is not a guest there, so their calendar provider sends no
  invite, and Calnode attaches none to its emails. For setups that send their own
  confirmation and invite. It needs no email setup; if email is set up, the booker's
  confirmation, reschedule and cancellation emails still go out, without an invite.
  Existing bookings keep the way they were invited.
- **Bookings say how their invite was sent.** The booking JSON (`GET /v1/bookings`,
  `GET /v1/bookings/{id}` and the MCP tools) now includes `invite_delivery` (`calendar`,
  `calnode` or `none`), and webhooks can add it as a payload field. It is not in the
  default field set, so existing webhooks are unchanged.

### Upgrade notes
- **Back up before upgrading.** This release adds migration `00071`, which rebuilds the
  `invite_delivery` column on `bookings` and `event_types` because SQLite cannot alter a
  `CHECK` constraint in place. It is a table rewrite: milliseconds at ordinary data sizes
  (18ms against a small production database), but take a restore point first. The down
  migration maps `none` to `calnode`, so lowering the version after using the new mode is
  lossy for that value.

## [0.11.2] - 2026-10-28

### Added
- **Calnode now ships as a standalone Linux binary, not only a container image.** Every
  tagged release also publishes `calnode_<version>_linux_amd64.tar.gz` and
  `calnode_<version>_linux_arm64.tar.gz`, with `checksums.txt` and the licence, on the same
  GitHub release as the images. Each archive is the exact executable that is inside the
  corresponding image: statically linked, with the admin UI and the IANA timezone database
  compiled in, so it needs no Go, Node or Docker on the host. It is the same build, so the
  binary and the image cannot drift apart. Two things to know before using it: the archive
  does **not** include Litestream, so setting `LITESTREAM_REPLICA_URL` alone starts neither
  backups nor restore — arrange backups separately or use the container — and the host needs
  a CA certificate store for outbound HTTPS.

### Fixed
- **Reminder emails show the workspace logo and banner again** (#168). Confirmations,
  cancellations and reschedules had always displayed them, but reminders did not: the worker
  built the email from `server_settings` directly and skipped the relative-to-absolute step
  the handler performs, leaving `<img src="/branding/logo?v=…">`. Mail clients cannot resolve
  a relative path, so the logo disappeared and the banner never loaded at all. The cause was
  structural — the branding helpers were methods on the HTTP handler, which a separate
  package cannot call — so the brand identity now lives in `internal/branding` and both
  senders use it.
- **The booking page no longer pushes host avatars into the calendar** (#169). With several
  hosts the info panel drew every face, and six hosts overflowed the 240px panel border into
  the calendar column. At most three faces are drawn now, matching the "Wynne, Bob, Cara &
  3 others" wording that already named only three, with a `+N` chip for the rest. Applied to
  both surfaces that draw faces, the booking page and the embed widget.
- **ChatGPT and other MCP clients that require protocol `2026-07-28` can discover the
  server** (#171). `/mcp` answered `server/discover` with supported versions ending at
  `2025-11-25`; a client that asks for the newer version and does not fall back stopped at
  action discovery. The cause was transport mode rather than the SDK, which already knew the
  version but only offers it on a stateless transport. Calnode holds no MCP session state —
  every request is authenticated independently — so the transport is now stateless. Clients
  that negotiate down were never affected.

### Changed
- **Container images build roughly five times faster, with no emulation** (#165). The
  multi-arch build compiled both the frontend and the Go binary under QEMU for arm64, which
  took 11-13 minutes and occasionally hung until the job's six-hour timeout. Neither stage
  needed emulation: the frontend output is architecture-independent and CGO is disabled, so
  both now build on the build platform and Go cross-compiles to the target. A release build
  fell from about 700-800s to about 160s, and the job now has a 60-minute ceiling so a hang
  fails visibly instead of holding for six hours.
- **Security scanning runs on pull requests, not only after merge** (#164). `govulncheck`,
  `gosec` and `gitleaks` ran only on push to `main`, weekly, and manually, so the Go standard
  library advisory that broke the clean-scan claim was already on `main` before anything
  reported it. They now run on every pull request. The OpenSSF Scorecard job is gated to
  `main`, since it refuses any other ref and was producing a red result that meant nothing.
- **Merged pull requests are no longer locked** (#161). The CLA action's default locks every
  merged PR, which silently blocks any later comment or bot action and made a healthy review
  run look broken. The signature record is the committed `cla.json` ledger, which the action
  only ever appends to, so the lock was protecting a duplicate; a new CI check now fails any
  pull request that removes an already-signed contributor.
- **The Go toolchain is 1.26.10** (#163), closing GO-2026-6809 in `crypto/x509`. The
  vulnerability was reachable through the SMTP transport's TLS dial.

### Fixed (NS8)
- **A cloned NS8 instance releases the source's hostname** (#157). The core clone copies the
  volumes and `state/`, which meant a clone arrived holding the original hostname but with no
  route of its own — the route belongs to the source instance — and configuring it with that
  hostname was refused because the source still answered for it. The clone now comes up
  unconfigured, exactly like a freshly added instance, and keeps its encryption key: dropping
  that would have left it with a database it cannot decrypt.
- **The NS8 install guidance no longer claims `:latest` is amd64-only** (#156). Since 0.11.1
  it is a genuine multi-arch index, so pinning a version is recommended for reproducibility
  rather than because `:latest` fails on a Pi.

## [0.11.1] - 2026-10-16

### Fixed
- **Deleting an event type with bookings in its history explains itself.** Calnode
  refuses to delete an event type that has bookings, including cancelled ones, so the
  booking history stays intact — but it answered with a generic "internal error" instead
  of saying so. SQLite reports a constraint declared `ON DELETE RESTRICT` under a
  different code than the default, and Calnode only recognised the default, so every
  delete that hit this guard fell through to a server error. You now get the actionable
  message, and "deactivate it instead" is what it says to do.
- **Round-robin booking no longer picks a host who is unavailable** (#146). A rotation
  booking could assign a host who cannot take the slot; such a host is now skipped.
- **The dashboard stops advertising events you have switched off.** "Your booking links"
  listed archived and deactivated event types. They still answer their booking URL, so the
  list read as live and invited bookings for meetings you had turned off.
- **NS8 module images publish for both architectures.** The release step assembled the
  multi-arch manifest from the runner's local container storage, which on the release
  runner did not contain the images it had just built, so no module release has ever
  published a correct multi-arch image. Arches are now read from the registry, where the
  build already put them. Releases are additionally gated on what actually reached the
  registry — architecture, the `org.nethserver.images` label, and that the app image the
  label names is itself multi-arch — so an amd64-only publish fails the build instead of
  shipping quietly.

### Changed
- **NS8 install docs state what `:latest` really is.** The NethServer module's `:latest`,
  `:0.10` and `:0.10.1` are one amd64-only build: fine on amd64 nodes, and it fails on
  arm64 (a Pi 5, for example). That release predates multi-arch publishing, so each
  architecture was pushed straight onto the public tags. `:edge` is correct on both. The
  docs also say plainly that arm64 has only been exercised under CPU emulation, not on
  real hardware.

## [0.11.0] - 2026-10-15

### Added
- **Directory pages can list event types in a deliberate order.** Set *Directory order* on
  an event type and public person and team pages sort by it, so the meeting you want booked
  first is the one a visitor sees first. Lower numbers come first, equal numbers sort by
  name, and an event with no order set keeps its existing position.
- **Public pages and emails can carry your business branding.** Set once under Settings →
  Branding: a business name, a logo, a banner, and your Privacy and Terms URLs. Both images
  have an opacity control, and the logo's height is set for email (public pages scale it
  up). Applied to the directory, booking and manage pages, and to emails.
- **Calendar invites can come from Calnode instead of the host's calendar.** A new
  per-event-type setting, *Calendar invite → Sent by*. The default is unchanged: the host's
  connected calendar invites the booker, from the host's own address. Choose *Calnode* and
  the booker's invite comes from your workspace's email sender (Settings → Email) instead,
  so no host's personal address reaches them, and a team can book under one name. Hosts
  still get the meeting, with its Meet/Teams link, on their own calendar. Needs email set
  up. Existing bookings keep the way they were invited.
- **RSVP tracking for invites Calnode sends.** With Resend receiving set up (Settings →
  Email → RSVP tracking), a booker's Yes / No / Maybe is read from their calendar reply,
  shown on the booking, and sent as a new `booking.rsvp` webhook event. Calnode sets up the
  Resend webhook itself (manual steps as a fallback) and needs a full-access Resend API
  key. Each invite gets a private reply address, and an answer only counts when Resend
  verified it came from that booking's booker.

### Security
- **Go toolchain 1.26.9, and the Docker image builds with Go 1.27.2.** Both close 12
  published Go standard-library vulnerabilities that `govulncheck` reports as reachable
  from Calnode: GO-2026-6599 and GO-2026-6600 (`html/template`); GO-2026-6603,
  GO-2026-6610, GO-2026-6611, GO-2026-6612 and GO-2026-6617 (HTTP/2 in `net/http`);
  GO-2026-6605, GO-2026-6609 and GO-2026-6613 (`net/http`); GO-2026-6607 (`crypto/tls`);
  and GO-2026-6608 (`net/textproto`). `go.mod` moves from `toolchain go1.26.6` and the
  builder image from `golang:1.27.1-alpine`. No code or dependency change.

## [0.10.1] - 2026-09-29

### Added
- **NethServer 8 module (`packaging/ns8`).** Calnode ships as a one-click NS8
  app: host-based Traefik route with cluster TLS, SQLite on a persistent
  volume, generated encryption key preserved across reconfigures, and release
  tags that pin module and app to the same version. Preview-grade: installed
  and configured paths are covered by robot tests but no live node has run
  one end to end yet — see `packaging/ns8/README.md`.

### Fixed
- **Public booking lookup is now rate-limited.** `GET /v1/bookings/{id}` needs no
  auth by design (it carries no PII), but it was the one public route outside
  any rate limiter — an enumeration free-for-all. It shares the manage-token
  bucket now.
- **CalDAV connect failures no longer distinguish error classes.** Refused vs
  timeout vs TLS vs auth failures were surfaced verbatim to the member form, a
  usable LAN-scan oracle. The form returns one generic message and logs the
  detail server-side; timing side-channels are accepted as residual.
- **CalDAV no longer sends Basic credentials on cross-origin redirects.** A
  redirect to another origin now drops the Authorization header instead of
  forwarding the app password to a server the user never configured.
- **A short `GOOGLE_CLIENT_ID` no longer panics at boot.** The startup log
  sliced the first 20 characters unconditionally; unset-or-short values
  crashed the process instead of logging the usual "not configured" warning.
- **Video room explains host takeover instead of silently dropping controls.**
  Sharing the host link lets anyone take over as host, and the demoted side
  just lost its controls with no explanation. Host-link holders are now warned
  pre-join not to share it, and a demotion names who took over with a reclaim
  hint for owners.

## [0.10.0] - 2026-09-27

### Security
- **Moving or cancelling a CalDAV booking no longer sends another account's app password
  to the server holding the event.** A host can connect several CalDAV accounts, and
  rescheduling or cancelling authenticated as whichever account was the destination at
  the time, not the one the event was written to. After a host moved their destination
  from an account on one server to an account on another, every reschedule or cancel of
  an older booking sent the new account's username and app password to the old account's
  server. A server that refused them left the calendar unchanged and the reconciler
  retried, sending them again every sweep for a cancelled booking and until the end time
  for a moved one. A server that answered 404 instead was taken at its word: the event
  counted as already gone and stayed where it was.

  Update and cancel now authenticate as the account that holds the event, found from what
  the booking stored: the calendar recorded at creation, or failing that the connected
  calendar whose URL contains the event's URL (same scheme, host and port). If no single
  account can be established, nothing is sent, and the reconciler logs one warning and stops
  retrying that event rather than refusing it again every sweep; the event stays where it
  is. Hosts who moved a
  CalDAV destination between accounts on different servers should consider rotating the
  app password of the account they moved to.
- **A booker's email address is validated where it enters, and is never written into an
  email header unparsed.** The `To:` header was the one header field assembled from
  caller-supplied input with no encoder in front of it: `buildRaw` parsed each recipient
  with `net/mail` and, when that failed, appended the raw string anyway, so a CR/LF inside
  an address would have ended the `To:` line and started a header of the sender's
  choosing. Subject and the `From` display name already go through `mime.QEncoding`
  (which renders CR/LF as `=0D`/`=0A`) and attachment filenames through `%q`.

  Not exploitable as shipped: `Send` issues `c.Rcpt(to)` before `DATA`, and `net/smtp`
  runs `validateLine` inside `Rcpt`, refusing any CR or LF - so a CRLF-bearing address
  aborted the exchange at `RCPT TO` and never reached the body. That protection is
  incidental, lives one call away in the standard library, and covers only this
  transport. `buildRaw` now refuses an unparsed address (and an empty recipient list)
  outright, returning `mailer.ErrInvalidRecipient` before anything is dialed; the
  rejected value is kept out of the error, which is logged.

  The public booking paths validate at intake rather than relying on the mailer: the REST
  handler (`POST /v1/bookings`) answers 400 "email must be a valid email address", and
  the shared core behind the conversational assistant's `book` tool and the MCP
  `create_booking` tool checks the address before it persists anything. Both store the
  parsed bare address, so a pasted `Bob <bob@example.com>` is recorded as
  `bob@example.com` - a small deliberate behaviour change, matching what the hourly
  throttle, the per-invitee cap and the `To:` header already assume they hold.
### Added
- **Sign out everywhere.** `POST /v1/auth/sessions/revoke-all` ends every session you
  have except the one you asked from, so losing a laptop no longer means waiting out a
  30-day cookie. Pass `{"user_id": "..."}` and an admin can do the same for someone
  else: an admin may revoke a member, only the owner may revoke another admin, and the
  owner's own sessions can only be ended by the owner.

  It also revokes that person's MCP OAuth tokens, which is the part that makes it an
  offboarding tool rather than a convenience. A connected agent authenticates with a
  bearer token and not the session cookie, so ending the sessions alone would have left
  it holding exactly the access that was just withdrawn.
- **Canadian French (`fr-CA`) on the booker-facing surfaces.** A visitor whose browser asks
  for `fr-CA` now gets Canadian French rather than the France copy; `fr` and `fr-FR` are
  unaffected. It is the first regional locale, and a separate file rather than a fallback
  because the differences are real: `courriel` rather than `e-mail`, `reporter`/`report`
  rather than `reprogrammer`, `renseignements personnels` (the Quebec statutory term) rather
  than `données personnelles`, no space before `!` `?` `;` where France puts one, and CLDR
  itself spells July `juill.` here against `juil.` in France.

  ⚠️ **The wording is an unreviewed draft**, like every non-English locale in this
  repository: the structure is verified by the same three guards (same keys, printf-verb
  parity, date tables cross-checked against CLDR), but no native Canadian French speaker has
  read the copy. Corrections are welcome and easy to merge — see CONTRIBUTING.

- **`FRAME_ANCESTORS`: embed the admin UI in your own console.** Space-separated origins
  (`https://console.example.com 'self'`); when set, `/admin/` sends
  `Content-Security-Policy: frame-ancestors <list>`. The public booking pages are
  untouched and still deny framing outright — this is about the console, not the pages
  that take card details.

  Two deliberate refusals. An entry that is not `https://host[:port]` or `'self'` stops
  the app booting rather than being ignored, because a browser drops a source list it
  cannot parse, which would leave the admin UI *more* embeddable than the setting being
  unset. And no `X-Frame-Options` is sent beside it: that header has no allow-list form,
  so the only value it could carry is `SAMEORIGIN`, which browsers honour instead of the
  CSP and would break the embedding this exists for.

- **Per-person and team booking pages.** A handle set in profile settings buys
  `/u/{handle}`: every public, active event type the person owns or hosts, with
  duration, location and price per type. Teams get `/team/{slug}` with their types
  plus a member roster linking to each member's page. Archived users 404, and handles
  are slugified, unique, and cleared by blanking the field. Answers
  [#94](https://github.com/Calnode/calnode/issues/94).
- **Custom-hours date overrides take several blocks.** A date override used to hold a
  single window while weekly rules take as many as you like, so a split day (open
  morning and afternoon around a mid-day appointment) had no honest expression. Dates
  now hold any number of custom blocks; a blocking override replaces the customs on
  its date, an exact duplicate still 409s, and the list flags blocks that overlap
  and merge. Answers
  [#95](https://github.com/Calnode/calnode/issues/95).
- **SMTP through a separate relay address.** Some providers require the SMTP session
  to open against a relay host distinct from the mail domain: the relay address is
  now configured explicitly instead of derived. Thanks
  [@marijnbent](https://github.com/marijnbent) ([#65](https://github.com/Calnode/calnode/pull/65)).

### Fixed
- **SMTP email works with servers that offer AUTH LOGIN but not AUTH PLAIN.**
  Calnode previously used PLAIN for every authenticated SMTP connection, which
  failed against servers such as Microsoft 365 that advertise `LOGIN XOAUTH2`
  after STARTTLS. It now prefers PLAIN when offered and uses LOGIN otherwise.
  LOGIN requires TLS, and servers offering neither supported method return a
  clear error.
- **Rescheduling on the manage page works again.** Its slot list called an `esc()`
  helper that only ever existed on the booking page, so any day with availability
  threw before rendering and could not be rescheduled. The helper is now defined
  on both surfaces.
- **Removing a member no longer 500s on booking history, and no longer leaves
  their MCP tokens valid.** `booking_hosts.user_id` had no `ON DELETE` action;
  both it and the token tables now cascade. The upcoming-booking guard covers
  group seats too, and primary-host history (past or present) blocks with a 409
  naming reassignment instead of failing in SQL.
- **Cancelling a paid booking cannot double-refund.** The refund row is claimed
  with a conditional update before Stripe is called, the call carries an
  idempotency key, and a Stripe failure reverts the claim so a later cancel
  retries instead of silently keeping the money.
- **A lost confirmation email is retried once and then flagged, not just logged.**
  Confirmation sends get one retry; a final failure sets `confirm_failed` on the
  booking, surfaced on the booking JSON for follow-up.
- **The slots response says when its busy data is incomplete.** A provider outage
  used to read as free time while booking stayed fail-closed, offering slots that
  could not be sold. Slots now carry `degraded: true`, and all three booking
  surfaces show a warning.
- **Rescheduling or cancelling after a destination change acts on the provider that
  holds the event.** The booking stored which calendar its event was written to but
  not which provider wrote it, so a destination move handed old event ids to a
  provider that never issued them: silent orphans one way, endless reconciler
  retries the other. Each host event now stamps its provider at creation; updates
  and cancels prefer the stamp, then id recognition (CalDAV URLs), then the current
  destination for pre-stamp rows. Answers
  [#58](https://github.com/Calnode/calnode/issues/58).
- **The calendar picker no longer drops calendars past the first page.** Microsoft
  requested `$top=100` calendars once and Google `maxResults=250` once, so anything
  beyond silently vanished: unreachable for conflict checks and unchoosable as the
  destination. Both listings now follow `@odata.nextLink` / `nextPageToken` to the
  end. Answers [#59](https://github.com/Calnode/calnode/issues/59).
- **The Zoom setup text no longer promises that an unpublished app works for "your own
  team".** Zoom only lets users inside the Zoom account that owns an unpublished app
  authorize it, so a member with their own Zoom account was refused on a Zoom error page
  that Calnode never sees. Settings → Zoom now says so, and `DEPLOY.md` gains a Zoom
  section with Zoom's three ways around it (same account, beta sharing, publishing) and
  the link-only fallback that needs no Zoom app. Answers
  [#35](https://github.com/Calnode/calnode/issues/35).

- **A CalDAV event is moved or deleted even after the destination moves to Google or
  Microsoft.** The event was handed to the new destination's provider, which could not
  find an id it never issued, so the event stayed on the CalDAV calendar at its old time,
  or after its booking was cancelled. A CalDAV event id is the event's URL, which is now
  enough to route it back to the CalDAV provider whatever the destination is.
- **Microsoft calendars can be chosen as the one bookings are written into.** Since 0.5.0
  the calendar picker marked every Microsoft calendar "(read-only)" and disabled its Book
  option. The calendar list read Graph's `canEdit` but left it out of `$select`, so Graph
  never returned it and every calendar decoded as not writable. It is now requested, and a
  test fails if that request omits any property the response decodes.
- **Cancellations name who cancelled.** The bookings page sent a hardcoded "cancelled by
  admin" reason that the server stored verbatim, so a member cancelling their own booking
  emailed as an admin cancel. The server now composes "Cancelled by {name}" from the
  authenticated caller and ignores the client string; booker manage-link and system
  cancels keep their own reasons. Answers
  [#90](https://github.com/Calnode/calnode/issues/90).
- **The dashboard lists every booking link instead of crowning one.** With several event
  types it showed a single "Your booking link" pointing at whichever came first. One
  event type keeps the single-link box; several render a per-type list with names, copy
  buttons, and the profile page link once a handle is set. Answers
  [#93](https://github.com/Calnode/calnode/issues/93).
- **A rescheduled LiveKit meeting gets fresh join links.** Room names are stable but the
  signed URLs expire past the meeting end, so rescheduling past the original date left
  every stored link dead. Reschedule now re-mints both links on the same room with an
  expiry past the new end before the emails go out. Answers
  [#98](https://github.com/Calnode/calnode/issues/98).
- **A second Microsoft account no longer replaces the first.** Entra tenants omit the
  `preferred_username`/`email` claims by default, so the account identifier came back
  empty and saving the new connection deleted the old one. Calnode now requests the
  `profile` and `email` scopes, falls back to the stable `tid:oid` pair, and refuses the
  connection with an actionable error rather than storing an empty dedup key. Answers
  [#99](https://github.com/Calnode/calnode/issues/99).
- **External calendars are rechecked before a booking is created.** Availability was
  computed, then the booking was written without re-reading the providers, so an event
  landing in the gap double-booked. Creation now rechecks and fails closed with
  provider failures distinguished. Thanks
  [@marijnbent](https://github.com/marijnbent) ([#66](https://github.com/Calnode/calnode/pull/66)).

## [0.9.0] - 2026-09-10

### Added
- **Duplicate an event type.** `POST /v1/event-types/{slug}/duplicate`, and a Duplicate
  action on each row of the event-types list. Closes
  [#17](https://github.com/Calnode/calnode/issues/17).

  The copy carries everything that hangs off the original - intake questions, host
  assignments, event-type-specific availability rules, the reminder schedule, and the
  custom email subjects and notes - as a single transaction, so a half-built copy can
  never be left behind. It is created inactive, under a generated `<slug>-copy` (then
  `-copy-2`, `-copy-3`, …) slug, and keeps `price_cents`/`currency` verbatim: zeroing a
  copied price is how a paid meeting quietly starts selling for nothing. Bookings are not
  copied.
- **Empty days and minimum-notice gaps now explain themselves** on all three booking
  surfaces (booking page, manage/reschedule page, embed widget). Closes
  [#20](https://github.com/Calnode/calnode/issues/20).

  A day with nothing on it names the day, and the host when the event type has exactly
  one, instead of the bare "No available times." that never said whether another day would
  help. And when `min_notice_minutes` is what removed the nearest starts, the surfaces say
  so rather than leaving the visitor to guess - the most common "why can't I see those
  times".

  The engine decides that, not the front ends: `GET /slots` gains
  `min_notice: {minutes, dates}` listing the booker-local days the policy actually cost
  something. A start that is simply in the past, one a booking took away, and one no host
  pool could satisfy are all excluded, so the explanation never appears attached to the
  wrong cause. Three new/changed keys in all eight locales.

### Fixed
- **Constraint violations are recognised by SQLite's error code rather than by its
  English message.** Thirteen call sites asked `strings.Contains(err.Error(), "UNIQUE
  constraint failed")`, and SQLite reports a PRIMARY KEY collision
  (`SQLITE_CONSTRAINT_PRIMARYKEY`, 1555) with that exact message while giving it a
  different code from an ordinary unique violation (`SQLITE_CONSTRAINT_UNIQUE`, 2067).
  The text could not tell the two apart, so nothing that needed to distinguish them
  could.

  `db.IsUniqueViolation`, `db.IsCheckViolation` and `db.IsForeignKeyViolation` answer
  from the driver's code, falling back to the message only for an error that arrives
  without its driver type still attached. A driver error whose code does not match is a
  definite no rather than a fall-through, so an error cannot be classified by whether
  its text happened to contain an English phrase.

  Each class is provoked against the real schema in a test rather than constructed by
  hand, including the primary-key case, which is the one a code match written from the
  message alone would get wrong.

- **`TRUSTED_PROXY_CIDRS`: per-IP rate limits that work behind a CDN.** Rate limits key
  on the TCP peer, which is right for a directly-reachable instance and useless behind a
  fronting CDN, where every visitor arrives from the same handful of addresses and shares
  one bucket. List the networks you control, a fronting CDN's own ranges included, and
  the client IP is taken from `X-Forwarded-For` walked right to left past those hops.

  Nothing changes if you do not set it: a header from a peer you have not listed is still
  not read at all, because it is a value the client chose. Within the header the *leftmost*
  entry is likewise client-chosen, so the walk stops at the rightmost address one of your
  proxies actually observed, and a malformed hop ends the walk on the peer rather than
  being stepped over. Repeated `X-Forwarded-For` field lines are joined in order rather
  than only the first being read, so a client's own line in front of a proxy that adds a
  second one cannot hide the hop that matters. Single-value vendor headers (`CF-Connecting-IP`, `X-Real-IP`,
  `True-Client-IP`) are never read, from any peer: the setting names networks rather than
  CDNs, and a plain reverse proxy in the list forwards whatever the client sent.

  Follow-ups on the above: the empty-day message keeps its call to action as well as
  naming the day ("No available times on Monday, 14 September. Try another date."), in
  all eight locales; the minimum-notice line gets its own `.notice-hint` style, a shade
  darker than the placeholder text it used to be indistinguishable from; and the notice
  gap is now computed only for callers that asked for it, so the MCP tool and the booking
  assistant stop paying for a presentation aid they never render.

- **An event type's booking link can be renamed until its first booking.** `PATCH
  /v1/event-types/{slug}` now accepts `slug`, and the editor exposes it as "Booking link".
  Refused with 409 once bookings exist, because by then the link is in circulation and
  somebody's manage link resolves through it. Mainly this is what makes a duplicate
  usable: it arrives as `<slug>-copy` and there was previously no way to give it a real
  name short of deleting and recreating it.

- **An event type can no longer be created in a state the editor refuses to save.** Three
  related fixes: creating one without a location defaulted to Zoom without checking whether
  the owner had connected Zoom (it now falls back to in-person, which needs nothing);
  `PATCH` validated the location whenever the request mentioned it, which the editor does on
  every save, so a stored value the current rules reject locked the operator out of every
  other field (it now validates only when the location actually changes); and the demo
  seeder wrote `link` with no URL, so a demo visitor's first edit failed on a field they had
  never touched.

### Removed
- `BookingLogic.bookableDayKeys` and `book.html`'s `bookableDates`, which were written in
  0.8.0 and never read by anything.

## [0.8.0] - 2026-09-03

### Added
- **Booked times can be shown struck through instead of hidden.** Off by default, and
  enabled per event type under Visibility. Requested in
  [#14](https://github.com/Calnode/calnode/discussions/14), tracked as
  [#19](https://github.com/Calnode/calnode/issues/19).

  For a public-hours use case - an intro call, a clinic, a tutor - a visibly busy
  calendar communicates demand, and an empty-looking list reads as "nothing here". It
  stays off by default because the slots endpoint is public and unauthenticated, so
  turning it on makes a host's booked hours legible to anyone with the link. That is a
  fair trade when the hours are already public and a privacy regression when they are
  not, so it is never inherited by upgrading.

  Only starts a booking or calendar conflict removed are shown. Times outside the host's
  working hours are never rendered, and times withheld by the minimum-notice rule are
  never shown as taken - nobody booked those, and saying so would corrupt the signal the
  feature exists to send. Booked times cannot be selected on any surface, and agents
  using the MCP tools or the booking assistant continue to see only bookable times.

  `GET /v1/event-types/{slug}/slots` gains a `taken` array for opted-in event types,
  absent otherwise. Event types gain `show_taken_slots` (migration 00057).

## [0.7.0] - 2026-09-03

### Added
- **Filter and page the bookings list.** The bookings page now filters by event type,
  host, team and status alongside the existing Upcoming/Past and Mine/All toggles, and
  pages through results 25 at a time instead of rendering everything at once. Requested
  in [#15](https://github.com/Calnode/calnode/discussions/15), tracked as
  [#18](https://github.com/Calnode/calnode/issues/18).

  `GET /v1/bookings` gained `event_type`, `host`, `team`, `status`, `when`, `from`,
  `to`, `order`, `limit` and `offset` query parameters, and its response now carries
  `total`, `counts` and the active `limit`/`offset` beside `items`. MCP `list_bookings`
  gained `team_id`, `limit` and `offset`, and returns `total`.

### Fixed
- **A running instance now reports which commit it is.** `/version` reported
  `commit: unknown` on every container, because the image is built from a copied
  source tree with no `.git` for the Go toolchain to read VCS metadata from. That was
  survivable while only tagged releases were deployed; it is not now that branch
  images can be, since those report `version: dev` and nothing else identified the
  build. The commit is stamped explicitly at build time instead.
- **Webhook deliveries are no longer kept forever.** Nothing ever purged
  `webhook_deliveries`, so on a busy instance the table grew for the life of the
  deployment, inside the SQLite file Litestream replicates offsite. The worker now
  sweeps finished deliveries after 30 days, alongside the five other tables it already
  purged. Only rows that reached `success` or `failed` are removed: a pending delivery
  still has a job pointing at it, and deleting one would turn a deliverable webhook
  into a permanent failure. The deliveries view only ever showed the 50 most recent, so
  nothing visible changes.
- **`status=cancelled` returned nothing, on every surface.** Both booking list queries
  hardcoded an exclusion of cancelled bookings and then filtered on top of that result,
  so asking for cancelled bookings could never match anything - including through the
  MCP tool whose own schema advertises `cancelled` as a valid value. There was no way at
  all to view a cancelled booking. An explicit status now replaces the default exclusion
  instead of being applied after it; omitting it still hides cancelled bookings.
- **Filtering by host missed the meetings that person attends but doesn't lead.** The
  host filter compared `bookings.host_id` only, while visibility has always counted a
  user as hosting a booking if they are the primary host *or* an assigned host. Group
  meetings someone was on were therefore invisible when filtering to them.

### Changed
- **Bookings are selected in SQL rather than in the browser.** `GET /v1/bookings` and
  MCP `list_bookings` previously loaded every booking the caller could see and then
  filtered and sorted the result in Go or in Svelte, running follow-up queries whose
  `IN` clause held every booking id returned, against a single-connection pool. Both now
  share one filtered, ordered, paginated query.
- **Indexed the bookings list.** The only indexes on `bookings` both led on `host_id`
  and were partial, so every listing planned as a full scan plus a temporary B-tree
  sort of the whole matching set to return one page. Paginating the API alone would
  have made the response smaller without making the work smaller. `(start_at, id)` and
  `(event_type_id, start_at, id)` (migration 00056) turn the page query into an index
  walk that stops at the limit. The Upcoming/Past counts are an aggregate and still
  scan by design.

## [0.6.0] - 2026-08-30

### Fixed
- **Slot interval is now configurable, and defaults to the meeting length.** Reported as
  "bookable timeslots are always 30 minutes apart regardless of duration" (#13). Interval
  and duration are deliberately separate settings - interval is how often a booking may
  *start*, duration is how long it *runs* - but the interval was not exposed anywhere in
  the admin UI, so every event type was stuck on the schema default of 30 unless you drove
  the REST API by hand. It now appears in the event-type editor, and new event types
  default it to their duration instead of a fixed 30, which was the wrong guess in both
  directions: a 15-minute event offered slots every 30 minutes, and a 90-minute one offered
  starts it could not honour. **Existing event types keep their stored value** until edited.
- `slot_interval_minutes` is validated on create and update. Slot generation refuses a
  non-positive interval, so a `0` previously left an event type with no bookable times and
  nothing explaining why.

### Added
- **The Connected apps page now shows the MCP connector URL, with a copy button.** It
  listed what was connected but never said how to connect anything: the only guidance was
  in the empty state, referred to "its URL" without showing one, and vanished once the
  first app was approved.

## [0.5.0] - 2026-08-26

### Fixed
- **"calendar connection not found" when choosing where bookings are written.** The
  destination endpoint looked the account up by its `calendar_connections` row id, but that
  id is recreated on every OAuth token refresh - and opening the calendar picker can trigger
  one - so a page loaded moments earlier held a dead id. Now keyed on the account identity,
  as the calendar endpoints already were.
- **Disconnecting a calendar could silently do nothing.** The same stale-id lookup, but its
  miss branch returned success, so the API answered `204` having deleted nothing and the
  account simply stayed on the page with no error. Now keyed on account identity, and a
  genuinely unknown account is reported rather than swallowed.
- **Disconnecting left the account's calendar selections behind.** `connection_calendars`
  has no foreign key on purpose (one would cascade-delete a user's selections on every token
  refresh), so disconnect flows have to clear the rows themselves - and none did, despite
  migration 00049 stating they did. Reconnecting the same address silently inherited stale
  picks, including a write target pointing at a calendar the user may no longer have.
- **The public booking page rendered blank for any event type with a dropdown
  question.** `book.html` built the dropdown's placeholder with `.T` inside the questions
  range, where the dot is the question rather than the page, so the template aborted
  partway through writing the response. The result was a **200 with correct headers and a
  truncated body**: everything up to the dropdown was present and the calendar, the slot
  picker and every script were silently missing, so the event type could not be booked at
  all. Introduced in 0.3.0 with the i18n work and not caught because no test rendered a
  select question.

## [0.4.0] - 2026-08-24

### Added
- **Email can now be delivered over Resend's HTTPS API instead of SMTP.** Set a Resend
  API key under Settings → Email and mail goes out over port 443. This exists because
  **several hosting platforms block outbound SMTP on their cheaper plans** (Railway below
  Pro among them) by dropping the packets rather than refusing the connection - which
  looks like a hang, then like a wrong password, and cannot be fixed by changing any SMTP
  setting. Ports 25/465/587/2525 are all affected and it is not provider-specific.
- The transport follows the credentials you supply: an API key selects HTTPS, otherwise
  SMTP, otherwise nothing. It does **not** probe and silently switch. Settings → Email
  badges which path is actually live, so filled-in SMTP fields are never mistaken for SMTP
  delivery, and "Remove key" switches back.

### Security
- **All three image uploads now check dimensions before decoding.** The 5 MB body limit
  bounds bytes on the wire, not pixels: a highly compressed PNG of 30000x30000 is a few
  hundred KB and decodes to gigabytes. Both the logo and banner endpoints now read the
  image header first and reject anything over 25 megapixels. The branding logo and banner
  are admin-only, but **the user avatar upload is not** - any authenticated member could
  send a ~160 KB file that decoded to hundreds of megabytes, and an out-of-memory kill
  takes down the process holding the single SQLite connection. It did not need a malicious
  user either: a genuine large camera photo is well under 5 MB compressed.

### Fixed
- Checkbox answers in the admin bookings list are matched liberally. Answers are
  canonicalised to `yes`/`no` on the way in, but rows created before that landed hold
  whatever the surface sent (the embed widget sent `Yes`), and a strict comparison rendered
  those as **No** - the opposite of what the guest ticked, which matters for consent
  checkboxes. Historic rows now display correctly without rewriting stored data.
- Branding uploads read the content-type sniff buffer with `io.ReadFull`. A short read
  could hand the sniffer a truncated prefix and reject a valid image.
- **A failed SMTP dial could hang for ~2 minutes.** `defaultSMTPTimeout` was applied only
  after the connection was established, so the dial itself fell back to the OS SYN-retry
  limit. Against a host that drops SMTP packets this stalled the background job queue,
  which shares a single SQLite connection, delaying every queued email behind it; the
  email test button also appeared to hang rather than fail.
- The email test button now explains failures instead of reporting "failed to send test
  email". An unreachable server names the platform-block possibility and points at the API
  key; a timeout after connecting points at the port/TLS mode; provider rejections are
  shown verbatim.

## [0.3.0] - 2026-08-20

### Added
- **Multi-language public surfaces (8 locales).** The booking page, the manage
  (reschedule/cancel) page, the embed widget, all four emails, the calendar invite
  title/description, and the conversational booking assistant are now translated into
  **English, Spanish, French, German, Italian, Portuguese, Dutch and Swedish**. The
  locale is negotiated from `Accept-Language` (so `de-AT` resolves to `de`), overridable
  by a footer language switcher (`?lang=`), with an operator-configurable fallback
  language in Settings → Branding for visitors whose language is not shipped.
- **The booker's locale is stored on the booking** (migration 00051), so later emails -
  reminders, cancellations, reschedule notices - arrive in the language they booked in
  rather than the language of whoever triggered the send. Host-facing sends stay English.
- **Editable assistant greeting** (migration 00052) and **fallback-language setting**
  (migration 00053).
- Adding a language requires **no code change** - dropping
  `internal/i18n/locales/<code>.json` in place is the entire task; the switcher, the
  fallback dropdown and the public API payload all read `SupportedLocales()`. See
  `docs/ARCHITECTURE.md` §23.

### Fixed
- Paid (Stripe) bookings always sent English email regardless of the language the booker
  used, because the confirmation query did not select the stored attendee locale.
- **Required checkboxes were not enforced.** A custom question of type `checkbox` marked
  required could be submitted unticked, on both the booking page and the embed widget.
  Now enforced client- and server-side, and the stored answer is canonicalised to
  `yes`/`no` instead of varying by surface.
- The public event-type endpoint returned language-dependent content without a `Vary`
  header, so a shared cache could serve one visitor's language to another.

### Notes
- **Non-English translations are LLM drafts without native review.** Structure is
  verified in CI (key parity, printf-verb parity, and a CLDR cross-check of the date
  tables against `Intl`); wording is not. Corrections via PR are welcome.
- The **built-in video room and the admin UI remain English-only.**

## [0.2.3] - 2026-08-18

### Security
- Bumped the Go toolchain from 1.26.5 to 1.26.6, closing 8 known stdlib CVEs
  (`net/http`, `encoding/xml`, `encoding/asn1`, `golang.org/x/net/idna`) that were
  reachable from Calnode's own code paths (CalDAV free/busy parsing, DB schema
  version checks, Zoom/Google HTTP clients).
- Bumped `golang.org/x/image` to v0.45.0, closing a VP8L (WebP) decode
  memory-exhaustion CVE (GO-2026-6222) reachable through the branding logo/banner
  upload endpoints, which accept WebP images.

### Added
- **Banner option on the Branding settings page.** Same upload/crop/opacity flow
  as the logo, shown full width below the logo (matching the email content
  container and the public booking form's width) on the booking page, manage
  page, and confirmation emails. Hidden entirely when not set; independent of the
  logo (either, both, or neither can be shown).
- A small link to the GitHub releases page in the admin sidebar footer, so
  self-hosted operators always have an easy way to check what version they're
  running against. The released Docker image now stamps its actual version at
  build time (`-ldflags -X buildinfo.Version=...`), which it previously didn't -
  every image, including past tagged releases, reported "dev".

## [0.2.2] - 2026-08-12

### Security
- **Fixed a LiveKit host-control leak.** For a booking held on a host's connected Google or
  Microsoft calendar, the calendar event added the attendee as a guest — and the provider then
  sent its own native invite email using that event's Location, which was the host's
  *privileged* join link. An attendee opening that invite (not Calnode's own confirmation email,
  which was never affected) got instant host controls in the room. CalDAV bookings were not
  exposed (its ICS never listed the attendee as a scheduling participant, so no native invite
  was ever sent). If you've run LiveKit bookings with a Google- or Microsoft-connected host
  before this release, treat any prior host links as having been shared more widely than
  intended.

### Fixed
- The SMTP mailer had no timeout past the initial connection — a stalled or misconfigured
  server (e.g. a port/TLS-mode mismatch) could hang a send indefinitely, surfacing in the admin
  UI as "Send test email" stuck on **Sending…** forever with no error. Now bounded to 30s (or
  the caller's own deadline, if shorter).
- `Settings → Google OAuth` now warns when the page is being viewed at a different domain than
  the server's configured `BASE_URL` — the usual cause of `redirect_uri_mismatch` after moving
  to a custom domain without updating `BASE_URL` to match.

### Added
- **Storage setup instructions.** `Settings → Storage` had a status badge but no real
  instructions for configuring the recording/backups bucket; now shows a full numbered guide
  (provider suggestions, exact env vars, including `LITESTREAM_ENDPOINT`/`REGION` which weren't
  documented anywhere before). `.env.example` documents the full `LITESTREAM_*` set for the
  first time, and the previously-undocumented `MICROSOFT_CLIENT_ID`/`SECRET`/`TENANT` set.
- `Settings → Video` now explains when meeting recordings need the storage bucket set up, with
  a link straight to `Settings → Storage`.
- The Recordings page's "no notes yet" message now says precisely which of the notetaker's three
  requirements (recording on, a Deepgram key, an LLM configured) is missing, instead of a
  generic message that only ever mentioned the first.

[0.2.2]: https://github.com/Calnode/calnode/releases/tag/v0.2.2

## [0.2.1] - 2026-08-12

Compliance and admin-UX polish.

### Added
- **AI-disclosure notice** on the booking-assistant chat panel ("Book by chat"), pinned above
  the conversation and visible before the first message, satisfying the EU AI Act's Article
  50(1) requirement that a person be told they're talking to an AI. Shown on both surfaces
  the assistant appears on: the hosted booking page and the embeddable widget.
- **Google and Microsoft now show up on the Calendar page even when unconfigured.** Previously
  an instance with no OAuth credentials for a provider simply omitted it from "Connect a
  calendar," with no indication it was ever an option. Each now renders a clearly-labelled
  "Not set up on this instance" row with a next step — a link to Settings → Google OAuth, or
  to the Microsoft setup docs.

[0.2.1]: https://github.com/Calnode/calnode/releases/tag/v0.2.1

## [0.2.0] - 2026-07-24

Adds per-account calendar selection and a set of admin-UX refinements from early user feedback.

### Added
- **Per-account sub-calendar selection.** Each connected account (Google, Microsoft 365, CalDAV)
  can expose several calendars; a per-connection **Manage calendars** picker chooses which are
  checked for conflicts, and free/busy honours the selection. Accounts connected before upgrading
  keep their existing behaviour (their bound calendar stays checked).
- **Out-of-office date ranges** in availability — block a multi-day span in one step.
- **Event-type archiving** with an Active / Archived filter, replacing outright deletion for
  event types you want to keep but hide.
- **Upcoming / Past filter** for bookings, keyed on the booking end time.
- Users can edit their own display name from the profile page.
- Calendar connections whose OAuth grant has been revoked or expired are now flagged
  **"Reconnect needed"** instead of surfacing a generic provider error.

### Changed
- Simplified the favicon to the plain logomark (dropping the rounded-square badge), matching
  the sign-in and invite marks.

### Fixed
- Corrected the Google OAuth redirect path in `.env.example`.

[Unreleased]: https://github.com/Calnode/calnode/compare/v0.2.2...HEAD
[0.2.0]: https://github.com/Calnode/calnode/releases/tag/v0.2.0

## [0.1.0] - 2026-07-23

First tagged, pinnable release. Calnode had already been running in production before
this tag — `0.1.0` marks the start of versioned releases and published, immutable
image tags (previously only `:latest` and commit SHAs existed).

Highlights of what ships in `0.1.0` (see the [README](README.md) for the full list):

- Event types, DST-correct availability, team routing (fixed / round-robin / collective / priority)
- Google Calendar, Microsoft 365 / Outlook, and CalDAV (iCloud / Fastmail / Nextcloud) — native free/busy + event write-back
- Sign in with Google / Microsoft, email + password, or passwordless magic-link
- REST API (88 endpoints) + API keys, HMAC-signed webhooks configured via API
- Native **MCP server** compiled into the binary (stdio + Streamable HTTP; OAuth 2.1)
- **Conversational booking** ("Book by chat"), BYO-LLM, off by default
- **Paid bookings** via Stripe Checkout (pay-then-book, auto-refund on cancel)
- **Zoom** (per-host OAuth) and **built-in video meetings (LiveKit)** — in-browser rooms, host controls, recording to your Litestream backup bucket, recording consent, and an AI notetaker (Deepgram transcript → LLM notes), consumable via MCP tools + webhooks
- Embeddable Shadow-DOM booking widget
- Envelope encryption at rest; SQLite WAL + optional Litestream point-in-time backup
- Multi-arch image (`linux/amd64` + `linux/arm64`)

[0.1.0]: https://github.com/Calnode/calnode/releases/tag/v0.1.0
