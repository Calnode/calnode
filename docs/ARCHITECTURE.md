# Calnode — Architecture

Status: living doc. The source of truth is the code; this explains how the pieces
fit and *why*. File references point at packages/symbols (`internal/...`). New to the
codebase? Start here, then see [CONTRIBUTING.md](../CONTRIBUTING.md) for build/test.

---

## 1. What Calnode is

A self-hostable scheduling/booking app (Calendly-style) shipped as a **single Go
binary**. The Go server embeds the built SvelteKit admin SPA at compile time and
also serves the public, server-rendered booking pages. Persistence is **SQLite**.
Primary focus: **self-hosting**; the longer-term direction is instance-per-tenant
managed hosting (foundational pieces — envelope crypto, host split, readiness gate —
are already in place; see §16).

One process, one file (`data/calnode.db`), no external services required to run
(SMTP and Google are optional integrations configured at runtime).

---

## 2. Topology — two frontends, one binary

Deliberate split (see CLAUDE.md):

| Surface | Tech | Served at | Why |
|---|---|---|---|
| **Admin app** | SvelteKit 2 SPA (Svelte 5, Vite 8, Tailwind 4, shadcn-svelte/bits-ui) | `/admin/*` | Rich, authenticated, many interactive pages → a framework SPA earns its weight. Embedded via `//go:embed all:build` (`frontend/embed.go`). |
| **Public pages** | Server-rendered Go `html/template` + vanilla JS | `/book/{slug}`, `/manage/{token}` | A booker clicking an email link should get instant first paint and a tiny payload — hand-written HTML beats shipping a framework runtime. |
| **Favicon** | single embedded `favicon.svg` | `/favicon.svg`, `/favicon.ico`, `/admin/favicon.svg` | One source (`frontend.FaviconHandler`) shared by all pages. |

Consequence/debt: two styling systems (Tailwind/shadcn in the SPA; hand-written
CSS in the Go templates). The two Go templates (`book.html`, `manage.html`) are
kept visually in sync by hand — `manage.html` mirrors `book.html`'s styles +
calendar/slot JS. **If you change one calendar, change both.**

Frontend is embedded at **compile time**. To see frontend changes in the running
app you must `pnpm build` in `frontend/` **and** rebuild/restart the Go binary
(`make build` does both). Restarting Go alone won't pick up new assets.

---

## 3. Process, config, startup

- Entry: `cmd/calnode/main.go`. Sibling CLI tools: `recover_key.go`, `rotate_key.go`,
  `reset_admin.go` (key escrow recovery, KEK rotation, admin reset).
- Config: `internal/config` — env-driven. Key vars:
  - `PORT` (3000), `DATABASE_URL` (`sqlite://./data/calnode.db`)
  - `BASE_URL` — identity host (OAuth callbacks, admin UI, invites)
  - `PUBLIC_BASE_URL` — booker-facing host (booking links, emails); defaults to BASE_URL. The split lets a tenant put the team on a custom domain (`book.acme.com`) while OAuth/admin stay on the identity host (see §16).
  - `CALNODE_ENCRYPTION_KEY` (platform secret / KEK input), `CALNODE_RECOVERY_SECRET` (escrow)
  - `SMTP_*` and `GOOGLE_CLIENT_ID/SECRET` (also settable at runtime in DB settings, which take priority)
  - `MICROSOFT_CLIENT_ID/SECRET` and `MICROSOFT_TENANT` (default `common`; use the
    multi-tenant `common` so any work/personal Microsoft account can connect/sign in)
  - `COOKIE_SECURE` (defaults true when BASE_URL is https)
- Startup (`internal/server/server.go: New`): open DB → run goose migrations →
  open keyvault (unwrap DEK) → configure mailer (DB settings override env) → start
  webhook/reminder **worker** → load Google creds (DB > env) → build one
  `calendar.Service` and **register every configured provider** (Google, Microsoft) →
  wire up the matching **OAuth login** providers (Google and/or Microsoft) → if any
  calendar is configured, **start the calendar reconciler** → register routes →
  return handler + a `drain` func.
- Ops endpoints: `GET /healthz`, `GET /readyz` (readiness gate), `GET /version`
  (build stamp from `internal/buildinfo`).
- Graceful shutdown drains the worker and in-flight requests before `db.Close()`.

---

## 4. Persistence (SQLite) — and the single-connection rule

Public person (`/u/{handle}`) and team (`/team/{slug}`) directories list public,
active event types by `display_order` ascending, then name and unique slug for
deterministic ties. The integer defaults to 0, preserving alphabetical order for
existing types. Owners can set it through event-type create/PATCH or the event
editor's Directory order field; negative values put an event ahead of the default
group. It applies wherever the event is listed and is retained on duplication.
It does not affect the admin event-type list or team member roster ordering.

- `internal/db`: opens SQLite with **`SetMaxOpenConns(1)`** + `SetMaxIdleConns(1)`,
  **WAL** journal mode, `busy_timeout=5000`. One writer connection by design.
- Migrations: **goose** SQL files in `internal/db/migrations/` (currently up to
  `00080`). Run automatically on startup. `ALTER TABLE DROP COLUMN` works, but the
  down path must re-add and backfill the column; prefer additive, nullable/defaulted
  columns.

### ⚠️ The single-connection gotcha (bit us once)

With one connection, **never run a query while a `rows` cursor from the same pool
is still open** (i.e. inside a `for rows.Next()` loop). The open cursor holds the
only connection; the inner query waits for a connection that never frees →
deadlock until context deadline, surfacing as a confusing `context deadline
exceeded` (not "database is locked"). **Pattern:** read the cursor fully into a
slice, close it, then loop. See `Handler.assignedHosts`, the calendar reconciler,
`Reschedule`. (Memory: `sqlite-single-connection`.)

Bonus property: because booking transactions serialize on the single connection,
the app-level overlap check reliably guards **all** hosts (not just the one the
partial unique index covers) — no TOCTOU between concurrent bookings.

### Data model (key tables)

- **Identity/authz:** `users` (+ `is_admin`, `is_owner`, `archived_at`,
  `archived_by`, plus prefs `time_format`/`week_start`/`date_format`, seven
  `notify_*` toggles, and auth columns `email_login`/`password_hash`/`provider`/
  `provider_id`), `sessions` (cookie auth), `api_keys` (SHA-256 hashed),
  `invite_tokens` (hashed, single-use). **There is no `auth_providers` table** —
  OAuth identity is columns on `users` (migration 00012).
- **Teams:** `teams`, `team_members` (with `routing_priority`).
- **Event types:** `event_types` (+ `routing_mode` — CHECK has **four** values:
  fixed | round_robin | collective | priority; `rr_strategy`; `max_active_bookings`
  (per-invitee cap, enforced); `seat_limit` (group/class — column exists but is
  **not enforced**); `team_id` — vestigial for routing; `visibility` — public |
  unlisted | private, with `internal` reserved (see Event-type visibility below);
  `answers_in_host_email`; `redirect_url` + `redirect_with_booking_id`),
  `event_type_hosts`
  (the host-roles table), `event_type_questions` (intake form),
  `event_type_reminders` (per-ET `hours_before`, UNIQUE).
- **Availability:** `availability_rules` (weekly), `availability_overrides` (dated).
- **Bookings:** `bookings` (primary `host_id`, `external_event_id`, status,
  `availability_override_by` - see §19, `metadata` - see §13),
  `booking_hosts` (every attending host + `is_primary` + per-host
  `external_event_id`), `booking_attendees` (organizer + invitees),
  `booking_answers`, `booking_manage_tokens` (PK is the hashed token; TTL is
  app-level, set by `IssueManageToken`, not a schema constraint).
  Note: `bookings.host_id` and `booking_hosts.user_id` carry **no ON DELETE
  clause** (NO ACTION), and `users.archived_by` is a bare TEXT column (no FK) —
  which is *why* member offboarding is archive, not delete.
- **Integrations/secrets:** `calendar_connections` (per-user OAuth tokens, encrypted;
  `provider` = `google`|`microsoft`, `is_destination`/`check_conflicts` roles, and
  `account_kind` work|personal from migration 00032),
  `server_settings` (a **singleton** row id=1 holding SMTP + Google creds —
  encrypted `smtp_pass_enc`, `google_client_secret_enc`), `crypto_keystore` (wrapped
  DEK + recovery escrow), `webhooks` + `webhook_deliveries`, `jobs` (worker queue).

All timestamps are **UTC**. Times are rendered in the host's / booker's local tz
at the edges only.

### Event-type visibility (migration 00079)

`event_types.visibility` replaced the old `is_public` boolean (#272, step 1). It is one
of `public`, `unlisted`, `private`. `internal` is allowed by the CHECK but rejected by
the API until optional authentication lands (#269, step 2).

- `public` is listed in directories and bookable by anyone.
- `unlisted` is not listed, but anyone with the link can book it.
- `private` is never listed and bookable by nobody.
- `internal` is treated as private on every public surface until step 2.

`internal/handler/visibility.go` is the single definition: `Listed()` (public only),
`PublicBookable()` (public + unlisted), `Bookable(authenticated)` (adds internal) and
`settable()` (excludes internal). `parseVisibility` fails closed: an unknown stored
value becomes private, never public. SQL that lists event types filters
`visibility = 'public'`; booking entry points must go through `loadBookableEventType`,
which applies `Bookable(false)` and returns 404 otherwise. Do not test the raw string
in a new path.

---

## 5. Security & crypto (envelope encryption)

`internal/keyvault` + `internal/secret`:

- A random **DEK** (AES-256) encrypts secret columns via **AES-256-GCM** (random
  12-byte nonce). The encrypted columns have grown with each integration — as of
  migration `00045`, that's **13 column instances across 4 tables**:
  `calendar_connections.access_token_enc` + `refresh_token_enc`,
  `zoom_connections.access_token_enc` + `refresh_token_enc` (its own table — Zoom is
  a meeting-link provider, not a calendar), `webhooks.secret_enc` (webhook signing
  secret), and eight `server_settings` columns: `smtp_pass_enc`,
  `google_client_secret_enc`, `zoom_client_secret_enc`, `llm_api_key_enc`,
  `stripe_secret_key_enc`, `stripe_webhook_secret_enc`, `livekit_api_secret_enc`,
  `stt_api_key_enc` (Deepgram). Migration `00083` adds a fifth table,
  `user_totp.secret_enc` (two-factor secrets, §6). Grep `_enc` across `internal/db/migrations/*.sql` for
  the current authoritative list — new integrations keep adding columns here.
- The DEK is stored **wrapped** in `crypto_keystore`, encrypted by a **KEK** =
  `Argon2id(CALNODE_ENCRYPTION_KEY)` — params **64 MiB / 3 iterations / 2 lanes**,
  16-byte salt; the wrap is AES-256-GCM. A second wrapped copy is escrowed under
  `CALNODE_RECOVERY_SECRET` — but **only if that env was set at first boot**.
- On startup the vault unwraps the DEK ("DEK unwrapped from keystore (primary)").
- CLI tools: `rotate_key` re-wraps the **same DEK** under a new platform secret
  (it does **not** rotate the DEK or re-encrypt columns); `recover_key` unwraps via
  the recovery escrow; `reset_admin` is a bcrypt password reset and `reset_totp`
  removes a user's two-factor enrolment (neither is part of the crypto subsystem).
- **Dev caveat:** with no `CALNODE_ENCRYPTION_KEY` and a non-https BASE_URL, the
  vault generates an **ephemeral per-process DEK** (so any persisted `*_enc` data is
  unreadable across restarts). Production (https BASE_URL) hard-fails without the key.

So the DB at rest contains only ciphertext + a wrapped key; losing the DB without
the platform/recovery secret doesn't expose secrets.

---

## 6. Auth, sessions, roles

- **API keys** (`cno_…`, **SHA-256**-hashed in `api_keys`) and **browser sessions**
  (cookie `calnode_session`, HttpOnly/SameSite=Lax/Secure-when-https, **30-day**,
  stored in `sessions`) both satisfy `RequireAuth` (`internal/handler/auth.go`).
  Note: a *present-but-invalid* API key is rejected outright — it does NOT fall
  through to the session path (confused-deputy guard).
- **Login paths:** **Google OAuth** (`/v1/auth/login` → `/v1/auth/callback`),
  **Microsoft OAuth** (`/v1/auth/microsoft/login` → `/v1/auth/microsoft/callback`),
  and **email+password** (`email_login` + bcrypt). Both OAuth flows are identity-only
  (Google `openid email profile`; Microsoft `openid email profile User.Read` — calendar
  access is a *separate* connection with its own scopes), share helpers in
  `auth_oauth.go` (`newOAuthState`/`verifyOAuthState`/`finishOAuthLogin`), map a user
  **by email**, and **cannot create users** (unknown email → `no_account`). Microsoft
  needs its own redirect URI registered in Azure (`/v1/auth/microsoft/callback`),
  distinct from the calendar one. (Magic-link login is also shipped —
  `POST /v1/auth/magic-link/request` + `GET …/verify`, `magic_link.go`, migration
  00040 — alongside password auth.) The actual user-creation path for non-first
  users is **invites** (`invite_tokens`), not OAuth self-registration.
- **Two-factor authentication (TOTP, `totp.go`, `internal/totp`, migration `00083`)** is
  opt-in per user and covers the sign-ins this instance checks itself. Password, magic link
  and password reset end in **`signIn`**, which creates either the session or, for an
  enrolled user, a five-minute **login challenge** (hashed in `login_challenges`, cookie
  `calnode_2fa` scoped to `/v1/auth/totp`). The challenge is not a session;
  `POST /v1/auth/totp/verify` exchanges it plus a code for one. ⛔ **A new sign-in path must
  call `signIn`, not `createSession`.** The paths that call `createSession` directly are
  Google/Microsoft (the provider's second factor applies), first-user and invite claim (the
  account is created in that request) and the demo (no enrolment).
  Codes are RFC 6238 SHA-1, 6 digits, ±1 step, and each time step is accepted once
  (`last_step`). Guesses are capped per account (on `user_totp`) on top of the per-IP limit:
  every tenth wrong authenticator code in a row locks the code check, 15 minutes at first and
  doubling up to a day, and logs a warning. A pending enrolment is discarded after ten. Enrolling needs the password again (without one, a sign-in from the last
  15 minutes) and ends the user's other sessions; turning it off needs a code; neither
  accepts an API key. Recovery codes are 50 random bits each, stored as an HMAC
  under the vault key; they cannot be guessed, so they also work while the code check is locked.
  Recovery without them: `calnode reset-totp <email>`. An admin setting a member's password
  does not remove the member's second factor.
- **CSRF:** cookie sessions are `SameSite=Lax` (blocks the classic cross-site write),
  plus a `SameOriginCheck` middleware (`internal/server`) that rejects a state-changing
  request whose Origin/Referer host ≠ the request Host — but only when the
  `calnode_session` cookie is present, so public booking, API-key, and manage-token
  requests are untouched. API-key auth isn't CSRF-able (custom header).
- **Roles:** Member / Admin / Owner. `is_owner` is additive over `is_admin`.
  Both `/v1/setup` and the browser claim make the first account the owner; `db.Migrate`
  gives an instance without one its earliest active admin.
  Owner-gated actions: grant/revoke admin, transfer ownership. Admins can cancel
  any booking, see all bookings, manage teams/members, and edit, duplicate or delete
  any event type (§14). Safe-removal + archive guards prevent orphaning.
- **Sign out everywhere** (`POST /v1/auth/sessions/revoke-all`, `session.go`). With no
  body it drops all of the caller's sessions **except the one that made the request** —
  "sign out my other devices", as distinct from `POST /v1/auth/logout`, which ends the
  current one. (An API-key caller has no current session, so for them every session
  goes.) With `{"user_id": "..."}` it is an offboarding tool, gated on the same tiers as
  `roles.go`: an admin may revoke a member, only the owner may revoke another admin, and
  the owner's sessions are reachable only by the owner. The actor's tier is checked
  *before* the target is loaded, so the 404 cannot be used to enumerate user ids.
  ⛔ It also deletes the target's rows in **`oauth_access_tokens`**, cutting off any MCP
  connector (§19) — those authenticate with a bearer token, not the session cookie, so
  revoking sessions alone would leave an agent holding the authority just withdrawn.
  Both deletes run in one transaction, so "revoked" is never half-true.
  This endpoint signs someone out; it does not offboard them. Offboarding is archive
  (next bullet), which ends MCP access on its own: the OAuth bearer check and the
  refresh grant both refuse an archived member. API keys
  (`cno_`) are deliberately left alone here, which is safe only because an archived
  member's keys are already refused (the key path in `auth.go`), so an offboarded
  member's keys stop working through archive, not through this endpoint.
- **Offboarding = archive** (`users.archived_at`), never hard-delete — preserves
  bookings, event-type ownership, team links. Archived ⇒ no login, hidden from
  lists, skipped in routing/slots, event types deactivated. Reversible (restore).
  "No login" holds on every auth path: sessions, API keys, and MCP OAuth bearers
  all filter on `archived_at`, and refresh grants are refused for archived users
  too — so archiving ends a member's agent access and leaves no usable
  credential material behind.
  Archiving is blocked while the member has upcoming (primary-host) bookings; a
  resolve-meetings flow makes the admin reassign/cancel each first.

---

## 7. Routing — the host-roles model

An administrator who owns an event can transfer it to an active required host with `POST /v1/event-types/{slug}/transfer`. The request supplies `expected_owner_id` and `new_owner_id`. Upcoming bookings prevent transfer. The event ID, slug, and historical booking hosts are preserved. Event-specific availability rules move to the new owner; global availability and calendar connections do not.

An event type owns a **host list** (`event_type_hosts`): each row = (user, role,
priority), role ∈ **required | rotation | optional**. The editor authors these
roles through **two plain questions** rather than a mode picker — *who can host?*
(just me / specific people) and, for people, *how are they staffed?* (rotate /
everyone attends). `routing_mode` is **derived** from the two answers, never set
directly (`frontend/src/routes/event-types/[slug]/+page.svelte`):

| Q1 | Q2 | `routing_mode` | Roles written |
|---|---|---|---|
| Just me | — | `fixed` | owner → `required` |
| Specific people | Rotate | `round_robin` | each → `rotation` (+ `rr_strategy`) |
| Specific people | Everyone attends | `collective` | each → `required`; per-person **Optional** toggle → `optional` (join-if-free) |

Everyone is `required` by default in the "Everyone attends" branch, so the common
case has no extra knobs; flipping a person to **Optional** is the only refinement.
The old "fixed host inside a rotation" combo (a `required` host alongside a
rotation pool) is no longer authorable from the UI — the engine still supports it,
but no editor path writes it.

**The one rule** — a slot is offered when: all `required` hosts free **AND** (if a
rotation pool exists) ≥1 rotation host free. At booking time the assignment is: all
required + one rotation pick (by strategy) + every free optional; always ≥1 attendee.

`rr_strategy`: `even` (least-loaded — fewest upcoming confirmed via this event
type; `leastLoadedHost`), `priority` (lowest priority number free first), `soonest`
(falls back to even at assignment — the slot is already fixed). Free rotation
candidates stay in priority order; `pickRotationHost` switches on strategy
(`internal/booking/service.go`).

Note: the `routing_mode` column actually carries **four** values — the schema also
defines a distinct `priority` mode alongside `fixed`/`round_robin`/`collective`
(ranked single-host) — though the two-question editor only ever writes the three in
the table; ranked selection within a rotation is expressed via `rr_strategy =
priority`.

Teams are just a one-click way to populate the host list; `event_types.team_id` is
vestigial for routing. The resolver (`resolveEventTypeHosts`) excludes archived
members.

---

## 8. Slot generation

Booking and rescheduling pages and the embed widget group the displayed starts into morning (before 12:00), afternoon (12:00–16:59), and evening (17:00 onward), in the selected timezone. Only groups with slots are shown. The time grid has no nested scrolling region. Taken slots remain disabled when the event opts to display them.

- Engine: `internal/slots/generate.go`. Input: `[]HostAvailability` (rules,
  overrides, busy intervals, **Role**), `EventConfig` (duration, interval, buffers,
  min-notice, max-future, `RoutingMode`), date range, booker tz, injectable `Now`.
- Computes per-host free windows per UTC day, intersects/subtracts busy, aligns to
  the slot interval, then `pickHosts` decides per-slot which hosts to surface:
  - `collective`: all hosts must be free → return all.
  - `round_robin`: every **required** (fixed) host free, **and** one free rotation
    host (priority order) → return required + the pick. No rotation pick available
    ⇒ not offered (kept consistent with booking-time assignment, which always needs
    a rotation pick).
  - `fixed`/default: the single host if free.
- **Slot interval is NOT the duration.** `slot_interval_minutes` is how often a booking may
  *start*; `duration_minutes` is how long it *runs*. They are deliberately independent, which
  is what lets a 45-minute meeting be offered on the hour. New event types default the
  interval to the duration (a fixed default of 30 was wrong in both directions: a 15-minute
  event offered slots every 30 minutes, a 90-minute one offered starts it could not honour),
  and the editor exposes it. **Existing event types keep whatever is stored** - the default
  only applies at create. Reported as issue #13, where the invisible setting looked like
  duration being ignored. `slots.Generate` rejects a non-positive interval, so both create
  and update validate it; a `0` would otherwise leave an event type with no bookable times
  and nothing explaining why.
- Handler: `internal/handler/slots_handler.go: GetSlots`. Resolves the host pool by
  mode (role-tagged), then loads each host's availability **concurrently**
  (goroutines) — the slow part is one Google free/busy round-trip per host, so
  parallelizing turns N sequential calls into ~one call's latency. DB queries
  serialize on the single connection (fast); only the network overlaps. Response
  includes a `hosts` metadata map (id→name/avatar) for rendering faces.
- **Busy** for a host = every non-cancelled booking they attend, via
  `booking_hosts` (NOT just `bookings.host_id`) — so a non-primary Group/fixed seat
  also blocks their availability and prevents cross-event double-booking.
- **Own-event exclusion (§6.2):** Calnode's own events also surface in Google
  free/busy, so the handler subtracts them (`slots.SubtractIntervals`) — the DB is
  the source of truth for Calnode bookings. The cut set is this host's bookings with
  a non-empty `booking_hosts.external_event_id` (any status). This de-duplicates
  confirmed bookings and, crucially, frees a slot whose booking was *cancelled* but
  whose Google event hasn't been deleted yet — without waiting for the reconciler.
- **Timezone boundary:** slots are generated per host-local day but bookings are
  stored UTC; a morning slot for a +UTC host maps to the previous UTC day. The busy
  fetch window is widened ±1–2 days so it isn't missed (regression-tested in
  `slots_busy_test.go`).

### Client calendar perf (book.html / manage.html)

- **Optimistic render:** the calendar paints immediately treating every in-window
  day as available/clickable; when the month's availability returns it re-renders
  to grey out only days with zero slots. No blocking on the network for first paint.
- **Month-slot cache:** the month-availability request already returns *every* slot
  for the month — it's cached grouped by day (`slotsByDay`), so clicking a day reads
  from memory (instant, zero extra requests). Falls back to a single-day fetch if
  clicked before the month load lands. Timezone change rebuilds the cache.

### Showing booked times ("taken" slots)

`event_types.show_taken_slots` (migration 00057, **default off**) opts one event type
into rendering already-booked starts struck through instead of hiding them. Requested
in discussion #14, issue #19.

- **Why it is opt-in.** `/slots` is public and unauthenticated, so this makes a host's
  booked hours legible to anyone with the link. Fair for a public-hours use case (an
  intro call, a clinic), a privacy regression for an instance fronting a team's internal
  calendars. Never inherited by upgrading; a test asserts the field is absent until
  chosen.
- **"Taken" is defined by difference, not by reason.** `slots.GenerateWithTaken` walks
  the range twice - once normally, once with every host's `Busy` ignored - and reports
  what the second pass offered and the first did not. This is correct for every routing
  mode with no special-casing, and it makes three mislabellings *structurally*
  impossible: a start outside working hours, one withheld by minimum notice, and one
  lost to a host pool that cannot satisfy the routing mode are absent from both passes
  and cancel out. Greying a slot asserts "somebody booked this", so saying it about a
  time the host does not work would mislead the booker and expose the working day.
  Buffers *do* count as taken; the start really is unbookable.
- **Taken slots carry no host ids.** The page needs the time; naming who is busy
  discloses more about an individual than greying requires.
- **Agents never see them.** `computeSlots` takes an explicit `includeTaken`, and MCP
  `get_available_slots` and the booking assistant both pass false. A taken slot in an
  agent's list is one it will eventually offer, with nothing in the payload to tell it
  apart. Asserted at the MCP surface with the event type opted in.
- **`taken` is absent, not empty, when off** - a client must distinguish "does not show
  taken times" from "opted in, nothing booked today".
- **Client side:** `mergeDaySlots` and `bookableDayKeys` in the shared
  `assets/booking-logic.js`, inlined into book.html and manage.html. **The embed widget
  does not load that module** - `EmbedJS` serves `embed.js` as standalone bytes, so
  `BookingLogic` is undefined inside it and it carries its own copies of the helpers it
  needs (a test asserts it never calls into `BookingLogic`). Free and
  taken stay separate on the wire and are combined only for display. `bookableDayKeys`
  exists for a specific trap: once taken slots are grouped by day too, a fully booked
  day still produces a key, and using those keys for the calendar would advertise it as
  having something available. Fully booked days *are* still openable, deliberately - a
  list of struck-through times explains itself better than a dead date.

### Showing the next available time

`event_types.show_next_available` (migration 00074, **default off**) opts one event type
into a button above the time list that opens the soonest free day. Requested in
discussion #254.

- **Worked out in the browser from the free list.** `loadNextAvailable` in book.html and
  manage.html reads `/slots` month by month from today and stops at the first free
  slot. It never reads `taken`, which would advertise a struck-through time, and it never
  walks past `maxDate`, so it cannot run beyond `max_future_days`. `monthsToProbe` and
  `earliestFreeSlot` live in `assets/booking-logic.js` and are unit tested.
- **Silent when unsure.** A failed request or a `degraded` response shows nothing: a
  check that fell over is not the same as "nothing is available".
- **Timezone.** The server already applies the requested timezone to `/slots`, so the
  page only formats. Changing the timezone restarts the search.
- **Reschedule.** manage.html leaves out the booking's own current start, so the button
  offers the next time the booking could move to.
- **Two copies of the button.** On narrow screens the calendar step hides the right
  column, so a second copy sits above the calendar there and `booking.css` shows one
  at a time.
- **Embed widget.** It does not load `booking-logic.js`, so `embed.js` mirrors the two
  helpers and reads `show_next_available` off `/public`. It places its two copies by its
  own width (the step classes), not by the viewport media query `booking.css` uses.

### Explaining an empty day, and the minimum-notice gap

Two silences on the booker-facing surfaces, issue #20. A day with nothing on it used to
render a bare "No available times.", which does not say whether another day would help;
and `min_notice_minutes` removes the nearest starts with nothing left behind to explain
them - the most common "why can't I see those times".

- **The empty-day message names the day, and the host when there is one.**
  `no_available_times` takes the date; `no_available_times_host` adds the host. The host
  is named only when the event type (or, on manage, the booking) has exactly ONE -
  `HostsLabel` can be "Alex, Sam & 2 others", which cannot be the subject of that
  sentence in any shipped locale. `SoleHostName` on both page data structs is empty
  otherwise, and the surfaces fall back to the date-only form.
- **The notice gap is computed server-side, in the engine that already knows it.**
  `slots.GenerateDetailed(req, slots.Extras{NoticeGap: true})` reports the starts the
  notice rule removed. Collected during the main walk (the cutoff is evaluated there
  anyway), not by a second pass like `taken`.
- **Two exclusions keep the attribution honest.** A start already in the past is never
  reported - it would have gone with no policy at all, and blaming the policy would put
  the message on every event type by dinnertime. And busy intervals are applied on the
  way in, so a start a booking took away is never reported either: `NoticeGap` and
  `Taken` are therefore disjoint, and no start is ever explained two ways. Routing rules
  are applied to the withheld starts too, so a start no host pool could satisfy is not
  blamed on the policy.
- **The wire carries days, not times.** `GET /slots` returns
  `min_notice: {minutes, dates}`, where `dates` are booker-local `YYYY-MM-DD` keys
  matching what the surfaces group slots by. Sending the individual withheld times would
  describe the host's working hours at a finer grain than the feature needs. Absent when
  the event type sets no minimum notice, present-with-empty-`dates` when it set one that
  cost this range nothing - the same distinction `taken` draws.
- **The label is server-rendered.** `MinNoticeLabel` on the book/manage page data and
  `min_notice_label` on `GET /public` (for the widget), both via `durationLabel`, because
  the `/slots` call the surfaces make carries no `?lang=` - a label derived from its
  response would silently ignore a language override. `minutes` still travels for clients
  with no label of their own.
- **Where it renders.** On the day itself when that day lost starts, whether or not times
  remain (a day showing 2pm onwards but nothing this morning is exactly the case in the
  issue), and *also* in the "pick a day" state, because a day the policy emptied
  completely is greyed out in the calendar and cannot be clicked for an explanation.

---

## 9. Booking lifecycle

New public and assistant bookings recheck selected external calendars before committing. This uses the same buffer orientation and own-event subtraction as the slots page and checks each required host; round-robin routing filters busy candidates and busy optional guests are omitted. A failed provider check rejects the request with HTTP 503 and a retry message; a busy slot returns HTTP 409. Assistant and MCP bookings keep the same distinction. The external check and database write cannot share a transaction. Rescheduling still uses the existing validation path.

Google Meet and Teams event types can opt into `allow_phone_call`. Their booking page and widget then accept an optional `phone` value. A valid number selects a telephone appointment; leaving it empty preserves video. The booking stores its own location type so management pages, calendar retries, and paid confirmation do not generate a video link for a telephone appointment. Event duplication preserves the setting.

On those event types the booking page and widget ask the attendee to choose explicitly, video (the default) or phone, and send the pick as `location_choice`; the number field is shown and required only for a phone call. `CreateBooking` honours the field only on an online event type with `allow_phone_call`: `"phone"` there needs a valid number and is refused with 400 otherwise, never downgraded to the video meeting. `"phone"` on any other event type is refused too, since silently booking video when the attendee asked for a call is the worse failure. `"video"` never fails: a number sent with it is dropped, and the meeting link falls back as for any video booking. Without `location_choice` the number alone decides, as before, which keeps API clients, MCP and cached copies of the widget working. `phone_outbound` ignores the field.

Intake questions of type **`phone`** (migration 00078, #260) collect a number that is safe to hand on as is (SMS gateway, CRM, dialler). `validateAnswersCore` stores it in **E.164** (`+48600100200`) via `normalizePhoneAnswer`, keeping what the attendee typed in `booking_answers.raw_value` when it differs (exposed as `raw_value` on `GET /v1/bookings/{id}/answers`). The rules: the input must pass the same lenient `validPhone` as the phone location; an explicit `+` or `00` prefix wins, so `+44` is never rewritten to the default (a `(0)` after it, `+44 (0)20` or `0044 (0)20`, is dropped); otherwise the question's `default_country_code` is prepended after dropping a national trunk `0` (kept for the Italian numbering plan, `+39`/`+378`/`+379`); extensions are refused (no E.164 form); the result must be 8-15 digits. A number that can't be normalised, or a national one on a question without a default code, is **refused** rather than stored as typed: with `err_phone_country_code` when the country code is what's missing (a national number, no default), otherwise `err_invalid_phone`. This is a shape check, not a numbering-plan validator. Because it runs in `validateAnswersCore`, the booking page, the widget, MCP and the assistant all get the same result. Webhooks and the answers endpoint carry the E.164 value; there is deliberately no special top-level `attendee_phone`. Both surfaces with a form render a `tel` input (`book.html`, `embed.js`); the manage page has no intake form.

The `phone_outbound` location type ("we'll call you") is the outbound counterpart: the host calls the attendee. The event type carries no number (`validateLocation` requires none); the booking page and widget show a required `phone` field instead, and `CreateBooking` refuses a missing or invalid number with HTTP 400 rather than falling back to another meeting type. A valid number is stored exactly like the `allow_phone_call` path (`bookings.location_type = "phone"`, `location_value = "tel:<number>"`), so calendar events, emails, webhooks and the manage page treat it as an ordinary telephone appointment. The manage page needs no field of its own: a reschedule keeps the booking's stored number. The shared booking core (`createBookingForSlug`) refuses these event types, because the assistant and MCP cannot collect the number, and the booking page and widget hide the assistant for them.

A confirmed booking is a **final state** on all three booking surfaces (#268). A page that kept its calendar live and re-enabled its submit button after confirming invited a second booking under a different email, which `max_active_bookings` cannot catch. On `book.html`, `finalize()` (on success, and on the return from Stripe Checkout) disables the calendar, month navigation, timezone and submit, resets the form, and every handler checks the `finalized` flag rather than relying on the markup alone; a `submitting` flag also drops a second submit while the first request is in flight. "Book another time" is a fresh load of the page without the Stripe return parameters, so no picked day, slot or host state survives. The embed widget renders its calendar disabled while `state.view === 'confirm'` and refuses a second submit; its "Book another time" resets the widget's own state and reloads the month, never navigating the host page. On `manage.html` the success views (rescheduled, cancelled) are final: `showView` no longer leaves them and neither action can be sent again, because the page's times describe the booking as it was; a reload shows it as it now is. `TestBookPage_confirmationIsFinal` runs book.html's real page script under node against a small fake DOM (`testdata/book_final_state.js`) to check that a second submit sends nothing; the widget and manage page are pinned at source level.

An event type can set a **post-booking redirect** (`redirect_url`, `redirect_with_booking_id`, migration 00077, #268), typically the operator's own thank-you page, where site analytics count the conversion. Although admin-configured, it is an open-redirect surface, so it is checked three times: `validRedirectURL` when the event type is saved (absolute https, a host, no credentials: `https://trusted.example@evil.example/` reads as one site and goes to another; no whitespace or control characters; at most 2000 characters), `servedRedirectURL` when a page or the widget is given it (a stored value that no longer passes is served as no redirect and logged), and `redirectTarget` in the browser right before use (`booking-logic.js`, mirrored in `embed.js`). `redirect_with_booking_id` appends `?booking_id=`; it is off by default because the booking id is a lookup key (`GET /v1/bookings/{id}` is public). On `book.html`, `finalize()` shows a "Continue" button and navigates after a short delay (`REDIRECT_DELAY_MS`), which leaves time for the dataLayer/GA4 conversion pushed right after it; this covers the return from Stripe Checkout too, whose success URL carries `booking_id` for that purpose. The **embed widget never navigates the host page**: its confirmation offers "Continue", which opens the redirect in a new tab (`noopener`). The manage page does not redirect: a reschedule or a cancellation is not a conversion.

`internal/booking/service.go` (transactions) + `internal/handler/booking_handler.go`
(HTTP + async side effects).

- **Create:** in one transaction — overlap-check each candidate (required all free;
  rotation pick one free; optional join if free) via the `booking_hosts`-join
  predicate; enforce the per-invitee active-booking cap (by email, inside the txn);
  insert `bookings` (host_id = primary) + a `booking_hosts` row per attendee
  (`is_primary` flag) + attendee + answers. Double-book is guarded by both the
  app-level check (serialized) and a partial unique index on (host_id, start_at).
  HTTP 201 returns immediately; **side effects run in a background goroutine**:
  per-host Google Calendar event creation (store `external_event_id` per host),
  per-host confirmation emails (by prefs), attendee confirmation, webhook, reminders.
  **Idempotency (opt-in):** an `Idempotency-Key` header reserves the request
  (`idempotency_keys`, migration 00024); a retry with the same key + body replays
  the original 201 verbatim instead of creating a duplicate (agent/retry safety),
  a key reused with a *different* body → 422, and the key is released on any failure
  so a genuine retry can proceed. Worker purges keys after 24h (§13). The public
  booking page sends no key, so this path is inert for normal bookings.
- **List / filter / paginate:** `booking.ListFilter` + `booking.List`/`Counts`
  (`internal/booking/list.go`) is the one place bookings are selected. It applies
  visibility (`ViewerID` pins a member to bookings they host, primary *or* assigned;
  empty means the whole workspace and callers gate that on admin), then narrows by
  event type, host, team, status, date range and upcoming/past, then orders and pages
  - **all in SQL**. `GET /v1/bookings` and MCP `list_bookings` both go through it, and
  the admin page passes its filters straight down.
  - **Why it isn't done in the client:** the list used to return *every* booking the
    caller could see, then run enrichment queries whose `IN` clause held every id
    returned, on the single-connection pool (§17). Pages are capped
    (`bookingsPageMax`).
  - **Paging needs the index to mean anything.** Both pre-existing indexes on
    `bookings` lead on `host_id` and are partial, so a listing planned as
    `SCAN ... USE TEMP B-TREE FOR ORDER BY`: the whole matching set sorted to return
    25 rows. Migration 00056 adds `(start_at, id)` and
    `(event_type_id, start_at, id)`, which turn that into an index walk that stops at
    the `LIMIT`. `Counts` is an aggregate over the match set and still scans; that is
    inherent, and it replaced a scan that also materialised every row.
  - `Counts` is a separate query and deliberately ignores `When`/`Limit`/`Offset`, so
    the Upcoming/Past tab labels describe the whole match set rather than the page.
    Deriving them from `len(items)` is the obvious mistake once paging exists.
  - **An explicit `status` replaces the default cancelled-exclusion rather than
    filtering after it.** Both list paths previously hardcoded `status != 'cancelled'`
    and filtered on top, so `status=cancelled` - a value MCP's own schema advertises -
    could never match anything.
  - **Teams resolve through membership**, not `event_types.team_id`: that column exists
    but nothing writes it, because a team is a shortcut for populating
    `event_type_hosts`. A member of two teams therefore appears under both.
  - **Change feed: `updated_since` (+ `after_id`).** `GET /v1/bookings?updated_since=<RFC 3339>`
    returns every booking whose row changed at or after that instant, **cancelled
    ones included** (an explicit `status` still narrows), ordered by
    `(updated_at, id)` ascending; `order=desc` is refused. It combines with the other
    filters and with `limit`/`offset`. To resume exactly, pass the last item's
    `updated_at` as `updated_since` and its `id` as `after_id`: the bound becomes the
    keyset `(updated_at, id) > (updated_since, after_id)`, so ties neither repeat nor
    get skipped. Without `after_id` the bound is inclusive (boundary rows come back;
    dedupe by id). It is the catch-up path next to webhooks (§13), not a replacement.
    An erasure delete (`DELETE /v1/bookings/{id}`) leaves no row, so it never appears
    in the feed. An upcoming booking has to be cancelled before it can be deleted, so the
    feed has already reported that cancellation; a consumer that mirrors past bookings
    has to treat the feed as additive.
    - `updated_at` is owned by triggers (migration 00075): any UPDATE of a bookings
      row, and an RSVP on its organizer attendee, stamps it, so a write path that
      forgets the column can't hide a change. Values are whole-second RFC 3339, the
      same string the API returns, so an item's `updated_at` is usable verbatim;
      00075 normalised the previously mixed formats (DEFAULT ms vs Go RFC3339Nano),
      which didn't sort lexicographically. Index `(updated_at, id)`.
    - **The current second is held back** (`updated_at < now`, truncated to the
      second): a later write in that second would share its `updated_at` and could
      sort in behind a cursor already handed out. Writes are serialised on the single
      connection (§17), so once a second has passed its group is complete. Cost: a
      change shows up to ~1 s late.
- **Public-surface abuse controls:** the `/slots` endpoint is rate-limited (60/min/IP,
  `slotsRL`) and `POST /v1/bookings` (20/min/IP, `bookingRL`); a per-email hourly cap
  (`maxBookingsPerEmailPerHour`) backstops rotating-IP spam; and the booking form has a
  hidden, read-only **honeypot** (`hp_extra`) that rejects bots; `readonly` keeps browser
  autofill from filling it for a real person. Booker email *verification* is
  intentionally absent — it would need a pending-booking state (a deliberate non-goal).
- **Cancel:** `CancelBooking` (admin) and `CancelByToken` (manage link) share
  `Handler.cancelSideEffects` — loops `booking_hosts`, cancels each host's calendar
  event by its stored id, notifies each host + the attendee (attendee "With:" = the
  primary host), fires the webhook. On a successful delete it **clears
  `external_event_id`** (matching the reconciler) so the freed slot is immediately
  re-offerable and own-event exclusion stops treating it as ours.
- **Reschedule:** `RescheduleBooking` (admin) + `RescheduleByToken` share
  `moveCalendarEvents` — `Service.UpdateEvent` moves **every** assigned host's event to
  the new time. The overlap re-check covers **all** the booking's hosts, not just
  the primary. `Service.Reschedule` also resets `availability_override_by` on every
  move (§19): these two paths always pass "no override", so a normal reschedule clears
  it.
- **Reassign:** `ReassignHost` swaps the primary host (archive/resolve flow), moves
  the calendar event old→new, and keeps `booking_hosts` in sync so later
  cancel/notify fan-out targets the right person.

Side effects are **best-effort** (a mail/calendar failure must not roll back the
committed booking) — which is why the reconciler (§11) exists.

---

## 10. Calendar integration (provider abstraction)

The connected-provider lookup prefers the destination connection. A conflict-only connection must not select the provider used when deciding how to generate a meeting link.
Availability checks return an error if any selected conflict calendar cannot be checked. Partial provider responses and unreadable busy periods are not treated as free time. An unavailable calendar can therefore temporarily prevent booking; reconnect it or deselect it from conflict checks to restore availability.
Bookings also check pending local bookings owned by other accounts that use the same selected conflict calendar. This check runs inside the booking transaction, before asynchronous calendar creation can finish. Calendar identity currently includes the provider, account email, and calendar ID.

Calnode talks to calendars through a **provider abstraction**, not a single vendor:

- **`internal/calendar`** defines the `Provider` interface (Name, InvitesGuests,
  AuthURL/EncryptState/Exchange, Connected/Disconnect/HasDestination, FreeBusy,
  CreateEvent/UpdateEvent/CancelEvent) and a **`Service`** that dispatches per-user:
  it reads `calendar_connections.provider` for the user and routes the call to the
  right backend. Booking/slot/reconciler code talks only to `*calendar.Service` —
  never a concrete provider.
- **Providers:** `internal/gcal` (Google) and `internal/calendar/microsoft`
  (Microsoft 365 / Outlook via Graph). Both implement `Provider`. One `Service` is
  built at startup (`internal/server`) and each configured backend is `Register`ed.
- **One calendar per user.** On a successful connect the callback calls
  `Service.RetainOnly(userID, provider)`, deleting any prior connection on a
  different provider — so connecting Microsoft replaces a previous Google connection
  and vice versa.
- `calendar_connections` holds per-user OAuth tokens (encrypted), the `provider`,
  connection roles `is_destination` / `check_conflicts`, and **`account_kind`**
  (migration 00032 — `work`|`personal`|`""`). Token refresh is automatic via an
  oauth2 `TokenSource` wrapped by a `savingTokenSource` that persists refreshed
  tokens (and preserves `account_kind`, which a refresh has no id_token to re-derive).

**Per-provider notes.**
- *Google* (`internal/gcal`): Meet via `conferenceData.createRequest` +
  `conferenceDataVersion=1` (returns `hangoutLink`); `CancelEvent` treats 410 Gone as
  success; `sendUpdates=all`. Free/busy via the freebusy API.
- *Microsoft* (`internal/calendar/microsoft`): Graph `/me/events`; Teams via
  `isOnlineMeeting:true, onlineMeetingProvider:"teamsForBusiness"` → `onlineMeeting.joinUrl`;
  free/busy via `/me/calendarView`. **`account_kind` is captured at connect** from the
  id_token `tid` claim (the consumers tenant `9188040d-…` ⇒ `personal`, else `work`) —
  added via the `openid` scope. A blanket `404 MailboxNotEnabledForRESTAPI` on every
  `/me/*` call means the account has **no Exchange Online mailbox** (not an auth error).
  Graph errors log their response body to make this self-evident.

**Online-meeting links are provider-matched (`booking_handler.go`).** A
`google_meet`/`teams` event type auto-mints a link **only when the primary host's
connected provider natively matches the platform** — Meet↔Google, Teams↔work-Microsoft
(`Service.CanAutoGenerate`; personal Microsoft can't mint Teams). When it can't, we
**never fabricate a link of the wrong kind** — the organizer's manually-entered
`location_value` is used instead. The minted link is stored on
`bookings.location_value`, surfaced in emails + the manage page, and passed as the
location of secondary hosts' events. The reconciler's create path applies the same
match rule; reschedule keeps the link (same event id), reassign carries the existing
link to the new host. Created async, so the link lands in the email + booking record,
not the instant 201.

**Save-time location validation (`event_type.go` + `validateLocation`).** A location
type only saves with usable join info: Teams/Meet need an auto-capable connected
calendar **or** a valid manual link (host-checked); Zoom/Video link need a valid https
URL (Zoom host-checked); Phone needs a phone number; In-person is free-form. Enforced
on create (when location is explicit) and on update **only when location actually
changes**, so editing an unrelated field on a legacy event type never trips it.
A Video link (`link` / `custom_video`) URL may contain the placeholder `[random]` **in its
path only** (never host, userinfo, query or fragment); every other location type rejects it.
`booking.Service.Create` replaces it once with 16 random hex characters and stores the
resulting URL as the booking's `location_value`, so emails, calendar event, ICS, API,
webhooks and reschedule all read that one concrete link and never see the template.
New event types get a **smart default** location from the owner's connected calendar
(Google→Meet, work-Microsoft→Teams, else Zoom) so the common case is bookable with no
manual link.

- Multi-host: each attending host gets their own event; the per-host event id lives
  in `booking_hosts.external_event_id` (migration 00023); the primary's also on
  `bookings.external_event_id` for back-compat.

**The email `.ics` gate (easy to miss).** `Handler.noConnectedDestination` (§12) lives in
the *mailer* path, not the provider packages. It must **not** attach Calnode's `.ics`
for any provider that auto-invites attendees (Google ✓, Microsoft Graph ✓) or
recipients get a *duplicate* invite; the gate keys on `Service.InvitesGuests`. Plain
CalDAV without iTIP scheduling (RFC 6638) does **not** auto-invite, so a future CalDAV
provider would want the `.ics` — the rule is "no destination whose provider
auto-delivers invites," not "no Google."

**Who sends the invite: `invite_delivery` (migration 00068).** Per event type, copied onto
each booking at creation. `calendar` (default) is everything above: the booker is a guest
on each host's event and the provider invites them, from the host's own address.
`calnode` writes the hosts' events **without guests** (`calendarInvitee` returns "", which
every provider reads as "no attendee", so nobody is emailed from a host's account) and
always attaches Calnode's `.ics` to the booker's emails, with `ORGANIZER` set to the
instance sender from Settings → Email (`applyInviteDelivery`, `BookingData.HideHostInInvite`).
No sender address means no `ORGANIZER` line, never a fallback to the host. Host copies keep
the host as organizer and, for a `calnode` booking, leave the booker out entirely and go out as
`METHOD:PUBLISH` (`applyHostInvite`, `ICSWithoutAttendee`), so no host calendar holds them as
a guest it could re-invite. `none` (migration 00071) is for integrations that deliver the
invite themselves: the hosts' events are written guestless exactly as for `calnode`
(`hostEventsGuestless`) and host copies behave the same, but no Calnode email to the booker
carries an `.ics`, whatever the host's calendar (`applyInviteDelivery`). The booker's emails
themselves still go out when email is set up; whether Calnode emails at all stays with the
mailer and the notification settings. Reschedule, cancel, reassign and the reconciler read
the mode from the **booking**, not the event type, so a booking is always updated through
the channel its invite went out on. Switching an event type to `calnode` requires email to
be set up (validated on change); `none` does not. The booking JSON carries the mode as
`invite_delivery`, and webhooks can select it as a payload field (not in the default set),
so an integration can tell per booking whether the booker already holds an invite.

00071 widened the 00068 `CHECK` without a table rebuild: SQLite cannot alter a `CHECK`, and
rebuilding `bookings` would mean carrying its foreign-key children and the double-booking
index through a `NO TRANSACTION` migration (compare 00042, which rebuilt only
`event_types`). Because the `CHECK` belongs to the `invite_delivery` column alone, the
migration adds a widened copy, fills it, drops the old column and renames the copy, inside
goose's normal transaction. The column now sits last in both tables.

**RSVPs to Calnode-sent invites (migration 00069, `rsvp_inbound.go`).** A booker's
Yes/No/Maybe is an iTIP `REPLY` their mail client emails to the invite's `ORGANIZER`. Each
booking's organizer address is fixed at its first send (`bookings.invite_organizer`,
`bookingInviteOrganizer`), because clients match later updates by UID *and* organizer. With
RSVP tracking set up (Settings → Email: an address on a Resend receiving domain, the
webhook signing secret, and a **full-access** Resend API key) that address is private per
booking, `rsvp+<128-bit token>@domain`. `POST /v1/settings/email/rsvp-webhook`
(`mailer.EnsureResendInboundWebhook`) creates or reuses the Resend webhook and stores its
secret; the page falls back to manual steps when it cannot. Resend posts `email.received`
to `POST /v1/email/inbound/resend`; the handler verifies the Svix signature
(`mailer.VerifyResendWebhook`), routes by recipient to a confirmed, upcoming booking,
fetches the message with Resend's own SPF/DKIM/DMARC verdicts (`mailer.FetchReceived`),
and records the answer on `booking_attendees.rsvp_status` only if Resend verified the From
domain (DKIM or DMARC pass), the From is the booker, the UID is the booking's, and the
`REPLY` answers for the booker. The body is sender-written, so its `ATTENDEE` line is never
trusted on its own. A changed answer fires `booking.rsvp`. It answers 200 to anything it
will not act on and 5xx only when the fetch failed, so Resend retries exactly what a retry
can fix. Hosts' calendar events are not updated with the answer: no provider has an "edit
event" write op yet.

**Adding another provider (Apple/iCloud, CalDAV):** implement `calendar.Provider`,
register it in `internal/server`, set `InvitesGuests()` correctly (drives the `.ics`
gate above), and extend `providerMintsPlatform`/`CanAutoGenerate` if it offers a
native meeting platform.

---

### Which calendar a booking is written to

Two layers, and they are easy to confuse:

- `calendar_connections.is_destination` picks the **account**.
- `connection_calendars.is_destination` picks the **calendar inside that account**
  (`connstore.DestinationCalendarID`). Empty means "use the account's default", which is
  every install until someone actively chooses otherwise.

Each provider applies the choice where its own write target lives: Google and CalDAV swap
the calendar id (for CalDAV that id *is* the collection URL); Microsoft posts to
`/me/events`, which is the default calendar by definition, so a chosen calendar means a
different URL (`/me/calendars/{id}/events`). Graph's update/delete address an event by id
across all calendars, so only creation is calendar-scoped there.

Saving a sub-calendar destination also moves the account-level destination to that account,
or the choice silently does nothing when the picked calendar lives in a different account
from the current destination.

**`booking_hosts.external_calendar_id` records where each event actually went** (migration
00055). Reschedule and cancel use it rather than re-resolving the current destination -
otherwise changing the destination orphans every existing booking: the provider 404s, the
booking cancels in Calnode, and the meeting stays on the host's calendar with nothing
surfaced. Empty means "resolve the old way", correct for bookings that predate the column.
Known limit (Google, Microsoft): this rescues a change of calendar *within* an account, not
a move to a different account, which would need the account recorded too.

CalDAV does not have that limit, because its event id is the event's absolute URL and so
already names the server. `Service.UpdateEvent`/`CancelEvent` route an id the CalDAV
provider recognizes (`calendar.EventRecognizer`) to it whatever the destination is now, and
it authenticates as the connected account that holds the event (`caldav.eventConn`), never
as the destination: the account whose bound or saved calendar is the recorded calendar id,
else whose calendar URL contains the event URL (same scheme, host and port, path under it;
most specific wins). No match, or a tie, sends nothing and returns an error. This is a
credential boundary, not a routing nicety: accounts can live on different servers, and the
destination's app password sent to an older event's URL goes to someone else's server.

That refusal matches `calendar.ErrEventUnreachable`, and the reconciler treats it as final:
it logs one warning, clears `needs_sync` (reschedule) or the event id (cancel, logged
redacted since it is the only record), and does not retry. Retrying cannot help, because it
re-reads the same connections and refuses the same way, and the cancellation sweep has no
date bound, so it would repeat forever. Any other error, such as a server that is down or
refuses the stored password, stays retryable.

---

## 11. Calendar reconciler (self-healing)

`internal/handler/calendar_reconcile.go`. Calendar side effects are best-effort and
async; a transient network failure (e.g. DNS blip) can leave the calendar diverged
from the booking with no retry. The reconciler closes that gap using `booking_hosts`
as the desired state:

- **Cancel direction:** cancelled booking with a lingering `external_event_id` →
  delete the event, null the id.
- **Create direction:** upcoming confirmed booking, host has a destination calendar,
  no event id → create it, store the id. A **5-minute grace** skips just-created
  bookings so it can't race/duplicate the inline create.
- Runs at startup, every 2 min, and on a **nudge** fired when an inline op errors.
  **Idempotent** (re-delete is a 410 no-op; create only fills gaps), so re-running
  is safe. `Service.HasDestination` avoids pointless retries for hosts with no calendar.
- **Time-drift (reschedule):** a failed inline move (`UpdateEvent`) flags the host row
  `needs_sync` (migration 00025); `reconcileReschedules` re-applies the booking's time
  to flagged events and clears the flag. So the reconciler covers create, cancel, AND
  time-drift — the last via an explicit flag, since drift can't be inferred from
  booking state without reading Google. Idempotent (re-applying the same time is a
  no-op).

---

## 12. Notifications & email

- `internal/mailer`: two transports behind one `Mailer` interface. The `From` header =
  `{EmailFromName} <{EmailFrom}>` (`smtp.go: buildRaw`). Configurable in Settings → Email
  (`email_from`, `email_from_name`) or env.
- **Two transports, chosen by credentials, not by probing** (`handler.BuildMailer`, the
  single place the decision is made - boot and the settings-save path both call it):
  - a **Resend API key** set (`resend_api_key_enc`, migration 00054) selects `resend.go`,
    which posts to `api.resend.com` over HTTPS;
  - otherwise an SMTP host selects `smtp.go`;
  - neither selects `Noop`.

  This exists because **SMTP is not universally available**: several platforms (Railway
  below Pro among them) block outbound SMTP on cheaper plans by *dropping* packets, so it
  presents as a hang and then as a credentials problem. No SMTP-layer setting can fix that.

  Selection is deliberately **not** probe-and-fallback. A startup probe tests reachability
  at boot rather than at send time, an open TCP port is not a working delivery path, and
  silently switching transports makes "which path sent this?" unanswerable while masking a
  genuinely broken SMTP config. Explicit credentials state intent. `GET /v1/settings/email`
  returns the live `transport`, and the admin UI badges it, so filled-in SMTP fields are
  never mistaken for SMTP delivery.
- **SMTP authentication:** after the configured TLS handshake, if any, `smtp.go`
  reads the server's advertised AUTH mechanisms. It uses PLAIN when
  available, otherwise LOGIN if offered (as with some Microsoft 365 servers).
  LOGIN refuses to send credentials without TLS; if neither mechanism is offered,
  sending fails with an unsupported-authentication error. Authentication failures
  omit the server's full response from logs to avoid exposing credential details.
- **TCP relay:** `EMAIL_SMTP_CONNECT_HOST` / `EMAIL_SMTP_CONNECT_PORT` are loaded by `internal/config` and passed through `SMTPConfig` / `BuildMailer` at boot and settings reload. They change only the dial address; TLS and authentication keep the original SMTP host. Active overrides are logged.
- **The dial must stay bounded.** `defaultSMTPTimeout` once applied only via
  `conn.SetDeadline`, which runs *after* the dial returns, leaving the dial itself bounded
  by the OS SYN-retry limit (~2 min). Against a packet-dropping host that stalls the job
  queue, which shares a single SQLite connection, so one unreachable mail server delays
  every queued email behind it. Both dialers now carry the deadline (`newDialers`).
- **`ErrUnreachable`** distinguishes "could not connect at all" from "connected, then
  rejected", so `POST /v1/settings/email/test` can name the platform-block possibility
  instead of reporting a generic failure. Both transports use it.
- **Calendar invites over the API path:** the `.ics` is attached with its full MIME type,
  `text/calendar; charset=utf-8; method=REQUEST`. The `method` parameter is what makes a
  client render an RSVP-able event rather than a file. Resend's `content_type` field is set
  explicitly for this and pinned by `TestICSAttachmentKeepsItsMethodParameter`, but their
  docs do not commit to preserving parameters verbatim - **if invites ever arrive as plain
  attachments, check this first**; the fallback is to carry the calendar part in the body.
- Email types: confirmation, cancellation, reschedule, reminder — to attendee
  and/or host, gated by per-user notification prefs. Custom per-event-type notes +
  per-event "send test".
- **HTML emails (`mailer/html.go`):** every booking email is sent
  `multipart/alternative` — a styled HTML body plus the plain-text version as the
  fallback. One shared `html/template` layout (inline styles, table layout, fixed
  light palette — no CSS vars/`<style>`/external CSS, for client compatibility)
  with a per-type "content" block cloned onto it; add-to-calendar links render as
  buttons, plus a "Manage booking"/"Book again" button. The body carries **no
  brand text** (the sender already brands it): the header is a **logo-only slot**
  shown only when a logo is set, and there's no footer. Host emails set
  `HideManageLink`. `RenderBody` returns subject+text+html (test-email path).
- **Add-to-calendar:** attendee confirmation/reschedule/reminder emails carry
  Google + Outlook "Add to Calendar" *links* (`BookingData.GoogleCalURL`/`OutlookCalURL`)
  — always safe (pull-based). **Plus a gated `.ics` invite** (`mailer/ics.go`,
  `BuildICS`): attached to both the attendee's *and* each host's confirmation/
  reschedule (`METHOD:REQUEST`) and cancellation (`METHOD:CANCEL`) emails, **gated
  per-recipient on that person's host having no connected destination calendar**
  (`Handler.noConnectedDestination`, provider-agnostic via
  `Service.HasDestination`). When a host *is* connected (Google or Microsoft), that
  provider already puts the event on their calendar and invites the booker, so
  attaching our own (different-UID) `.ics` would duplicate it; when there's no
  destination, the `.ics` is how that recipient gets the meeting on their calendar.
  Stable UID `{bookingID}@calnode` + non-decreasing `SEQUENCE` (updated_at unix) lets a
  client match the REQUEST → reschedule → CANCEL to one event. `smtp.go: buildRaw`
  nests the body in `multipart/mixed` when a message has attachments; the body
  itself is `multipart/alternative` (text+HTML) or single-part text.
- Multi-host fan-out: each assigned host gets their host-notification; the attendee
  gets one. (See §9.)
- **Per-event-type customisation:** custom note bodies (`msg_*`) and custom subject
  lines (`subj_*`, migration 00026) for the four attendee emails; a blank subject
  falls back to the built-in default (`BookingData.SubjectOverride` / `subjectOr`).
  A note still equal to the one every event type starts with (`mailer.DefaultNote*`) is
  translated at send time (`BookingData.Note`); once edited, it is sent verbatim.
- **Intake answers in the host's email** (`event_types.answers_in_host_email`, migration
  00076, **default off**, #264): each host's new-booking email (on create, and to the new
  host on reassignment) lists the attendee's answers, unanswered ones left out
  (`Handler.hostEmailAnswers`). They travel in `BookingData.HostAnswers`, which only the
  host templates read and which is set only on each host's copy (`notifyHosts`), never on
  the data the attendee's email and `.ics` are built from. The calendar event description
  is deliberately **not** used: on Google, Microsoft and CalDAV the attendee is an invitee
  and sees it in their own invite, so it is not a host-only channel.
- **Branding (`branding_settings.go`, migrations 00029/00050):** instance-wide
  `business_name` + `logo_url` + `banner_url` on the singleton row. Business name is the
  wordmark fallback (defaults to "Calnode") + public-page header; the logo is the email
  header image + public-page header. Booking, manage, person (`/u/{handle}`) and team
  (`/team/{slug}`) directories share the `businessHeader` partial, using the configured
  logo height (scaled by `pageLogoHeight`) and opacity, or the business name when no
  logo is set. Directory avatars remain inside the person/team card.
  `hide_powered_by` (migration 00081, off by default) drops the "Powered by Calnode"
  link from the `legalFooter` partial and from the embed widget, which learns it from
  `GET /v1/event-types/{slug}/public`. Emails are unaffected.
  `GET/PATCH /v1/settings/branding` (name + opacity
  settings only); the logo and banner are each an **upload**
  (`POST/DELETE /v1/settings/branding/logo` and `.../banner`, public serve at
  `GET /branding/logo` / `GET /branding/banner`) reusing the avatar pipeline:
  `imaging.Fit` into 600x200 (logo) or 1600x800 (banner) preserving aspect ratio (no
  crop), re-encoded PNG (keeps transparency), stored on the `/data` volume. Both URLs
  store the relative serve path with a `?v=<ts>` cache-buster; `Handler.applyBranding`
  makes them absolute for emails (relative is fine on same-origin pages). The banner is
  optional and independent of the logo (each shows or hides on its own presence),
  rendered full width below the logo on `book.html`/`manage.html` (matching `.card`'s
  860px max-width) and edge-to-edge in emails (no padding/border, unlike the logo's
  bordered header cell). Public-page CSP `img-src` allows `https:`/`data:` so the
  logo/banner load (`strictPublicCSP`). Brand is threaded into every send site
  (booking/cancel/reschedule/reassign + worker reminder).
- Reminders: scheduled as `jobs` and sent by the worker (§13). One job per
  `hours_before` entry, at `start_at - hours_before`, on create and again on
  reschedule (`replaceReminderJobs`). A reminder whose moment passed more than
  `reminderGrace` (5 min) ago is **skipped**, not sent at once: a booking made 5 h out
  with `[24, 2]` gets only the 2 h reminder, since the confirmation covers the rest.
- **Deliverability note (ops):** prod sends via **Resend** SMTP
  (`smtp.resend.com`, user `resend`, password = API key, STARTTLS); `orchestratr.ai`
  verified so any `@orchestratr.ai` From works. Email settings are **per-instance in
  each DB** (local ≠ prod). NB: Google/Workspace SMTP **rewrites the From** to the
  authenticated account unless it's a verified "Send mail as" alias — that's why a
  dedicated provider is used for branded From. SPF/DKIM/DMARC for the sending domain
  drive inbox placement.

---

## 13. Webhooks & background worker

- `internal/worker`: polls the `jobs` table **every 5s** (batch ≤10). Job types:
  `webhook.deliver` and `reminder.send`. Also purges expired manage tokens +
  sessions + magic-link tokens + idempotency keys (>24h old) + OAuth auth codes +
  **finished webhook deliveries (>30d, `webhookDeliveryRetention`)** each cycle, and
  reaps jobs whose 30s lock expired (crash recovery —
  reset to pending +1 min). Retry **backoff is a fixed two-step: 60s then 5 min**
  (not exponential), `max_attempts` 3. Atomic claim via
  `UPDATE … WHERE status='pending'` + RowsAffected.
- `internal/webhook`: enqueues `booking.created` / `.cancelled` / `.rescheduled`
  plus the notetaker events `recording.completed` / `transcript.ready` / `notes.ready`
  (reference payloads — booking-shaped, keyed by id; consumers fetch the artifact body
  via REST/MCP). **`booking.reminder`** fires from the `reminder.send` job, once per
  configured `hours_before`, so an external SMS/push sender stays stateless: Calnode keeps
  owning scheduling, reschedules and cancellations, the receiver only delivers. It passes
  the same gates as the reminder email (booking still `confirmed`, host's
  `notify_reminder` on) and carries `hours_before` in `data` whatever the webhook's field
  selection. It is enqueued **before** the email with `EnqueueOnce`: the delivery ID is
  derived from (webhook, booking, `hours_before`, `start_at`) and inserted with
  `INSERT OR IGNORE`, so a job retried after a failed email collapses instead of
  delivering twice, while a reschedule (new `start_at`) gets its own event. A delivery can be
  missed (receiver down past the retries), so a consumer that must converge pairs the
  webhooks with the `GET /v1/bookings?updated_since=` change feed (§9) as catch-up. Deliveries are signed
  **HMAC-SHA256**, header `X-Calnode-Signature` (+ `X-Calnode-Event`/`-Delivery`),
  secret stored encrypted. The worker's HTTP client is **SSRF-guarded** (resolves
  DNS, blocks private/loopback/CGNAT/ULA IPs, dials the resolved IP to avoid
  re-resolution) since webhook URLs are user-supplied.
- **`WEBHOOK_ALLOWED_CIDRS`** (operator env, empty by default) exempts listed private
  networks from that guard, for a receiver in a sibling container. One rule,
  `netutil.ResolveSafeAllowing`, is applied at save time (`validateWebhookURL`) and at
  dial time (`SafeTransportAllowing`), so DNS rebinding between the two gains nothing.
  Link-local / metadata and the unspecified address are refused **before** the list is
  consulted (`blockedWebhookIP`), so listing `169.254.0.0/16` or `0.0.0.0/0` can't
  reach `169.254.169.254`. Env-only, never an in-app setting: workspace admins create
  webhooks, and must not be able to widen where those can reach.
- **Per-webhook payload fields:** each webhook chooses which fields land in the `data`
  object (`webhooks.fields` JSON, migration 00027) — incl. attendee PII + intake
  answers. NULL ⇒ the original default set (so existing webhooks are unchanged and
  never start leaking PII; fields added later that every booking carries, such as
  `invite_delivery`, stay out of that set for the same reason). The payload is enriched (`enrich`) + filtered per-webhook
  (`buildData`) at enqueue time, so each subscriber gets its own `data`. New webhooks
  default to all fields ticked (self-hoster unticks what they don't want); a
  delivery-log view (status/HTTP/attempts) is in the admin webhooks page.
- **Booking metadata** (`bookings.metadata`, migration 00082): integration data such as
  UTM values and ad click ids, sent as `metadata` on `POST /v1/bookings` or through the
  embed widget's `metadata` attribute, so the embedding site's CRM can record the lead
  source. A flat JSON object of string values, checked by `booking.EncodeMetadata` (at
  most 20 keys matching `^[a-z0-9_]{1,40}$`, values up to 500 characters, 4096 bytes
  serialized; `{}` is none, stored as NULL). An API caller gets a `400` naming the
  problem. `embed.js` mirrors the limits and drops an invalid attribute with one
  `console.warn`, so a bad attribute never costs the attendee the booking. The
  `metadata` webhook field is opt-in, emitted as an object and omitted when there is
  none. It is host/integration data only: not in the booking response, the booking or
  manage page, emails, the dataLayer, MCP or the assistant (whose create paths,
  `createBookingForSlug`, do not take it). Reschedule, reassign and cancel update the row
  in place, so it is kept.

---

## 14. Visibility model

- Members see **only bookings they host** — `ListByHost` matches `bookings.host_id`
  **OR** any `booking_hosts` seat, so Group/fixed non-primary attendees see meetings
  they're on (not just the ones they lead).
- Owners/admins can request the whole workspace: `GET /v1/bookings?scope=all`
  (gated on `IsAdmin`; ignored for non-admins so it can't escalate). The bookings
  page has a "My / All" toggle for admins with a Host column.
- **Event types** follow the same model. A member lists what they own or host
  (`GET /v1/event-types`); a host sees an event type read-only and only its owner may
  change it. Admins (and so the instance owner) may manage **every** event type:
  `GET /v1/event-types?scope=all` lists all of them (same `IsAdmin` gate, silently
  ignored for members), and GET/PATCH/DELETE, `/hosts`, `/questions`, `/duplicate` and
  `/test-email` accept any slug from an admin. One rule decides it,
  `canManageEventType` (owner or admin), mostly resolved by `eventTypeForEditor`
  (PATCH and test-email call it directly), which returns 404 rather than 403 so a
  member cannot probe slugs. Slugs are unique per instance, so
  the slug-addressed routes stay unambiguous.
  The JSON carries `owned` (caller is the owner), `can_edit` (owner or admin; false =
  read-only host) and `owner_id`; on GET and the list, `owner_name`/`owner_email`
  whenever the caller is not the owner (PATCH and duplicate responses omit them). The admin UI gates read-only on `can_edit`, not `owned`.
  ⛔ An admin edit never changes **whose** event type it is. Everything per-owner keeps
  resolving to `event_types.user_id`: `validateLocation` checks the owner's calendar
  and Zoom connections (the same rule as an owner's own edit), the editor's "Just me"
  host is the owner, a duplicate belongs to the source's owner, and the test email
  names the owner as host (it is still sent to the admin who asked).
  Known limitation, unchanged by admin editing: Meet, Teams and Zoom links are minted
  at booking time by the **primary host's** account (§10): the fixed event type's host or the assigned
  round-robin/collective host, neither of whom has to be the owner (the host list
  need not include them). A
  location saved without a manual link can therefore validate against the owner and
  still fall back to no link for a host who has no matching connection, and the test
  email names the owner where a real booking names the primary host.
  There is no audit table; admin changes to someone else's event type are logged as
  `event type changed by admin` with action, owner and actor, next to the transfer log
  line. Transfer itself (§7) is unchanged: it still moves only the caller's own event
  type.

---

## 15. Frontend toolchain & conventions

Each account can set `booking_accent` in its profile. The default preserves the dark booking controls. Booking pages, management pages, and the embed widget use the event owner's color, with a contrasting text color chosen by luminance. The profile API accepts only six-digit hex colors.

**Booking colours are custom properties.** Every colour on the booking page, the manage
page, the directory and the embed widget reads a `--booking-*` property, written as
`var(--booking-<name>, <value>)`. The fallback is the colour the rule had before the
properties existed, and Calnode sets none of them except the accent pair (and the
opt-in dark theme below), so an installation that sets nothing looks exactly as before.
Where one property stands for several of the old shades, each rule keeps its own shade
as the fallback (the table lists them); a site that sets the property gets one colour
for all of them.

| Property | Paints | Fallbacks |
|---|---|---|
| `--booking-accent` | selected day and time, primary button, "Book another time" (set from `booking_accent`) | `#111827` (`#1f2937` primary-button hover, which the accent rule overrides) |
| `--booking-accent-text` | text on the accent (set from the accent's luminance) | `#fff` |
| `--booking-bg` | card, panels, inputs, buttons; text on dark fills | `#fff` (`white` on the period switch; `Field`, the browser's own field colour, on text inputs and textareas, which set no background before) |
| `--booking-surface` | hover fill, booked ("taken") slot | `#f9fafb` |
| `--booking-surface-muted` | available day, assistant bubble, period switch, page background | `#f3f4f6` (popup close hover `#f1f5f9`) |
| `--booking-text` | headings, times, inputs, focus borders; fill of the dark assistant and cookie buttons | `#111827` (`#374151` day numbers and labels, `#1f2937` hover of the dark assistant and cookie buttons, `#334155` popup close) |
| `--booking-text-muted` | secondary text, labels, back link | `#6b7280` (`#4b5563` meta and cookie text) |
| `--booking-text-subtle` | hints, weekday headers, time zone, icons, disabled days | `#9ca3af` (`#d1d5db` disabled days, booked-slot strike) |
| `--booking-border` | dividers, input and button borders, hovered day, initials avatar | `#e5e7eb` (`#f3f4f6` faint dividers, `#d1d5db` cookie buttons) |
| `--booking-overlay` | popup backdrop | `rgba(15,23,42,.55)` |
| `--booking-danger` / `--booking-danger-bg` | form errors, required star, the manage page's cancel button | `#dc2626`, `#b91c1c` / `#fef2f2` |
| `--booking-success` / `--booking-success-bg` | confirmation check, new time on reschedule, assistant success (and its border) | `#16a34a`, `#065f46`, `#a7f3d0` border / `#dcfce7`, `#ecfdf5` |
| `--booking-warning` / `--booking-warning-bg` | demo banner (and its border), manage page warning icon | `#78350f`, `#d97706`, `#fde68a` border / `#fffbeb`, `#fef3c7` |
| `--booking-info` / `--booking-info-bg` | the "Book by chat" link, its border and focus ring | `#0284c7`, `#0369a1`, `#0ea5e9`, `#bae6fd`/`#7dd3fc` border, `rgba(14,165,233,.35)` focus ring / `#f0f9ff`, `#e0f2fe` |

The borders of the tinted elements (assistant success message, chat link, demo banner)
read the state colour, not its tint, so a theme that sets both keeps a visible edge; by
default they keep their pale shades. Box shadows stay fixed (translucent black reads on
any background). Icons stroke in
`currentColor`, so the confirmation check and the manage page's state icons follow
`--booking-success`, `--booking-warning` and `--booking-text-muted`.

An embedder themes the inline widget with one rule; custom properties inherit into the
shadow root although `:host` resets everything else with `all: initial`. The values below
are the built-in dark palette, which `theme="dark"` applies without any rule (see
"Built-in dark theme" below, with its contrast table); a rule like this is the starting
point for a palette of one's own, and overriding single properties works with or without
`theme`:

```css
calnode-booking {
  --booking-bg: #111827; --booking-surface: #1f2937; --booking-surface-muted: #1f2937;
  --booking-text: #f9fafb; --booking-text-muted: #b4bbc6; --booking-text-subtle: #8b93a1;
  --booking-border: #4b5563; --booking-overlay: rgba(0, 0, 0, .7);
  --booking-danger: #f87171;  --booking-danger-bg: #450a0a;
  --booking-success: #4ade80; --booking-success-bg: #052e16;
  --booking-warning: #fbbf24; --booking-warning-bg: #451a03;
  --booking-info: #38bdf8;    --booking-info-bg: #082f49;
}
```

A dark card needs a light accent: the default accent `#111827` would leave the selected
day, the selected time and the primary button almost invisible on it, and no dark card
colour fixes that. The accent is not a page rule but the account's **Booking accent color**
(Settings -> Profile, `booking_accent`, e.g. `#60a5fa`); `embed.js` sets it inline on the
host element and Calnode picks the text colour on it by luminance. The built-in dark theme
(next paragraphs) handles the default accent itself.

The popup (`data-calnode-popup`) renders its widget inside its own shadow root, which no
page rule reaches, so `openPopup` copies every `--booking-*` colour the trigger resolves
(`getComputedStyle`, empty values skipped) onto the popup host (`POPUP_THEME_PROPS` in
`embed.js`, kept equal to this list by `TestPopupThemePropsMatchTheList`). One rule
therefore covers both modes, `calnode-booking, [data-calnode-popup] { --booking-…; }`;
values on `:root` reach popups too, by inheritance. The values are copied when the popup
opens; a theme switch while it is open shows from the next opening. `window.Calnode.openPopup(slug, lang,
trigger)` takes the element to copy from as an optional third argument. The booking, manage
and directory pages read the properties from `:root` (operator Head HTML). The accent pair is the exception: the widget sets it inline on its host element
from `/public`, and the pages set it on `<body>`, so it stays per account.
`TestBookingColoursUseCustomProperties` fails on a colour written outside a
`var(--booking-*)` in `booking.css`, the widget's style layer and icons, and the page
templates; `frontend/src/booking-theme.test.ts` checks the computed colours in a real
browser, with and without a host rule.

**Built-in dark theme (opt-in).** `theme` on the widget selects a palette that ships with
Calnode: `light` (the default, today's look), `dark`, or `auto`, which follows the
visitor's `prefers-color-scheme`. A popup trigger takes it as `data-calnode-theme`
(`window.Calnode.openPopup(slug, lang, trigger, theme)`); the booking, manage and
directory pages take `?theme=light|dark|auto`, which Go renders as `data-calnode-theme`
on `<html>` (`pageTheme`, `booking_theme.go`) and keeps in the `calnode_theme` cookie,
the way `?lang=` is kept in `calnode_lang`. A query parameter rather than a setting,
because it is the linking site that knows whether it is dark: it can link the hosted page
with the same value it gives the widget, and the cookie carries that onto the Stripe
return and onto the manage page reached from the confirmation email, neither of which
carries the parameter.
Values are exact and lower case; anything else is ignored.

```html
<calnode-booking slug="intro-call" theme="auto"></calnode-booking>
<button data-calnode-popup="intro-call" data-calnode-theme="auto">Book a call</button>
<a href="https://booking.example.com/book/intro-call?theme=auto">Book a call</a>
```

The palette is one rule in `booking.css` (repeated inside `@media (prefers-color-scheme:
dark)` for `auto`; `TestBookingThemeAutoMatchesDark` keeps the copies equal) that sets
every property in the table, plus `color-scheme: dark` so native controls (select and
date popups, checkboxes, scrollbars) match. It is written as defaults, with no
`!important`, so a site's own values still win:

- **Widget:** the rule is `:host([theme="dark"])` inside the shadow root, and a page
  rule on the element, `calnode-booking { --booking-bg: … }`, wins over it (the outer
  tree wins the cascade for normal declarations). That includes `color-scheme`. A value
  the widget would only *inherit*, from `:root` or another ancestor, is replaced by the
  palette: with `theme`, set overrides on the element.
- **Popup:** the popup host carries the theme and links `booking.css` too, so the overlay
  and close button match; the trigger's resolved colours are copied onto the popup host
  and onto its widget, so a `[data-calnode-popup]` or `:root` value wins as before.
  `color-scheme` is copied too, but only when a rule on the trigger itself sets it (its
  computed value differs from the parent's), as a host rule on an inline widget would;
  an inherited value is not copied, so without such a rule the palette's stays.
- **Pages:** the selector is wrapped in `:where()`, zero specificity, so a `:root` rule
  in the operator Head HTML wins although it comes earlier in the document.

The accent pair belongs to the account, so the palette's accent (`#f9fafb` on `#111827`)
applies only to an account on the default accent, `#111827` (`accentFallback`): `embed.js`
(`applyAccent`, `DEFAULT_ACCENT`) and the pages (`themeOwnsAccent`) then leave it off the
element, and the light half of `auto` restores the default. A chosen accent stays on every
theme. The widget follows a later change of the attribute, so a site that switches its
own theme at runtime can flip it.

| Property | Dark value | Contrast (WCAG 2.x) |
|---|---|---|
| `--booking-bg` | `#111827` | |
| `--booking-surface` / `--booking-surface-muted` | `#1f2937` | |
| `--booking-text` | `#f9fafb` | 17.0 on bg, 14.1 on surface |
| `--booking-text-muted` | `#b4bbc6` | 9.2 on bg, 7.6 on surface |
| `--booking-text-subtle` | `#8b93a1` | 5.7 on bg, 4.7 on surface |
| `--booking-accent` / `--booking-accent-text` | `#f9fafb` / `#111827` | 17.0 |
| `--booking-border` | `#4b5563` | 2.4 on bg (dividers, like the light palette's 1.2) |
| `--booking-overlay` | `rgba(0,0,0,.7)` | |
| `--booking-danger` / `-bg` | `#f87171` / `#450a0a` | 6.4 on bg, 5.8 on its tint |
| `--booking-success` / `-bg` | `#4ade80` / `#052e16` | 10.2 on bg, 8.6 on its tint |
| `--booking-warning` / `-bg` | `#fbbf24` / `#451a03` | 10.6 on bg, 9.0 on its tint |
| `--booking-info` / `-bg` | `#38bdf8` / `#082f49` | 8.3 on bg, 6.5 on its tint |

All text pairs meet AA (4.5:1), including the subtle hints and weekday headers, which the
light palette does not (`#9ca3af` on white is 2.5:1). Borders stay below 3:1, as in the
light palette; inputs are also marked by their label and focus border (`--booking-text`).
`frontend/src/booking-theme.test.ts` asserts the palette, the AA ratios, `auto` under an
emulated `prefers-color-scheme`, that a host rule wins over `auto`, and that without the
attribute (or with `light`) nothing changes; `booking_theme_test.go` covers the page side.

- Svelte 5, SvelteKit 2 (adapter-static SPA), Vite 8 (Rolldown), Tailwind v4
  (`@tailwindcss/vite`), shadcn-svelte (nova style) + bits-ui, tailwind-variants 3,
  **tailwind-merge v3** (must match Tailwind v4 — v2 mis-merges v4 classes; memory
  `tailwind-merge-version`). `pnpm` only; `pnpm exec` for local bins (`pnpm dlx` has
  a Windows manifest bug).
- shadcn states styled via Tailwind `data-*` variants need `@custom-variant` remaps
  in `app.css` or they render silently unstyled — run `pnpm test:visual` after
  touching `ui/**`, `app.css`, or the theme (memory `shadcn-tailwind-variants`).
- Prefer a component's variant prop over a `class` override of its size default
  (e.g. button height) — overrides rely on tailwind-merge stripping the default.
- Control heights are compact `h-8` by default ("nova"); auth-screen CTAs use
  explicit `h-11`.

---

## 16. Deployment & control-plane direction

- Today: single self-hosted binary + SQLite. `make build` (frontend then backend),
  run `./calnode`.
- Direction: **instance-per-tenant** managed hosting. The foundational pieces are in
  place — envelope encryption, `PUBLIC_BASE_URL` split, version stamp, readiness gate.
  Custom domains: a tenant points `book.acme.com` at their instance;
  `PUBLIC_BASE_URL` drives booker-facing links/emails while `BASE_URL` stays the
  identity host for OAuth/admin. Managed SaaS provisioning is later/lower priority.
- **Behind a reverse proxy (Fly / Railway / nginx) — required:** forward the
  **original `Host` header**. The CSRF same-origin check (§6) compares the request's
  `Origin`/`Referer` against `Host`, so a proxy that rewrites Host would *false-block
  admin writes* (403). Fly and Railway preserve Host by default; a hand-rolled nginx
  needs `proxy_set_header Host $host;`.
- **Per-IP rate limits (§8) key on the TCP remote address by default**, and
  `X-Forwarded-For` / `X-Real-IP` / `CF-Connecting-IP` are not read at all. That is not
  an oversight: those headers are client-chosen values, so believing them unconditionally
  would let anyone split their own rate-limit bucket by sending a different one each
  request. Behind a shared proxy the limit therefore keys on the proxy's connection —
  fine for a per-instance Fly/Railway deploy, worth knowing for a fronting CDN.
  **`TRUSTED_PROXY_CIDRS`** (comma-separated CIDRs, a bare address meaning one host)
  opts in per network: for a peer inside one of those ranges, `TrustClientIP`
  (`internal/server/middleware.go`) resolves the client IP by walking `X-Forwarded-For`
  **right to left past trusted hops** and taking the first untrusted address, else the
  peer. Single-value vendor headers (`CF-Connecting-IP`, `X-Real-IP`, `True-Client-IP`)
  are never consulted, even from a trusted peer: the list names *networks*, not CDNs, so
  an ordinary reverse proxy in it forwards whatever the client sent, and the header
  itself carries nothing that says which hop wrote it. A CDN sets `X-Forwarded-For` too
  and its own ranges belong in the list, so the walk reaches the same visitor without
  believing a header for a reason the code cannot check. ⛔ Not the leftmost entry: the left
  of that header is whatever the original client sent, and every well-behaved proxy
  preserves it. A hop that does not parse ends the walk and falls back to the peer rather
  than being skipped, so one malformed entry cannot push the walk onto a value the client
  chose. `X-Forwarded-For` is read as **every** field line joined in order, not just the
  first, because a client's own line in front of a proxy that adds a second one would
  otherwise be the only thing the walk saw. Headers from an **untrusted** peer are never read, which is what keeps the
  default un-weakenable by a header. Resolution happens once, in the outermost
  middleware, and is carried in the request context.

---

## 17. Cross-cutting gotchas (read before editing)

1. **SQLite single connection** — never query inside an open cursor; materialize
   first (§4).
2. **All times UTC** in storage; convert at the edges. The slot busy-window must be
   widened for tz boundaries.
3. **Frontend is embedded at compile time** — `pnpm build` + rebuild Go to see
   changes.
4. **Two public templates drift** — keep `book.html` and `manage.html` in sync.
5. **tailwind-merge must track Tailwind major** (§15).
6. **Calendar side effects are best-effort** — the reconciler is the safety net;
   keep ops idempotent.
7. **Booking visibility / availability key on `booking_hosts`**, not `host_id`
   alone, or multi-host attendees become invisible / double-bookable.
8. **Public-page CSP is dynamic** — `publicCSP()` (tracking_settings.go) returns the
   strict default and relaxes only when head code-injection is configured (broad
   `https:` or the operator's `tracking_csp_allow`). Don't re-hardcode the CSP on the
   `book`/`manage`/directory handlers — route it through `publicCSP`. Person and
   team directories render the admin-configured head HTML once, after the shared
   tracking partial, matching booking/manage pages. Native GA4/GTM tags use the
   same consent banner on directories, including restoring stored consent.
9. **`FRAME_ANCESTORS` is the admin SPA's only, and it must stay that way.** Set it
   (space-separated `https://host[:port]` / `'self'`) and the handler under `/admin/`
   sends `Content-Security-Policy: frame-ancestors <list>` so an operator can embed the
   console in their own tooling. `internal/server`'s `FrameAncestors` middleware wraps
   `frontend.Handler()` and nothing else: the public booking pages keep
   `frame-ancestors 'none'` + `X-Frame-Options: DENY` unconditionally, because they are
   unauthenticated pages collecting names, emails and card details and clickjacking one
   is worth more than framing a console nobody reaches without a session.
   ⚠️ **Unset sends no frame header at all, which is what `/admin/` has always sent** —
   the SPA is framable by default. This setting deliberately does *not* add a default
   deny, since an opt-in flag must not smuggle in a behaviour change;
   `TestAdminSPA_sendsNoFrameHeadersWhenUnset` pins the current answer so changing it is
   a decision. No `X-Frame-Options` is sent beside the CSP either: that header has no
   allow-list form (`ALLOW-FROM` is dead), so the only value it could carry is
   `SAMEORIGIN`, which browsers apply *instead of* the CSP and would break the embedding.
   An entry that isn't `https://host[:port]` or `'self'` fails `config.Validate()` and the
   process **refuses to start** — a browser drops a source list it cannot parse, so a
   typo would otherwise leave `/admin/` more embeddable than with the setting unset.
   ⛔ **The CSP is only half of what an embed needs, and the other half is not
   configurable.** `calnode_session` is `SameSite=Lax` (`session.go`), so a browser does
   not send it on a subresource request from a **cross-site** parent. A console on an
   unrelated eTLD+1 may therefore frame `/admin/` after this setting and still get the
   login screen inside the frame, forever — the header permits the embed and the cookie
   declines to authenticate it. Working embeds are same-site: `'self'`, or a parent
   sharing `BASE_URL`'s registrable domain. Relaxing that means `SameSite=None; Secure`
   on the session cookie, which removes the CSRF protection the `Lax` default provides
   for every other route, so it is deliberately not offered as a setting.

---

## 18. Known gaps / deferred

- **Multi-host archiving interplay** — archive guard / upcoming-bookings / reassign
  count only the primary `host_id`; archiving a member who is a non-primary
  required/fixed host on upcoming bookings isn't blocked. **Accepted limitation**
  (degrades gracefully; offboarding is deliberate).
- **BIMI/avatar** for outbound email — not settable via headers; needs DMARC
  enforcement + a VMC if ever wanted.
- **Teams on personal Microsoft accounts** — `teamsForBusiness` is work/school only,
  so a personal Microsoft account can't auto-mint Teams links; the organizer must
  supply a manual link (validated, and surfaced in the editor hint).
- **The admin SPA does not fully lay out below ~600px.** *Phase 1 landed (#226/#227): the
  outer shell now stacks below `md` — the sidebar is an off-canvas drawer, a compact
  header carries the menu button, and content scrolls instead of clipping.* Still future
  work: the settings sub-nav (`frontend/src/routes/settings/+layout.svelte`, `flex gap-8`
  with a `w-44 shrink-0` nav) does not stack, so settings pages still squeeze their form
  column; and list/table views and multi-column forms need the phase 2/3 treatments.
  Measured before phase 1 on Settings → Profile at 535px: the shell reported a 151px
  client width and the form column 0. Affects every settings page, so that half is a
  breakpoint in the settings shell rather than per-page patching. The **public** booking
  surfaces are unaffected and are verified on mobile; this is admin-only.
- **LiveKit room is not translated** - the booking surfaces, emails and calendar invites
  ship in 12 languages (§23), but the in-browser meeting UI is ~45 hardcoded English
  strings. It has its own vanilla-JS asset pipeline and shares no string plumbing with
  the Go templates, so it needs a small runtime `t()` of its own. Separate work, not hard.
- **Plural rules are 2-form only** (§23) - every plural-bearing key splits on `n == 1` and
  nothing else. Polish and Russian ship despite that because their keys dodge the
  missing categories: durations use invariant abbreviations (`godz.`, `min`, `ч`), and
  `hostsLabel`'s `other`/`others` pair is correct for every count. Arabic still needs a
  CLDR plural-category selector before it can ship.
- **OAuth app verification** — the Google and Microsoft apps should go through
  publisher verification before wide public use to avoid "unverified app" warnings.

---

## 19. MCP server (agent interface)

A Model Context Protocol server is compiled into the binary on the official Go SDK
(`github.com/modelcontextprotocol/go-sdk`). `Handler.MCPServer()`
(`internal/handler/mcp.go`) builds one server instance exposing ten typed tools
(schema generated from Go structs): `list_event_types`, `get_event_type`,
`get_available_slots`, `create_booking`, `get_booking`, `reschedule_booking`,
`cancel_booking`, `list_bookings`, `get_meeting_notes`, `get_transcript`. `list_bookings` filters (`status`, `date_from`,
`date_to`, `event_type_id` as a slug, `host_id`, `team_id`) and pages (`limit`,
`offset`, with `total` in the result) through the same SQL path as the REST list
(§9) - it used to load everything and filter the slice in Go.
`get_event_type` returns an event type's intake
**questions** (required flags + options) + hosts so an agent can supply valid answers
to `create_booking` — without it the booking tools are subtly unreliable for event
types that have required questions.

- **Two transports, one server:**
  - **stdio** — the `calnode mcp` subcommand (`cmd/calnode/mcp.go`) boots the full
    stack via `server.BuildHandler` (the service-wiring half of `server.New`, factored
    out so both paths share it) and runs over `mcp.StdioTransport`. Logs go to
    **stderr** — stdout is the JSON-RPC stream.
  - **Streamable HTTP** — mounted at `POST /mcp` in `server.New` via
    `mcp.NewStreamableHTTPHandler`, wrapped in `RequireAuth` (API-key path is the
    intended caller; the session path stays same-origin-guarded). No SSE.
- **No parallel code path.** Tools call the same internal services as the REST
  handlers. The shared cores: `computeSlots` (slot generation, also behind `GetSlots`),
  `validateAnswersCore` (intake-answer validation, behind `validateAnswers`),
  `resolveBookingHostPool` (routing-mode host split), and the side-effect dispatchers
  `dispatchBookingConfirmation` / `rescheduleSideEffects` / `cancelSideEffects`. So an
  MCP booking fires calendar events, emails, webhooks, and reminders identically to a
  web booking.
- **Scope:** the management tools are **role-scoped** to mirror the REST model —
  `MCPCallerMiddleware` (after `RequireBearerToken`) binds the user+role to the request
  context, and the tools branch on it: members see/act on only bookings they host
  (`ListByHost`, host-scoped `Cancel`), admins/owner get the whole workspace
  (`ListAll`/`CancelByID`). The stdio transport has no bound caller → full access (local
  operator). `list_event_types`/`get_available_slots`/`create_booking` are the public
  booking surface: gated by `is_active` and by event-type visibility (`public` and
  `unlisted` bookable, `private` never), and unscoped apart from `skip_availability`
  below. Tools translate between the slug they expose as
  `event_type_id` and the internal booking id. Gap: `create_booking` does not yet honour
  an `idempotency_key` (REST-only).
- **Availability override (`skip_availability`, #270).** `create_booking` and
  `reschedule_booking` accept an
  optional `skip_availability` for a time the public calendar would never have offered,
  such as an appointment agreed on the phone. It is an admin action with a record, not
  "skip validation":
  - **What it skips:** minimum notice, `max_future_days` and the hosts' availability
    windows (weekly rules and date overrides) - the three rules in `validateBookingTime`,
    which takes the bypass as a parameter (`validateRescheduleTime` hands it through).
    `filterAvailableHosts`, which re-checks the same windows per host on create, still
    runs for round robin (see below) and is left out only for fixed and collective
    under a waived refusal, where every candidate has a seat and filtering would drop
    the host outside their hours from the booking instead of booking them.
    **Nothing else:** the overlap checks in `booking.Service.Create` and `Reschedule`,
    host resolution, intake answers, the paid-event refusal and, on create, the
    external calendar busy check (`calendarFreeHosts`) all still run. Reschedule has
    never had a calendar busy check, with or without the flag, so nothing is lost there. A time that collides with an existing booking is refused with the
    flag exactly as without it.
  - **Not in the past, flag or not.** Waiving minimum notice does not waive the floor
    underneath it: a start that has already passed is refused under the flag with
    `errStartInPast`, on create and on reschedule, and is never treated as a waivable
    availability refusal. Without the flag it stays the ordinary `errSlotUnavailable`
    for every caller; only `reschedule_booking` answers with the same explicit message
    in both cases, since "resend with `skip_availability`" would be wrong advice there.
  - **Who:** owners and admins only. `mcpAvailabilityOverride` (`mcp_oauth.go`) reads the
    caller bound by `MCPCallerMiddleware`; no tool argument can grant it. It runs before
    anything is loaded (on reschedule, before the member's "booking not found" check,
    so the refusal reads the same whether or not the booking exists), and anyone else
    gets an explicit tool error and no booking or change - the flag is never silently
    dropped, because that would book and look as if it had worked. The stdio transport
    has no bound caller and is refused too: there is no user to record.
  - **The record:** `bookings.availability_override_by` (migration 00080; nullable, no
    foreign key, so removing a user neither is blocked by it nor erases it) holds the
    acting user's id, written in the same INSERT as the booking, or in the same UPDATE
    as the new times. Flag and actor travel as one value (`overrideBy`, empty for none)
    from the tool down to the SQL, so the checks cannot be skipped without the id being
    stored. The column is not exposed in `bookingJSON`, which also serves the public
    create response, nor in webhooks.
  - **It means "where this booking currently sits".** `booking.Service.Reschedule` takes
    `overrideBy` and writes the column on every move: a reschedule under the override
    names whoever made that move (replacing an earlier actor), and every ordinary
    reschedule clears it to NULL - through MCP, the admin REST endpoint or the guest's
    manage link alike, since all three go through `Reschedule`. The gate hangs on the
    target time, not on the booking's history: a booking placed by an override can be
    moved into a normal slot by anyone who could move it anyway.
  - **Reschedule refusals are told apart.** Without the flag, a target that fails notice,
    window or hours is refused by `reschedule_booking` with a message naming the reason
    and the flag (`errRescheduleOutsideAvailability`); a collision keeps "that time slot
    is no longer available". Only the MCP wording differs - REST and the manage page
    keep their messages.
  - **Recorded only when it was needed.** The rules are always evaluated;
    `validateBookingTime` waives a refusal under the flag and reports that it did. For
    a time that is normally bookable the flag changes nothing: the ordinary path runs
    (including `filterAvailableHosts` on create) and the column stays NULL - or, on a
    reschedule, is cleared like on any ordinary move - so it never claims an override
    for a booking that sits in a regular slot.
  - **Round robin keeps the host filter under the flag.** A waived refusal may have been
    minimum notice or the booking window, which say nothing about hours, so the
    rotation still gets only the hosts within theirs and cannot land on an out-of-hours
    host while an in-hours one is free. Only when the filter finds nobody within hours
    (the hours rule itself was waived) does the rotation pick among all candidates. The
    booking is recorded either way, because a refusal was waived.
  - **Round robin: the one case decided after the rules.** There the slot "exists" as
    soon as one rotation host is within hours, so the rules can pass while every such
    host is already taken (overlap or calendar busy). Under the flag, and only when
    `filterAvailableHosts` actually removed someone, `createBookingForSlug` then tries
    once more with exactly the hosts the filter removed - through the same calendar
    busy and overlap checks. That pool holds nobody within their hours, so the booking
    lands on a rotation host outside their hours by construction, and is recorded as
    an override. Without the flag the refusal stands as before.
  - **Where:** the MCP tools only. REST, the public booking page, the manage page, the
    assistant and the admin UI pass "no override" explicitly; the new parameters on
    `validateBookingTime`, `validateRescheduleTime`, `createBookingForSlug` and
    `Service.Reschedule` make every caller say so.
- **Authorization — the "Connect" flow** (`mcp_oauth.go`, `mcp_oauth_authorize.go`):
  Calnode is its own **OAuth 2.1 authorization server** for the `/mcp` resource, so an
  agent (Claude, ChatGPT) adds the server by URL and clicks **Connect** instead of
  pasting a key.
  - `/mcp` is guarded by `auth.RequireBearerToken(VerifyMCPBearer)`; a `401` advertises
    `/.well-known/oauth-protected-resource` (RFC 9728), which points at the AS metadata
    `/.well-known/oauth-authorization-server` (RFC 8414).
  - Clients self-register at `POST /oauth/register` (RFC 7591 DCR; public PKCE clients).
    `GET/POST /oauth/authorize` checks for a Calnode session — if absent it bounces
    through the **existing Google/Microsoft login** (via a `post_login_redirect` cookie
    that `finishOAuthLogin` honours) and back to a **consent** screen. `POST /oauth/token`
    does PKCE-S256-verified `authorization_code` and rotating `refresh_token` grants.
  - Tokens are opaque, **SHA-256-hashed** in `oauth_access_tokens` (migration 00033);
    `VerifyMCPBearer` accepts either an OAuth access token or a `cno_` API key, so
    scripted callers keep working. The worker purges expired `oauth_auth_codes`.
  - The slick Connect UX needs the server on **HTTPS** with valid metadata (deployed
    instance); `http://localhost` works for stdio/manual testing but not the remote
    connector UI.
  - **Connected apps** admin page (`/connections`, `GET`/`DELETE /v1/oauth/connections`)
    lists the grants a user authorized and revokes one (deletes the token → immediate
    loss of `/mcp` access). Per-user scoped, like API keys.
    The page also surfaces the connector URL itself (`<origin>/mcp`) with a copy button -
    it previously listed grants without ever saying how to create one. The URL is built
    from `window.location.origin`, not a configured `BASE_URL`: whatever host the admin
    reached the page on is by definition resolvable, whereas a configured value can be
    stale or internal. Copy failure is surfaced explicitly, because `navigator.clipboard`
    is unavailable outside a secure context and a self-hosted instance on plain http is
    exactly that case.

**MCP surface — design decision (2026-06-22).** The MCP intentionally exposes only the
**booking lifecycle** (discover → slots → book → view/list/reschedule/cancel), not
Calnode's full ~88-endpoint surface. Event-type CRUD, availability rules/overrides,
members/teams, calendar connections, webhooks, branding/email/tracking settings, and
key/connection management are **deliberately not exposed**. Rationale: every tool we
open is additional attack surface and agent-confusion surface, and must be kept
role-safe across transports — so we don't open capabilities just because we can. We
will **revisit and reassess in the near future once there's evidence of demand**; the
likely first expansion (per the PRD's AI roadmap) is **availability** (read +
natural-language set), then event-type creation. When we do expand, prefer narrow,
purpose-built tools over a generic "call any endpoint" tool.

**Roles & permissions — design decision (2026-06-22).** Roles are **fixed**
(owner / admin / member) with hard-coded capabilities, enforced identically across the
REST API, the admin UI, and the MCP tools. Configurable RBAC (a per-role permission
matrix the owner edits) was **deliberately deferred** — it's the industry norm to ship
fixed roles, the PRD scopes "advanced RBAC" to a later paid add-on, and a matrix would
multiply the enforcement/test surface across three call sites (a misconfiguration =
privilege escalation). The role-scoping is forward-compatible: tools compute
"can this user do X" from the bound caller's role (`mcpCallerScope`), so a future config
layer would change only *how* that's computed, not the call sites. If a real need
appears, prefer a few **targeted toggles** (e.g. "members may connect agents", "members
see team-wide bookings") over a general matrix.

---

## 20. LLM layer (conversational booking)

Optional, off by default, configured like SMTP (PRD §8.11). The core stays LLM-free; AI
is purely additive and degrades gracefully — if it's off or unreachable, every surface
falls back to the deterministic slot picker.

- **Provider config** (`internal/llm`, `llm_settings.go`, migrations 00034/00035): a
  dependency-free client for any **OpenAI-compatible** chat-completions endpoint —
  `{endpoint, model, api_key}` stored on `server_settings` (key encrypted), set in
  **Settings → AI** with a test-connection ping. Provider/model are config, not code.
  `Handler.getLLM()` returns nil when off. Verified live with **MiniMax M3**.
- **Conversational booking** (`booking_assistant.go`): `POST /v1/event-types/{slug}/assistant`
  runs an LLM **tool-loop scoped to one event type** — the model drives `find_available_slots`
  (→ `computeSlots`) and `book` (→ `createBookingForSlug`, the same creation core as MCP/REST).
  Key invariants: the LLM does **NL → constraints + ranking, never time arithmetic** (the
  deterministic engine computes availability); it **never sees raw calendar data** — only
  computed windows + public config (privacy by construction); name/email + a booker confirm
  are required before `book` commits. Reasoning models' inline `<think>` is stripped; the
  prompt enforces brevity. Public + anonymous, so it's rate-limited (15/min/IP) with
  conversation/iteration/token caps.
- **Streaming:** replies stream token-by-token. `llm.ChatStream` parses the provider's SSE;
  the endpoint content-negotiates — `Accept: text/event-stream` runs the tool-loop with
  ChatStream and emits `{token|status|done|fallback}` SSE events (`<think>` stripped on the
  fly), while other callers keep the one-shot JSON path. (Gotcha: the request-logging
  `responseWriter` embeds the RW interface, which doesn't promote `Flush` — it has an
  explicit flush-transparent `Flush()` so streamed responses aren't buffered.)
- **Admin instructions:** the base prompt (`assistantBaseRules`) is **code-owned** (the
  tool-calling contract + safety) and not editable; admins append free-text **"Additional
  instructions"** (tone/business context) shown alongside a read-only view of the base.
- **UI surfaces:** a floating launcher → **drawer** plus a subtle inline **"Book by chat"**
  link on the booking page (`book.html`), and the **inline link only** on the embed widget
  (`embed.js`) — no global floating button there, to avoid colliding with the host site's
  own widgets. Shared `.asst-*` styles live in `booking.css`; `/booking.css` is
  **content-hash cache-busted** (`?v=`) on the page `<link>` tags so CSS edits ship without
  a stale-cache wait. The **manage page is deliberately excluded** — it's reschedule/cancel
  context, and conversational AI's payoff is first-booking acquisition (a reschedule chat is
  deferred until there's demand evidence).

---

## 21. Payments (Stripe) — paid bookings

Optional, off by default, configured in **Settings → Payments** (one Stripe account per
instance — instance-per-tenant, so no Connect/marketplace logic; the workspace keeps 100%).
`internal/stripe` is a dependency-free client: Checkout Session create, session fetch, refund,
and webhook signature verification (HMAC-SHA256 over `t.payload`, constant-time, 5-min tolerance).

- **Price** is per event type (`price_cents` + `currency`; 0 = free → today's flow untouched).
  A price can't be saved unless Stripe is configured.
- **Pay-then-book with a held slot.** The booking is created as a normal `confirmed` row so the
  existing double-booking guard reserves the slot, but with `payment_status='pending'` and all
  confirmation side-effects **deferred**. (A separate `payment_status` column avoids a SQLite
  rebuild of the `bookings.status` CHECK.) The booker is redirected to Stripe Checkout.
- **Webhook confirms.** `POST /v1/stripe/webhook` (public, signature-authenticated) handles
  `checkout.session.completed` → `confirmPaidBooking` flips `pending→paid` (idempotent via a
  conditional UPDATE), records the charged amount, and **dispatches side-effects in the
  background** (acks in <200ms, well under Stripe's retry window). `checkout.session.expired`
  (+ a 45-min worker backstop) releases unpaid holds, freeing the slot.
- **Refund on cancel** for paid bookings — fires from the shared `cancelSideEffects`, so admin,
  manage-link, and MCP cancels all refund.
- **Surfaced everywhere:** `payment_status`/`amount_paid_cents`/`amount_paid_currency` ride on
  `booking.Booking` → REST (`GET` single + list), MCP (`get_booking`/`list_bookings`), and the
  webhook payload (default fields, omitempty so free bookings are unchanged); a `$` chip in the
  admin bookings list; price on the booking page + embed; and `value`/`currency`/`is_paid`/
  `transaction_id` in the dataLayer conversion event (free + paid paths). Agents/assistant can't
  pay, so paid events are rejected on the shared booking core (Checkout is booking-page only).

---

## 22. Built-in video meetings (LiveKit)

Self-hostable video as a booking **location type** (`event_types.location_type = "livekit"`),
backed by a LiveKit server (Cloud or self-hosted — same config in Settings → Video). Deliberately
**SDK-free server-side**: all tokens are hand-signed HS256/HMAC, so there's no Go SDK to vendor.
The browser room is **vanilla JS + a vendored client SDK** (`assets/livekit-client.umd.min.js`),
not part of the Svelte SPA.

**Pieces.** `internal/livekit/` — `livekit.go` (token signing/verifying), `admin.go` (Twirp admin
API + Egress, `DeleteRoom`/`UpdateParticipant`/`ListParticipants`/`UpdateRoomMetadata`/egress).
`internal/handler/livekit_room.go` (token exchange, host auth, host-control endpoints) +
`livekit_recording.go` (record start/stop, recordings list/download, webhook sink). Room UI =
`templates/livekit-room.html` + `assets/livekit-room.js` (both `go:embed`-ed in the handler pkg —
a Go rebuild is needed after editing them, independent of the SPA build).

**Three token kinds (do not conflate):**
1. **Room token** — opaque HMAC blob (`{r:room, e:exp, role}`) embedded in the booking's join URL.
   No LiveKit grant, so the API secret never ships to the browser and the link can't be replayed
   past the booking window. Signed/verified with the per-instance `roomKey`.
2. **Access token** — the real LiveKit HS256 JWT (video grants) the SDK joins with; minted on
   demand by the token-exchange endpoint. `VerifyAccessToken` re-checks it server-side for the host
   model below.
3. **Admin token** — short-lived HS256 JWT (room-scoped or server-level grant) for Twirp calls.

**Host authority — `authorizeHost`, the key invariant.** Two booking links exist (attendee +
host). A host action is authorized if the caller is **either**:
- the **durable host** (`hostRoomOrOwner`) — holds a host *room token*, OR is the signed-in booking
  owner (so an owner who opened the attendee link still drives the meeting); **or**
- the **current reassigned host** — proven by verifying their *access token* (`VerifyAccessToken`)
  and confirming that identity currently has `metadata="host"` via `ListParticipants`.

Clients therefore send **both** `t` (room token) and `at` (access token) on every host call.
Reassignment only flips a participant's metadata; without the access-token path a temp host would
have the badge but no server-side power — `authorizeHost` is what closes that. **Reclaim host is
durable-host-only** (a temp host can never reclaim). **Single host:** any host join calls
`demoteOtherHosts` (metadata→`"attendee"`); clients downgrade only on the explicit `"attendee"`,
never on a transient/empty metadata event.

**Recording (Egress).** Room-composite egress → the **Litestream backups bucket** (`LITESTREAM_*`
env), `recordings/` prefix; rows in a `recordings` table (status `active`→`complete`/`failed`,
`object_key` set at **start**). **Finalization does not depend on the webhook**:
`finalizeActiveRecording` stops the egress and marks the row complete on RecordStop / EndRoom /
host-leave; a startup sweep closes orphaned `active` rows (so a stuck row can't block re-recording
in a reused room). Downloads are presigned SigV4 GETs (`s3presign.go`). The webhook only *enriches*
(accurate duration, file-ready confirmation).

**Webhook — single sink.** LiveKit allows one webhook URL per project, so `POST
/v1/livekit/webhook` (`LiveKitWebhook`; legacy alias `/v1/livekit/egress-webhook`) receives **every**
project event. Each is signature-verified (`VerifyWebhook`, API key/secret); we act only on
`egress_started/ended/failed` (banner flag + finalize row) and `room_finished` (stop a straggling
egress), and 200-ACK + drop the rest (`room_started`, `participant_*`, `track_*`, …). The **egress
lifecycle is the source of truth** for the recording banner flag, so the indicator self-heals
regardless of which path started/stopped it. *Lifecycle events (attendance, duration) are received
but not yet persisted — see PRD Phase 4.*

**Shared room state = metadata.** Room metadata is one JSON blob `{recording, allowShare}`, pushed
to all clients via LiveKit's `RoomMetadataChanged`. **Always `mergeRoomMeta` (read-merge-write)** —
overwriting would clobber the other flag. The recording banner is an in-room overlay, hidden by
`showOnly` off the room view. Attendee screen-share defaults **off**, enforced via
`canPublishSources` (token mint + live `UpdateParticipant`), not just UI-hidden.

**Deferred:** notetaker/transcription (`calnode-notetaker` agent dispatch → transcript callback →
LLM summary) — the next build; consent-gated (§8.11/§15 of the PRD).

---

## 23. Languages (i18n)

Calnode ships **12 locales**: `en` (source) · `es` · `fr` · `fr-CA` · `de` · `el` · `it` · `nl` · `pl` · `pt` · `ru` · `sv`. `de-x-neutral` is an opt-in wording variant, never offered in the switcher. The admin SPA catalogue is a separate system (`en`, `fr`, `de`, `nl`; only English is bundled, the others load on selection).

`fr-CA` is the first **regional** locale, and it is a separate file rather than a fallback
because the differences are real: `courriel` not `e-mail`, `reporter`/`report` not
`reprogrammer`/`reprogrammation`, `renseignements personnels` never `données personnelles`
(the Quebec statutory term), no space before `!` `?` `;` where France puts one, and CLDR
itself disagrees on one abbreviation — `month_short_jul` is `juill.` in fr-CA and `juil.` in
fr, which is exactly what `TestDateTablesMatchCLDR` exists to catch. Both keep the 24-hour
clock and the day-month `date_format`. Currency and percent take a non-breaking space before
`$` and `%` in Canadian French; no key carries either today, so the rule is recorded here
rather than applied. A visitor sending `fr-FR` or plain `fr` is unaffected — the matcher
picks the exact tag first (pinned in `TestResolve`).

### What is translated, and what is not

Translation covers the surfaces a **booker** sees, and the admin SPA through its own
catalog. It deliberately stops at the LiveKit room and at content the operator wrote.

| Surface | Translated? |
|---|---|
| Booking page (`book.html`) | yes |
| Manage page (`manage.html`) - reschedule/cancel | yes |
| Embed widget (`embed.js`) | yes |
| The four emails (confirm / cancel / reschedule / reminder) | yes - in the booker's language |
| Host and operator emails (new-booking, cancellation and reschedule notices to the host; login link, password reset, team invitation, email-settings test) | yes - in the operator's fallback language |
| Calendar invite title + description | yes |
| Conversational booking assistant | yes (replies in the visitor's language) |
| **Admin SPA** (`frontend/`) | **yes** - `en` + `fr` + `de` + `nl` (`frontend/src/lib/i18n/`); English is source of truth |
| **LiveKit room** (`livekit-room.html` + `livekit-room.js`) | **no** - see below |
| **Admin-authored content** (event names, descriptions, intake questions, custom email copy) | **no** - stored as the operator typed it; an untouched default email note is translated, see §12 |
| IANA timezone identifiers | no - shown as `Europe/Berlin`, not localized |

The admin SPA is a separate catalog from the booker locales. `frontend/src/lib/i18n/`
ships nested JSON (`en.json` source of truth, `fr.json` a native-speaker translation,
`de.json` and `nl.json` contributed translations without a separate native review).
`t` / `tr` look up a dotted key, interpolate `{placeholders}`, and fall back to English
then to the key itself. Only English is bundled; every other catalogue is a dynamic import
(`loadCatalog`) fetched when that locale is first selected, so an English admin never
downloads the others. The locale store only switches once the catalogue is in, and the
root `+layout.ts` holds the first render until the starting locale's catalogue has loaded,
so nothing flashes in the wrong language. If the import fails, the locale still applies and
every string reads as English. Locale resolution is client-side: a stored preference
(`localStorage` key `calnode-admin-locale`, set from Settings → Profile → Preferences)
wins, then `navigator.languages` (`fr-CA` → `fr`), then English. Dates and times in the
admin use `Intl` with that tag; the operator's existing `date_format` / `time_format` /
`week_start` prefs still apply. Adding an admin locale is copy-the-JSON plus two
registrations in `catalog.ts` (a loader and a display name) — see CONTRIBUTING.md.

**The LiveKit room is the remaining hole.** ~45 strings in the in-browser meeting UI
(join/leave, mute, screen share, recording banner, consent prompts, chat) are hardcoded
English. It was excluded because the room is vanilla JS with its own asset pipeline
(`go:embed`-ed in the handler package, not the SPA build) and shares no template or string
plumbing with the booking surfaces, so it needs its own small runtime `t()` rather than a
reuse of `{{call .T}}`. Not hard; just genuinely separate work. Tracked in §18.

Admin-authored content is a deliberate non-goal, not an oversight: an operator serving a
German market writes their event descriptions in German, and a German visitor then gets a
coherent page. The mismatch only shows for an operator serving several languages at once,
which per-locale content overrides would solve if it is ever asked for.

### How a locale is resolved

Per request, in `internal/handler/i18n.go`, highest priority first:

1. `?lang=<code>` override (the footer language switcher sets this)
2. `Accept-Language`, negotiated with `golang.org/x/text/language`'s matcher - so
   `de-AT` resolves to `de`, and a list like `ja;q=0.9,es;q=0.5` falls through to Spanish
   rather than giving up
3. The operator's **fallback language** setting (Settings → Branding), used only when
   *nothing* matched. `confidence == language.No` is what separates "no match" from a
   weak-but-real match; a real match is never overridden by the fallback
4. English

The booker's resolved locale is **persisted on the booking** (`booking_attendees.locale`,
migration 00051) so that later emails - reminders, cancellations, the reschedule notice -
arrive in the language they booked in, not the language of whoever triggered the send.
Host-facing sends never use the attendee's locale: the host notifications use the
**operator's language**, which is `server_settings.fallback_locale` (Settings → Branding).
`applyHostInvite`
sets it on `BookingData.HostLocale` for every host send (new booking, reschedule,
reassignment, cancellation), and the mailer swaps it in for `Locale`. The login link,
password reset, team invitation and the email-settings test message use it too
(`operatorLocale`). With no or an unknown fallback setting the locale is nil and these
emails are English.

Pages that vary on this send `Vary: Accept-Language, Cookie`; the public event-type JSON
endpoint adds it with `Header().Add` so it does not clobber the CORS middleware's
`Vary: Origin`.

### Adding a language is adding one file

`internal/i18n/locales/<code>.json`. That is the whole change - no Go, no template, no
frontend edit. `init()` globs the directory, and the language switcher, the fallback-language
dropdown, and the public API payload all read `SupportedLocales()`. This was verified by
adding six locales at once without touching code.

Go's stdlib has **no locale data**, so anything a `time` format string would normally give
you is a key in the JSON instead (`internal/i18n/datetime.go`): `date_format`, `clock_format`,
`dow_short_*`, `month_short_*`. That also makes per-language date shape expressible - German
carries its own `date_format` for the ordinal period ("Mo, 22. Jun 2026").

A locale does **not** have to be complete to merge. Partial catalogues are supported: any
key a locale lacks falls back to English at lookup time (`Locale.T`), so a translation can
land in stages instead of in one block. The practical reason is that nobody translates 169
strings in one sitting, and requiring completeness made an in-progress language
unmergeable - which is how community translations quietly die.

The other half of that bargain is `MinCoverage` (80% of the English keys). A locale at or
above it is offered to visitors: the language switcher, `Accept-Language` matching and the
public API payload all read `SupportedLocales()`, which filters on it. A locale below the
floor still exists and `?lang=<code>` still resolves, so whoever is translating it can
check their work in situ, but no visitor is served a mostly-English booking page by
accident. The floor is set with headroom because the English catalogue grows: adding
strings can push a locale under it, and that is the signal to chase the translators.
Startup logs a line for every locale it withholds and why.

Three guards police a new file (`go test ./internal/i18n/`):

- `TestLocalesHaveNoUnknownKeys` - no key that English does not have. A missing key is
  fine now (that is the fallback), but an unknown one is always a typo or a renamed key
  and would render for nobody. This replaced `TestAllLocalesHaveTheSameKeys`, which
  asserted set equality in both directions and therefore rejected the in-progress locales
  the floor exists to support.
- `TestAllLocalesHaveMatchingFormatVerbs` - uses `fmt` **itself** as the oracle, so a locale
  that drops or reorders a `%s`/`%d` fails the test instead of emitting `%!(EXTRA…)` to a
  booker. An earlier hand-rolled parser for this was unsound (it missed indexed verbs like
  `%+[2]d`); do not reintroduce one.
- `TestDateTablesMatchCLDR` - shells out to `node` and compares every `dow_short_*`,
  `month_short_*` and `clock_format` against `Intl`, skipping if node is absent. This is the
  only check that can tell `dim.` from `dim`, or catch a 12h/24h call that is wrong for the
  language. It caught a real drift on first run (`es` had `sep` where CLDR says `sept`).

`TestOfferedLocalesMeetCoverageFloor` pins the invariant the three guards do not: nothing
below `MinCoverage` is ever in `supported`.

Two traps:

- **Filenames must be BCP-47 canonical.** `pt-br.json` is wrong - `language.Make("pt-br")`
  canonicalizes to `pt-BR`, and the mismatch used to return a nil `*Locale` for an exact
  match. Fixed and regression-tested, but name the file correctly anyway.
- **Tests use `ja`/`ko` to mean "a language we do not ship."** If you ever add one,
  `assertUnsupported` / `requireUnsupported` fail loudly and name the fixture to change.
  That guard exists because `fr`/`de` used to play that role and silently became wrong the
  day those languages shipped.

### Translation quality

**Most non-English locales are LLM drafts with no native review, and none has had a full
native read.** The structure is
verified by the guards above; the *wording* is not. `pl` is the partial exception: it was
contributed and grammar-checked by a native speaker in #216/#220, though two developer
edits (the CLDR date forms and `innych`) went in on top of his text. Register was chosen per language rather
than uniformly (`fr`/`de`/`it`/`pt` formal, `es`/`nl`/`sv` informal), matching what business
booking pages do in each market, but that too is unreviewed. Corrections via PR are welcome
and are the expected path to improving them. Do not describe a language as production-quality
in marketing copy without a speaker reading the booking page, the manage page, and the four
emails end to end.

### Known limitations

- **Plurals are 2-form only** (`duration_hour_one` / `duration_hours`). Polish and
  Russian ship because their plural-bearing keys use invariant abbreviations; a language
  with richer categories and inflected plural nouns (Arabic, for instance) needs a real
  plural-rule selector first.
- **`clock_format` is a boolean, not a pattern**, so "14:30 Uhr" or "14時30分" are not
  expressible - only 12h vs 24h.
- **No RTL layout support** (declared out of scope).
- **No automated visual harness** for the Go-template surfaces, so per-language layout
  checks (long German compounds overflowing buttons) are manual, desktop and mobile.

---

## 24. Changelog

This doc tracks the code; when you change behaviour in an area above, update the
matching section in the same PR. Notable rounds:

- **2026-11-02 — Admin SPA i18n (`en` + `fr`).** The SvelteKit admin (`frontend/`) is no
  longer English-only. A small client-side catalog in `frontend/src/lib/i18n/` drives
  chrome, list pages, the event-type editor, settings, and auth screens. Locale comes
  from Settings → Profile (stored in `localStorage`) with a browser-language fallback;
  missing keys fall back to English. Booker-facing locales (`internal/i18n/locales`)
  are unchanged. The LiveKit room stays English (§18).

- **2026-08-20 — Multi-language public surfaces (8 locales).** Booking page, manage page,
  embed widget, the four emails, the calendar invite and the booking assistant now render in
  `en es fr de it pt nl sv` (new §23). Locale is negotiated from `Accept-Language` with a
  `?lang=` switcher and an operator fallback setting, and is **stored on the booking**
  (migration 00051) so reminders match the language the booker used. Adding a language is
  adding one JSON file - proven by adding six at once with no code change. Go has no locale
  date data, so the date tables are keys in the JSON, cross-checked against `Intl`/CLDR by a
  node-backed test. **Not translated at the time: the admin SPA and the LiveKit room**
  (§18). The admin SPA gained `en`/`fr` in 2026-11; the room is still English.

- **2026-06-30 — Cookie consent + legal links + shared book/manage partials.** Native
  GA4/GTM (Settings → Tracking) is now consent-gated on book.html **and** manage.html:
  nothing loads, no `_ga*` cookies are set, until the visitor Accepts a banner
  (180-day `calnode_consent` cookie; footer "Cookie settings" reopens it; Decline
  clears `_ga*`). Operator Privacy/Terms URLs (Settings → Branding → Legal links,
  migration 00046) render in both pages' footers and from the banner. The
  operator-injected Head HTML path stays ungated (trusted code, unchanged); the embed
  widget has neither — it runs inside the customer's own site, which owns its own
  analytics/consent. Landed alongside a shared-partials refactor:
  `internal/handler/templates/_shared.html` ({{define}}s parsed into BOTH the book
  and manage template sets) now holds the consent/tracking/footer chrome, the
  `calendarGrid` partial (month-nav + day grid), and `eventMeta` (duration/location/
  price) — one source instead of copy-pasted markup. A cross-surface contract test
  (`booking_surfaces_contract_test.go`) additionally pins the structural hooks shared
  with **embed.js** (a separate vanilla-JS web component the Go partials can't reach)
  so CI fails if the three booking surfaces drift apart.

- **2026-06-25/26 — Built-in video (LiveKit).** Full subsystem (see §22): SDK-free hand-signed
  tokens, vanilla-JS room app, host controls (end-for-all, single-host reassign/reclaim, attendee
  screen-share toggle), recording (Egress→S3, finalize-on-stop + startup sweep, presigned
  downloads), single signature-verified webhook sink driving a self-healing recording banner.

- **2026-06-23 — Zoom + Stripe paid bookings.** Per-host Zoom OAuth (meeting links minted under
  the assigned host's account; a meeting-link provider, independent of the calendar).
  Stripe pay-then-book (held slot → Checkout → webhook-confirm → refund-on-cancel); payment is
  first-class across REST/MCP/webhooks/tracking. New §21.

- **2026-06-22 — LLM layer (conversational booking).** Optional BYO-LLM (OpenAI-compatible,
  off by default; Settings → AI). Public `…/assistant` tool-loop over the deterministic
  cores (no raw calendar data; LLM doesn't do time math); floating drawer + inline link on
  book.html, inline link on the embed widget; admin "Additional instructions" over a
  code-owned base prompt; `<think>` strip; booking.css content-hash cache-busting. Manage
  page intentionally excluded. New §20.

- **2026-06-22 — Native MCP server + OAuth "Connect".** A Model Context Protocol
  server compiled into the binary (official Go SDK) with 10 tools over **stdio**
  (`calnode mcp`) and **Streamable HTTP** (`/mcp`) — the 8 booking-lifecycle tools plus
  `get_meeting_notes`/`get_transcript` (notetaker outputs, host-scoped read-only); tools reuse the REST services via
  extracted shared cores (no parallel code path). Calnode is its own **OAuth 2.1 AS**
  (discovery + DCR + PKCE auth-code/refresh + consent reusing the existing SSO login;
  migration 00033) so agents connect by URL + click Connect; a `cno_` API key still
  works. Tools are **role-scoped** (members → own bookings only). **Connected apps**
  admin page (`/connections`) to revoke grants. Fixed roles kept; configurable RBAC
  deferred (see the design note above). New §19. Fixes this round: RFC 9207 `iss` on
  the auth response, and consent-page `form-action` CSP must allow the client redirect
  origin (else the post-consent redirect to the client is blocked).
- **2026-06-21 — Microsoft 365 + multi-provider calendar.** A **calendar provider
  abstraction** (`internal/calendar` `Provider` + `Service`), the **Microsoft 365 /
  Outlook** provider (Graph free/busy, create/reschedule/cancel, **Teams** links),
  **multi-tenant + personal** Microsoft support (`MICROSOFT_TENANT=common`),
  **work/personal account-kind** detection (id_token `tid`, migration 00032),
  **provider-matched** meeting-link generation with manual fallback, **save-time
  location validation** for every type + smart default + picker reorder, and
  **Microsoft OAuth sign-in** (`/v1/auth/microsoft/*`, identity-only). Touched §3,
  §4, §6, §10. Known constraint: Teams auto-links need a work account (§18).
