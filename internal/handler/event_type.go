package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/mailer"
	"github.com/calnode/calnode/internal/uid"
)

const (
	defaultMsgConfirmation = mailer.DefaultNoteConfirmation
	defaultMsgCancellation = mailer.DefaultNoteCancellation
	defaultMsgReschedule   = mailer.DefaultNoteReschedule
	defaultMsgReminder     = mailer.DefaultNoteReminder
)

type eventTypeJSON struct {
	AllowPhoneCall      bool    `json:"allow_phone_call"`
	ID                  string  `json:"id"`
	Slug                string  `json:"slug"`
	Name                string  `json:"name"`
	DisplayOrder        int     `json:"display_order"` // lower first on public directories; ties sort by name, then slug
	Description         *string `json:"description"`
	DurationMinutes     int     `json:"duration_minutes"`
	SlotIntervalMinutes int     `json:"slot_interval_minutes"`
	LocationType        string  `json:"location_type"`
	LocationValue       *string `json:"location_value"`
	RoutingMode         string  `json:"routing_mode"`
	RRStrategy          string  `json:"rr_strategy"`
	BufferBeforeMinutes int     `json:"buffer_before_minutes"`
	BufferAfterMinutes  int     `json:"buffer_after_minutes"`
	MinNoticeMinutes    int     `json:"min_notice_minutes"`
	MaxFutureDays       int     `json:"max_future_days"`
	MaxActiveBookings   int     `json:"max_active_bookings"`
	IsActive            bool    `json:"is_active"`
	// ShowTakenSlots renders already-booked times greyed out on the booking page
	// instead of omitting them. Off by default: the slots endpoint is public, so this
	// makes the host's booked hours legible to anyone with the link (#19).
	ShowTakenSlots bool `json:"show_taken_slots"`
	// AnswersInHostEmail lists the attendee's intake answers in the host's new-booking
	// email. Off by default: answers are often the sensitive part of a booking, and only
	// the host's own email carries them, never the attendee's or the calendar event (#264).
	AnswersInHostEmail bool `json:"answers_in_host_email"`
	// RedirectURL is where the booking page sends the booker after a confirmed booking
	// (nil = no redirect; the page shows its own final confirmation). Absolute https, no
	// credentials: validRedirectURL. RedirectWithBookingID appends ?booking_id=. (#268)
	RedirectURL           *string `json:"redirect_url"`
	RedirectWithBookingID bool    `json:"redirect_with_booking_id"`
	// ShowNextAvailable shows the next free time above the booking page's time list, as a
	// button that opens that day. Off by default (#254).
	ShowNextAvailable bool `json:"show_next_available"`
	// InviteDelivery is who sends the booker's calendar invite: "calendar" (each host's
	// connected calendar, from the host's own address), "calnode" (Calnode's own .ics,
	// from the instance sender, so no host address reaches the booker) or "none" (no one:
	// guestless host events and no .ics, for integrations that send their own invite).
	// See migrations 00068 and 00071.
	InviteDelivery string `json:"invite_delivery"`
	// Visibility is how the type is exposed: public / unlisted / private (and
	// internal, once step 2 lands). See visibility.go for the single definition of
	// what each state means. Replaces the old is_public boolean (#272).
	Visibility      Visibility `json:"visibility"`
	CreatedAt       string     `json:"created_at"`
	MsgConfirmation *string    `json:"msg_confirmation"`
	MsgCancellation *string    `json:"msg_cancellation"`
	MsgReschedule   *string    `json:"msg_reschedule"`
	MsgReminder     *string    `json:"msg_reminder"`
	// MsgGreeting overrides the conversational assistant's opening line for this event
	// type. Unlike the Msg* fields above, nil/empty means "no override" — the assistant
	// falls back to the locale-keyed default greeting, not a fixed English seed.
	MsgGreeting      *string `json:"msg_greeting"`
	SubjConfirmation *string `json:"subj_confirmation"`
	SubjCancellation *string `json:"subj_cancellation"`
	SubjReschedule   *string `json:"subj_reschedule"`
	SubjReminder     *string `json:"subj_reminder"`
	PriceCents       int     `json:"price_cents"` // 0 = free
	Currency         string  `json:"currency"`    // ISO 4217, lowercase (e.g. "usd")
	Reminders        []int   `json:"reminders"`   // hours_before values
	// Archived is true when the event type has been archived — hidden from the default
	// list, with is_active forced off so it stops taking bookings. Reversible.
	Archived bool `json:"archived"`
	// Owned is true when the requesting user owns this event type; false when they
	// see it as an assigned host, or as an admin looking at someone else's.
	Owned bool `json:"owned"`
	// CanEdit is true when the requesting user may change this event type: its owner,
	// or any admin. False means read-only (an assigned host). Owned alone no longer
	// answers that question, since an admin can edit event types they do not own.
	CanEdit bool `json:"can_edit"`
	// OwnerID is the user the event type belongs to (event_types.user_id). Per-owner
	// resources - availability, calendar and Zoom connections - are that user's, also
	// when an admin is the one editing.
	OwnerID string `json:"owner_id"`
	// OwnerName/OwnerEmail identify the owner on the GET and list responses when the
	// requesting user is not the owner, so a read-only host knows who to contact for
	// changes and an admin can see whose event type they are looking at. PATCH and
	// duplicate responses leave them empty.
	OwnerName  string `json:"owner_name,omitempty"`
	OwnerEmail string `json:"owner_email,omitempty"`
	// InviteSenderReady reports, on the single-event-type GET, whether Calnode can
	// currently deliver the invites it is set to send. False means email was removed
	// after the event type switched to Calnode-sent invites: bookers get no invite until
	// Settings → Email is fixed, so the editor warns.
	InviteSenderReady bool `json:"invite_sender_ready"`
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanEventType(s rowScanner) (*eventTypeJSON, error) {
	return scanEventTypeRow(s)
}

// scanEventTypeRow scans the base event-type columns, plus any `trailing` dest
// pointers (e.g. the computed `owned` column from the list/get queries).
func scanEventTypeRow(s rowScanner, trailing ...any) (*eventTypeJSON, error) {
	var et eventTypeJSON
	var desc, locVal, msgConf, msgCancel, msgResched, msgRemind, msgGreeting, redirectURL sql.NullString
	var subjConf, subjCancel, subjResched, subjRemind sql.NullString
	var isActive, showTaken, showNext, answersInHostEmail, redirectWithID int
	var visibilityRaw string

	dests := []any{
		&et.ID, &et.Slug, &et.Name, &desc,
		&et.DurationMinutes, &et.SlotIntervalMinutes,
		&et.LocationType, &locVal, &et.AllowPhoneCall,
		&et.RoutingMode, &et.RRStrategy,
		&et.BufferBeforeMinutes, &et.BufferAfterMinutes,
		&et.MinNoticeMinutes, &et.MaxFutureDays, &et.MaxActiveBookings,
		&isActive, &visibilityRaw, &showTaken, &showNext, &et.CreatedAt,
		&msgConf, &msgCancel, &msgResched, &msgRemind, &msgGreeting,
		&subjConf, &subjCancel, &subjResched, &subjRemind,
		&et.PriceCents, &et.Currency, &et.InviteDelivery, &et.DisplayOrder,
		&answersInHostEmail, &redirectURL, &redirectWithID,
	}
	dests = append(dests, trailing...)
	err := s.Scan(dests...)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if desc.Valid {
		et.Description = &desc.String
	}
	if locVal.Valid {
		et.LocationValue = &locVal.String
	}
	et.IsActive = isActive != 0
	et.Visibility = parseVisibility(visibilityRaw)
	et.ShowTakenSlots = showTaken != 0
	et.AnswersInHostEmail = answersInHostEmail != 0
	if redirectURL.Valid && redirectURL.String != "" {
		et.RedirectURL = &redirectURL.String
	}
	et.RedirectWithBookingID = redirectWithID != 0
	et.ShowNextAvailable = showNext != 0
	if msgConf.Valid {
		et.MsgConfirmation = &msgConf.String
	}
	if msgCancel.Valid {
		et.MsgCancellation = &msgCancel.String
	}
	if msgResched.Valid {
		et.MsgReschedule = &msgResched.String
	}
	if msgRemind.Valid {
		et.MsgReminder = &msgRemind.String
	}
	if msgGreeting.Valid {
		et.MsgGreeting = &msgGreeting.String
	}
	if subjConf.Valid {
		et.SubjConfirmation = &subjConf.String
	}
	if subjCancel.Valid {
		et.SubjCancellation = &subjCancel.String
	}
	if subjResched.Valid {
		et.SubjReschedule = &subjResched.String
	}
	if subjRemind.Valid {
		et.SubjReminder = &subjRemind.String
	}
	et.Reminders = []int{} // initialise to non-nil so JSON encodes as [] not null
	return &et, nil
}

const etColumns = `id, slug, name, description,
	duration_minutes, slot_interval_minutes,
	location_type, location_value, allow_phone_call,
	routing_mode, rr_strategy,
	buffer_before_minutes, buffer_after_minutes,
	min_notice_minutes, max_future_days, max_active_bookings,
	is_active, visibility, show_taken_slots, show_next_available, created_at,
	msg_confirmation, msg_cancellation, msg_reschedule, msg_reminder, msg_greeting,
	subj_confirmation, subj_cancellation, subj_reschedule, subj_reminder,
	price_cents, currency, invite_delivery, display_order,
	answers_in_host_email, redirect_url, redirect_with_booking_id`

// selectETCols fetches a single event type without the caller-relative columns.
const selectETCols = "SELECT " + etColumns + " FROM event_types"

// etOwnerColumns are the trailing columns the list and get queries add after
// etColumns, scanned by scanEventTypeWithOwner.
const etOwnerColumns = `, user_id,
	(SELECT name FROM users WHERE id = event_types.user_id) AS owner_name,
	(SELECT email FROM users WHERE id = event_types.user_id) AS owner_email,
	(archived_at IS NOT NULL) AS archived`

// listEventTypesQuery returns every event type the user owns OR is an assigned
// host on (the owner is also seeded into event_type_hosts, so ownership is keyed on
// event_types.user_id, not host membership). The first parameter widens it to every
// event type on the instance; ListEventTypes sets it only for an admin asking for
// ?scope=all.
const listEventTypesQuery = "SELECT " + etColumns + etOwnerColumns + `
FROM event_types
WHERE ? = 1
   OR user_id = ?
   OR id IN (SELECT event_type_id FROM event_type_hosts WHERE user_id = ?)
ORDER BY created_at`

// getEventTypeQuery fetches one event type by slug if the user owns it, hosts it, or
// is an admin (the first parameter), with the owner's id, name and email.
const getEventTypeQuery = "SELECT " + etColumns + etOwnerColumns + `
FROM event_types
WHERE slug = ? AND (? = 1 OR user_id = ? OR id IN (SELECT event_type_id FROM event_type_hosts WHERE user_id = ?))`

// scanEventTypeWithOwner scans a row of listEventTypesQuery or getEventTypeQuery and
// fills the fields that describe the event type relative to the caller.
func scanEventTypeWithOwner(s rowScanner, user AuthUser) (*eventTypeJSON, error) {
	var ownerID, ownerName, ownerEmail string
	var archived int
	et, err := scanEventTypeRow(s, &ownerID, &ownerName, &ownerEmail, &archived)
	if et == nil || err != nil {
		return et, err
	}
	et.Archived = archived != 0
	et.setOwnership(user, ownerID)
	if !et.Owned {
		et.OwnerName, et.OwnerEmail = ownerName, ownerEmail
	}
	return et, nil
}

// setOwnership fills owner_id, owned and can_edit for the requesting user.
func (et *eventTypeJSON) setOwnership(user AuthUser, ownerID string) {
	et.OwnerID = ownerID
	et.Owned = ownerID == user.ID
	et.CanEdit = canManageEventType(user, ownerID)
}

// boolArg binds a Go bool as SQLite's 0/1 for the `? = 1` switches above.
func boolArg(b bool) int {
	if b {
		return 1
	}
	return 0
}

// loadReminders fetches the hours_before list for an event type and sets et.Reminders.
func (h *Handler) loadReminders(ctx context.Context, etID string, et *eventTypeJSON) error {
	rows, err := h.db.QueryContext(ctx,
		`SELECT hours_before FROM event_type_reminders WHERE event_type_id = ? ORDER BY hours_before DESC`, etID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var hb int
		if err := rows.Scan(&hb); err != nil {
			return err
		}
		et.Reminders = append(et.Reminders, hb)
	}
	return rows.Err()
}

// validReminderHours is the allowed set of hours_before values.
var validReminderHours = map[int]bool{1: true, 2: true, 4: true, 8: true, 12: true, 24: true, 48: true, 72: true, 168: true}

// CreateEventType handles POST /v1/event-types.
func (h *Handler) CreateEventType(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)

	var req struct {
		Slug                string  `json:"slug"`
		Name                string  `json:"name"`
		DisplayOrder        int     `json:"display_order"`
		Description         *string `json:"description"`
		DurationMinutes     int     `json:"duration_minutes"`
		SlotIntervalMinutes *int    `json:"slot_interval_minutes"`
		LocationType        *string `json:"location_type"`
		LocationValue       *string `json:"location_value"`
		RoutingMode         *string `json:"routing_mode"`
		BufferBeforeMinutes *int    `json:"buffer_before_minutes"`
		BufferAfterMinutes  *int    `json:"buffer_after_minutes"`
		MinNoticeMinutes    *int    `json:"min_notice_minutes"`
		MaxFutureDays       *int    `json:"max_future_days"`
		MaxActiveBookings   *int    `json:"max_active_bookings"`
		AllowPhoneCall      *bool   `json:"allow_phone_call"`
		ShowTakenSlots      *bool   `json:"show_taken_slots"`
		AnswersInHostEmail  *bool   `json:"answers_in_host_email"`
		ShowNextAvailable   *bool   `json:"show_next_available"`
		InviteDelivery      *string `json:"invite_delivery"`
		Visibility          *string `json:"visibility"`
		RedirectURL         *string `json:"redirect_url"`
		RedirectWithID      *bool   `json:"redirect_with_booking_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.Slug == "" || req.Name == "" {
		h.writeError(w, http.StatusBadRequest, "slug and name are required")
		return
	}
	if req.MaxActiveBookings != nil && *req.MaxActiveBookings < 0 {
		h.writeError(w, http.StatusBadRequest, "max_active_bookings cannot be negative (0 = unlimited)")
		return
	}
	if req.DurationMinutes <= 0 {
		h.writeError(w, http.StatusBadRequest, "duration_minutes must be positive")
		return
	}

	// Default the slot interval to the meeting length rather than a fixed 30. The two are
	// genuinely independent - interval is how often a slot STARTS, duration is how long it
	// runs - and keeping them separate is deliberate: a 45-minute meeting offered on the
	// hour is a reasonable thing to want. But a fixed default of 30 is the wrong guess in
	// both directions: a 15-minute event offered every 30 minutes wastes half the host's
	// day, and a 90-minute one offers starts that mostly cannot be honoured. Matching the
	// duration is what people expect until they say otherwise, and it stays editable.
	slotInterval := req.DurationMinutes
	if req.SlotIntervalMinutes != nil {
		slotInterval = *req.SlotIntervalMinutes
	}
	if slotInterval <= 0 {
		h.writeError(w, http.StatusBadRequest, "slot_interval_minutes must be positive")
		return
	}
	// Location is usually omitted at create (the quick-create form only sets
	// slug/name/duration) and configured later in the editor. When omitted, pick a
	// smart default from the owner's connected calendar; only validate the location
	// when the caller explicitly set it.
	var locType string
	if req.LocationType != nil {
		locType = *req.LocationType
		if err := h.validateLocation(r.Context(), user.ID, locType, req.LocationValue); err != nil {
			h.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		locType = h.smartDefaultLocation(r.Context(), user.ID)
	}
	routingMode := "fixed"
	if req.RoutingMode != nil {
		routingMode = *req.RoutingMode
	}
	bufBefore, bufAfter, minNotice, maxFuture := 0, 0, 0, 60
	if req.BufferBeforeMinutes != nil {
		bufBefore = *req.BufferBeforeMinutes
	}
	if req.BufferAfterMinutes != nil {
		bufAfter = *req.BufferAfterMinutes
	}
	if bufBefore < 0 || bufAfter < 0 {
		h.writeError(w, http.StatusBadRequest, "buffer_before_minutes and buffer_after_minutes cannot be negative")
		return
	}
	if req.MinNoticeMinutes != nil {
		minNotice = *req.MinNoticeMinutes
	}
	if req.MaxFutureDays != nil {
		maxFuture = *req.MaxFutureDays
	}
	maxActive := 1
	if req.MaxActiveBookings != nil {
		maxActive = *req.MaxActiveBookings
	}
	// Off unless explicitly asked for: showing booked times makes a host's calendar
	// legible through a public endpoint, so it is never inherited by default (#19).
	showTaken := 0
	if req.ShowTakenSlots != nil && *req.ShowTakenSlots {
		showTaken = 1
	}
	// Off unless asked for, for the same reason: intake answers leave Calnode in an
	// email, so that is chosen per event type (#264).
	answersInHostEmail := req.AnswersInHostEmail != nil && *req.AnswersInHostEmail
	var redirectURL any // NULL unless a non-empty, valid URL was given
	if req.RedirectURL != nil {
		v, ok := validRedirectURL(*req.RedirectURL)
		if !ok {
			h.writeError(w, http.StatusBadRequest, errRedirectURL)
			return
		}
		if v != "" {
			redirectURL = v
		}
	}
	redirectWithID := req.RedirectWithID != nil && *req.RedirectWithID
	showNext := 0
	if req.ShowNextAvailable != nil && *req.ShowNextAvailable {
		showNext = 1
	}
	visibility := VisibilityPublic
	if req.Visibility != nil {
		visibility = Visibility(*req.Visibility)
		if !visibility.settable() {
			h.writeError(w, http.StatusBadRequest, "visibility must be 'public', 'unlisted' or 'private'")
			return
		}
	}
	inviteDelivery := booking.InviteByCalendar
	if req.InviteDelivery != nil {
		mode, ok := normalizeInviteDelivery(*req.InviteDelivery)
		if !ok {
			h.writeError(w, http.StatusBadRequest, "invite_delivery must be 'calendar', 'calnode' or 'none'")
			return
		}
		if mode == booking.InviteByCalnode && !h.inviteSenderReady(r.Context()) {
			h.writeError(w, http.StatusBadRequest, errInviteSenderMissing.Error())
			return
		}
		inviteDelivery = mode
	}

	id := uid.New()
	tx, err := h.db.BeginTx(r.Context(), nil)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create event type: begin tx", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer tx.Rollback() //nolint:errcheck

	_, err = tx.ExecContext(r.Context(), `
		INSERT INTO event_types
		  (id, user_id, slug, name, description, duration_minutes,
		   slot_interval_minutes, location_type, location_value, allow_phone_call,
		   routing_mode, buffer_before_minutes, buffer_after_minutes,
		   min_notice_minutes, max_future_days, max_active_bookings, show_taken_slots, show_next_available, invite_delivery,
		   visibility, msg_confirmation, msg_cancellation, msg_reschedule, msg_reminder, display_order,
		   answers_in_host_email, redirect_url, redirect_with_booking_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, user.ID, req.Slug, req.Name, req.Description,
		req.DurationMinutes, slotInterval, locType, req.LocationValue, req.AllowPhoneCall != nil && *req.AllowPhoneCall,
		routingMode, bufBefore, bufAfter, minNotice, maxFuture, maxActive, showTaken, showNext, inviteDelivery,
		string(visibility), defaultMsgConfirmation, defaultMsgCancellation, defaultMsgReschedule, defaultMsgReminder, req.DisplayOrder,
		answersInHostEmail, redirectURL, redirectWithID)
	if err != nil {
		if db.IsUniqueViolation(err) {
			h.writeError(w, http.StatusConflict, "slug already in use")
			return
		}
		if db.IsCheckViolation(err) {
			h.writeError(w, http.StatusBadRequest, "invalid location_type or routing_mode value")
			return
		}
		h.logger.ErrorContext(r.Context(), "create event type", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	// Seed the owner as the single required host (Normal). Keeps host resolution
	// uniform — every event type has at least one host from creation.
	if _, err = tx.ExecContext(r.Context(), `
		INSERT INTO event_type_hosts (id, event_type_id, user_id, role, priority)
		VALUES (?, ?, ?, 'required', 0)`, uid.New(), id, user.ID); err != nil {
		h.logger.ErrorContext(r.Context(), "create event type: seed host", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	if err = tx.Commit(); err != nil {
		h.logger.ErrorContext(r.Context(), "create event type: commit", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	row := h.db.QueryRowContext(r.Context(), selectETCols+" WHERE id = ?", id)
	et, err := scanEventType(row)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "fetch created event type", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	et.setOwnership(user, user.ID) // the creator owns it
	h.writeJSON(w, http.StatusCreated, et)
}

// ListEventTypes handles GET /v1/event-types.
//
// By default it lists the event types the caller owns or hosts, for admins too, so an
// admin's own list stays their own. ?scope=all widens it to every event type on the
// instance, gated exactly like GET /v1/bookings?scope=all: honoured for an admin,
// silently ignored for anyone else, so a member cannot use it to escalate.
func (h *Handler) ListEventTypes(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	all := r.URL.Query().Get("scope") == "all" && user.IsAdmin

	rows, err := h.db.QueryContext(r.Context(), listEventTypesQuery, boolArg(all), user.ID, user.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list event types", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer rows.Close()

	items := make([]eventTypeJSON, 0)
	for rows.Next() {
		et, err := scanEventTypeWithOwner(rows, user)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "scan event type", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		items = append(items, *et)
	}
	if err := rows.Err(); err != nil {
		h.logger.ErrorContext(r.Context(), "list event types rows", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// GetEventType handles GET /v1/event-types/{slug}.
func (h *Handler) GetEventType(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	slug := r.PathValue("slug")

	row := h.db.QueryRowContext(r.Context(), getEventTypeQuery, slug, boolArg(user.IsAdmin), user.ID, user.ID)
	et, err := scanEventTypeWithOwner(row, user)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "get event type", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if et == nil {
		h.writeError(w, http.StatusNotFound, "event type not found")
		return
	}
	et.InviteSenderReady = h.inviteSenderReady(r.Context())
	if err := h.loadReminders(r.Context(), et.ID, et); err != nil {
		h.logger.ErrorContext(r.Context(), "get event type: load reminders", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeJSON(w, http.StatusOK, et)
}

// PatchEventType handles PATCH /v1/event-types/{slug}.
func (h *Handler) PatchEventType(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	slug := r.PathValue("slug")
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)

	var req struct {
		Slug                *string `json:"slug"`
		Name                *string `json:"name"`
		DisplayOrder        *int    `json:"display_order"`
		Description         *string `json:"description"`
		DurationMinutes     *int    `json:"duration_minutes"`
		SlotIntervalMinutes *int    `json:"slot_interval_minutes"`
		LocationType        *string `json:"location_type"`
		LocationValue       *string `json:"location_value"`
		RoutingMode         *string `json:"routing_mode"`
		RRStrategy          *string `json:"rr_strategy"`
		BufferBeforeMinutes *int    `json:"buffer_before_minutes"`
		BufferAfterMinutes  *int    `json:"buffer_after_minutes"`
		MinNoticeMinutes    *int    `json:"min_notice_minutes"`
		MaxFutureDays       *int    `json:"max_future_days"`
		MaxActiveBookings   *int    `json:"max_active_bookings"`
		IsActive            *bool   `json:"is_active"`
		Visibility          *string `json:"visibility"`
		AllowPhoneCall      *bool   `json:"allow_phone_call"`
		ShowTakenSlots      *bool   `json:"show_taken_slots"`
		AnswersInHostEmail  *bool   `json:"answers_in_host_email"`
		ShowNextAvailable   *bool   `json:"show_next_available"`
		InviteDelivery      *string `json:"invite_delivery"`
		RedirectURL         *string `json:"redirect_url"` // "" clears it
		RedirectWithID      *bool   `json:"redirect_with_booking_id"`
		Archived            *bool   `json:"archived"`
		MsgConfirmation     *string `json:"msg_confirmation"`
		MsgCancellation     *string `json:"msg_cancellation"`
		MsgReschedule       *string `json:"msg_reschedule"`
		MsgReminder         *string `json:"msg_reminder"`
		MsgGreeting         *string `json:"msg_greeting"`
		SubjConfirmation    *string `json:"subj_confirmation"`
		SubjCancellation    *string `json:"subj_cancellation"`
		SubjReschedule      *string `json:"subj_reschedule"`
		SubjReminder        *string `json:"subj_reminder"`
		PriceCents          *int    `json:"price_cents"`
		Currency            *string `json:"currency"`
		Reminders           []int   `json:"reminders"` // nil = don't touch; [] = clear all
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	// Validate reminders list before touching the DB.
	if req.Reminders != nil {
		for _, hb := range req.Reminders {
			if !validReminderHours[hb] {
				h.writeError(w, http.StatusBadRequest, "reminder hours_before must be one of: 1, 2, 4, 8, 12, 24, 48, 72, 168")
				return
			}
		}
		if len(req.Reminders) > 5 {
			h.writeError(w, http.StatusBadRequest, "at most 5 reminders per event type")
			return
		}
	}

	var setClauses []string
	var args []any
	set := func(col string, val any) {
		setClauses = append(setClauses, col+" = ?")
		args = append(args, val)
	}

	if req.Name != nil {
		if *req.Name == "" {
			h.writeError(w, http.StatusBadRequest, "name cannot be empty")
			return
		}
		set("name", *req.Name)
	}
	if req.Description != nil {
		set("description", *req.Description)
	}
	if req.DisplayOrder != nil {
		set("display_order", *req.DisplayOrder)
	}
	if req.DurationMinutes != nil {
		if *req.DurationMinutes <= 0 {
			h.writeError(w, http.StatusBadRequest, "duration_minutes must be positive")
			return
		}
		set("duration_minutes", *req.DurationMinutes)
	}
	if req.SlotIntervalMinutes != nil {
		// slots.Generate refuses a non-positive interval, so an unvalidated 0 here would
		// leave the event type with no bookable times at all and no clue why.
		if *req.SlotIntervalMinutes <= 0 {
			h.writeError(w, http.StatusBadRequest, "slot_interval_minutes must be positive")
			return
		}
		set("slot_interval_minutes", *req.SlotIntervalMinutes)
	}
	if req.LocationType != nil {
		set("location_type", *req.LocationType)
	}
	if req.LocationValue != nil {
		set("location_value", *req.LocationValue)
	}
	if req.RoutingMode != nil {
		switch *req.RoutingMode {
		case "fixed", "round_robin", "collective":
			set("routing_mode", *req.RoutingMode)
		default:
			h.writeError(w, http.StatusBadRequest, "routing_mode must be 'fixed', 'round_robin', or 'collective'")
			return
		}
	}
	if req.RRStrategy != nil {
		switch *req.RRStrategy {
		case "even", "soonest", "priority":
			set("rr_strategy", *req.RRStrategy)
		default:
			h.writeError(w, http.StatusBadRequest, "rr_strategy must be 'even', 'soonest', or 'priority'")
			return
		}
	}
	if req.BufferBeforeMinutes != nil {
		set("buffer_before_minutes", *req.BufferBeforeMinutes)
	}
	if req.BufferAfterMinutes != nil {
		set("buffer_after_minutes", *req.BufferAfterMinutes)
	}
	if req.MinNoticeMinutes != nil {
		set("min_notice_minutes", *req.MinNoticeMinutes)
	}
	if req.MaxFutureDays != nil {
		set("max_future_days", *req.MaxFutureDays)
	}
	if req.MaxActiveBookings != nil {
		if *req.MaxActiveBookings < 0 {
			h.writeError(w, http.StatusBadRequest, "max_active_bookings cannot be negative (0 = unlimited)")
			return
		}
		set("max_active_bookings", *req.MaxActiveBookings)
	}
	if req.PriceCents != nil {
		if *req.PriceCents < 0 {
			h.writeError(w, http.StatusBadRequest, "price_cents cannot be negative (0 = free)")
			return
		}
		// A price is only bookable once payments are configured — block the footgun of a
		// paid event type that no one can actually book.
		if *req.PriceCents > 0 && h.getPaymentProvider() == nil {
			h.writeError(w, http.StatusBadRequest, "connect Stripe in Settings → Payments before setting a price")
			return
		}
		set("price_cents", *req.PriceCents)
	}
	if req.Currency != nil {
		cur := strings.ToLower(strings.TrimSpace(*req.Currency))
		if len(cur) != 3 {
			h.writeError(w, http.StatusBadRequest, "currency must be a 3-letter ISO 4217 code")
			return
		}
		set("currency", cur)
	}
	if req.IsActive != nil {
		v := 0
		if *req.IsActive {
			v = 1
		}
		set("is_active", v)
	}
	if req.Visibility != nil {
		v := Visibility(*req.Visibility)
		if !v.settable() {
			h.writeError(w, http.StatusBadRequest, "visibility must be 'public', 'unlisted' or 'private'")
			return
		}
		set("visibility", string(v))
	}
	if req.AllowPhoneCall != nil {
		set("allow_phone_call", *req.AllowPhoneCall)
	}
	if req.ShowTakenSlots != nil {
		v := 0
		if *req.ShowTakenSlots {
			v = 1
		}
		set("show_taken_slots", v)
	}
	if req.RedirectWithID != nil {
		set("redirect_with_booking_id", *req.RedirectWithID)
	}
	if req.AnswersInHostEmail != nil {
		set("answers_in_host_email", *req.AnswersInHostEmail)
	}
	if req.ShowNextAvailable != nil {
		v := 0
		if *req.ShowNextAvailable {
			v = 1
		}
		set("show_next_available", v)
	}
	var newInviteDelivery string
	if req.InviteDelivery != nil {
		mode, ok := normalizeInviteDelivery(*req.InviteDelivery)
		if !ok {
			h.writeError(w, http.StatusBadRequest, "invite_delivery must be 'calendar', 'calnode' or 'none'")
			return
		}
		newInviteDelivery = mode
	}
	if req.Archived != nil {
		if *req.Archived {
			// strftime literal (no bound value) — matches the DB's timestamp format;
			// also force is_active off so the archived type stops taking bookings.
			setClauses = append(setClauses, "archived_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')")
			set("is_active", 0)
		} else {
			setClauses = append(setClauses, "archived_at = NULL")
		}
	}
	const maxMsgLen = 2000
	if req.MsgConfirmation != nil {
		if len(*req.MsgConfirmation) > maxMsgLen {
			h.writeError(w, http.StatusBadRequest, "msg_confirmation exceeds 2000 characters")
			return
		}
		set("msg_confirmation", nullableString(*req.MsgConfirmation))
	}
	if req.MsgCancellation != nil {
		if len(*req.MsgCancellation) > maxMsgLen {
			h.writeError(w, http.StatusBadRequest, "msg_cancellation exceeds 2000 characters")
			return
		}
		set("msg_cancellation", nullableString(*req.MsgCancellation))
	}
	if req.MsgReschedule != nil {
		if len(*req.MsgReschedule) > maxMsgLen {
			h.writeError(w, http.StatusBadRequest, "msg_reschedule exceeds 2000 characters")
			return
		}
		set("msg_reschedule", nullableString(*req.MsgReschedule))
	}
	if req.MsgReminder != nil {
		if len(*req.MsgReminder) > maxMsgLen {
			h.writeError(w, http.StatusBadRequest, "msg_reminder exceeds 2000 characters")
			return
		}
		set("msg_reminder", nullableString(*req.MsgReminder))
	}
	if req.MsgGreeting != nil {
		if len(*req.MsgGreeting) > maxMsgLen {
			h.writeError(w, http.StatusBadRequest, "msg_greeting exceeds 2000 characters")
			return
		}
		set("msg_greeting", nullableString(*req.MsgGreeting))
	}
	const maxSubjLen = 200
	for _, s := range []struct {
		col string
		val *string
	}{
		{"subj_confirmation", req.SubjConfirmation},
		{"subj_cancellation", req.SubjCancellation},
		{"subj_reschedule", req.SubjReschedule},
		{"subj_reminder", req.SubjReminder},
	} {
		if s.val == nil {
			continue
		}
		if len(*s.val) > maxSubjLen {
			h.writeError(w, http.StatusBadRequest, s.col+" exceeds 200 characters")
			return
		}
		set(s.col, nullableString(strings.TrimSpace(*s.val)))
	}

	// Look up the event type ID, owner + current location (needed for reminder upsert,
	// to verify the caller may edit it, and to validate the effective online-meeting
	// location below).
	var etID, ownerID, curLocType, curLocVal, curInviteDelivery, curRedirectURL string
	err := h.db.QueryRowContext(r.Context(),
		`SELECT id, user_id, location_type, COALESCE(location_value, ''), invite_delivery, COALESCE(redirect_url, '') FROM event_types WHERE slug = ?`, slug).
		Scan(&etID, &ownerID, &curLocType, &curLocVal, &curInviteDelivery, &curRedirectURL)
	if err == sql.ErrNoRows || (err == nil && !canManageEventType(user, ownerID)) {
		h.writeError(w, http.StatusNotFound, "event type not found")
		return
	}
	if err != nil {
		h.logger.ErrorContext(r.Context(), "patch event type: lookup id", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	// Validate the location only when this patch actually CHANGES it, comparing what
	// will be in effect against what is stored - not merely when the request mentions
	// the fields.
	//
	// "Mentions" was the old test, and the editor mentions them on every save: it submits
	// the whole form, so validation ran against fields the operator had not touched. Any
	// event type already holding a location the current rules reject was therefore
	// unsaveable from the UI, whatever you were actually trying to edit, with an error
	// about a meeting URL you never went near. Rows reach that state legitimately - a
	// create that defaulted the location before smartDefaultLocation was fixed, a
	// provider disconnected since, a duplicate that inherited it (#22), or the demo seed.
	//
	// This is the general form of the rule CLAUDE.md records for the slot-interval floor:
	// a stored value the editor cannot re-submit locks the operator out of every other
	// field. Editing the location still validates, so the state is fixable, and there is
	// no path that writes a NEW invalid value.
	effLocType := curLocType
	if req.LocationType != nil {
		effLocType = *req.LocationType
	}
	effLocVal := curLocVal
	if req.LocationValue != nil {
		effLocVal = *req.LocationValue
	}
	//
	// Validated against the event type's OWNER, not the caller, so an admin edit applies
	// the same rule the owner's own edit always has and the admin's connections prove
	// nothing. A Meet, Teams or Zoom link is minted at booking time by the PRIMARY host's
	// account (mintMeetingLink), i.e. the event type's host, which need not be the owner: the
	// host list can exclude them, and round-robin or collective pick among several. This
	// check does not look at the hosts.
	if effLocType != curLocType || effLocVal != curLocVal {
		if err := h.validateLocation(r.Context(), ownerID, effLocType, &effLocVal); err != nil {
			h.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	// Same on-change rule for invite delivery: switching to Calnode-sent invites needs a
	// working email sender (the invite IS an email), but an event type already set that
	// way stays saveable if email is later removed - that is fixed in Settings → Email.
	if newInviteDelivery != "" && newInviteDelivery != curInviteDelivery {
		if newInviteDelivery == booking.InviteByCalnode && !h.inviteSenderReady(r.Context()) {
			h.writeError(w, http.StatusBadRequest, errInviteSenderMissing.Error())
			return
		}
		set("invite_delivery", newInviteDelivery)
	}

	// And for the redirect: the editor re-submits it on every save, so a stored value that
	// no longer passes (written by hand, or before a rule was tightened; servedRedirectURL
	// already serves it as no redirect) must not lock the operator out of other fields.
	// A changed value is validated; an unchanged one is left as it is.
	if req.RedirectURL != nil && strings.TrimSpace(*req.RedirectURL) != curRedirectURL {
		v, ok := validRedirectURL(*req.RedirectURL)
		if !ok {
			h.writeError(w, http.StatusBadRequest, errRedirectURL)
			return
		}
		if v == "" {
			set("redirect_url", nil)
		} else {
			set("redirect_url", v)
		}
	}

	// And for the buffers: a negative one may be stored from before they were refused. It
	// counts as none, and must not lock the operator out of other fields.
	if (req.BufferBeforeMinutes != nil && *req.BufferBeforeMinutes < 0) ||
		(req.BufferAfterMinutes != nil && *req.BufferAfterMinutes < 0) {
		var curBefore, curAfter int
		if err := h.db.QueryRowContext(r.Context(),
			`SELECT buffer_before_minutes, buffer_after_minutes FROM event_types WHERE id = ?`, etID).
			Scan(&curBefore, &curAfter); err != nil {
			h.logger.ErrorContext(r.Context(), "patch event type: read buffers", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		refused := func(v *int, stored int) bool { return v != nil && *v < 0 && *v != stored }
		if refused(req.BufferBeforeMinutes, curBefore) || refused(req.BufferAfterMinutes, curAfter) {
			h.writeError(w, http.StatusBadRequest, "buffer_before_minutes and buffer_after_minutes cannot be negative")
			return
		}
	}

	// The slug is the public booking URL, so renaming one that is already in circulation
	// breaks every link to it: an invitation in somebody's inbox, a page embedding the
	// widget, a QR code on a card. It is allowed only while the event type has no
	// bookings, which is exactly the case that needs it - a fresh duplicate arrives as
	// "<slug>-copy" and there is otherwise no way to give it a real name (#22).
	//
	// "No bookings" rather than "not yet active": a link can be shared before anyone
	// books, but a booking is the first evidence the URL actually reached someone, and it
	// is the check we can make honestly. Cancelled ones count - the manage link in that
	// booker's confirmation email still resolves through the slug.
	effectiveSlug := slug
	if req.Slug != nil {
		newSlug := slugify(*req.Slug)
		if newSlug == "" {
			h.writeError(w, http.StatusBadRequest,
				"slug cannot be empty (letters and digits only, joined by hyphens)")
			return
		}
		if newSlug != slug {
			var bookings int
			if err := h.db.QueryRowContext(r.Context(),
				`SELECT COUNT(*) FROM bookings WHERE event_type_id = ?`, etID).Scan(&bookings); err != nil {
				h.logger.ErrorContext(r.Context(), "patch event type: count bookings", "error", err)
				h.writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if bookings > 0 {
				h.writeError(w, http.StatusConflict,
					"cannot change the slug of an event type that already has bookings - "+
						"its booking links are already in circulation")
				return
			}
			set("slug", newSlug)
			effectiveSlug = newSlug
		}
	}

	// Apply the event_types UPDATE if there are scalar fields to change.
	if len(setClauses) > 0 {
		args = append(args, etID)
		res, err := h.db.ExecContext(r.Context(),
			"UPDATE event_types SET "+strings.Join(setClauses, ", ")+" WHERE id = ?", // #nosec G202 -- setClauses is built by set()/the literal col list above; every column name is a hardcoded string, every value is bound via args...
			args...)
		if err != nil {
			if db.IsUniqueViolation(err) {
				h.writeError(w, http.StatusConflict, "slug already in use")
				return
			}
			if db.IsCheckViolation(err) {
				h.writeError(w, http.StatusBadRequest, "invalid location_type or routing_mode value")
				return
			}
			h.logger.ErrorContext(r.Context(), "patch event type", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			h.writeError(w, http.StatusNotFound, "event type not found")
			return
		}
	}

	// Replace the reminders list atomically if the caller sent it.
	if req.Reminders != nil {
		if err := h.replaceReminders(r.Context(), etID, req.Reminders); err != nil {
			h.logger.ErrorContext(r.Context(), "patch event type: replace reminders", "error", err)
			h.writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}

	// effectiveSlug, not slug: a rename above moved the row out from under the name this
	// request arrived on, and re-reading by that name would 404 a patch that succeeded.
	row := h.db.QueryRowContext(r.Context(), selectETCols+" WHERE slug = ?", effectiveSlug)
	et, err := scanEventType(row)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "fetch patched event type", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := h.loadReminders(r.Context(), etID, et); err != nil {
		h.logger.ErrorContext(r.Context(), "fetch patched event type: load reminders", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	et.setOwnership(user, ownerID)
	h.logForeignEventTypeChange(r.Context(), "update", etID, ownerID, user)
	h.writeJSON(w, http.StatusOK, et)
}

// nullableString converts an empty string to nil (NULL in SQLite) so clearing a
// custom note stores NULL rather than an empty string.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// replaceReminders deletes all existing reminder rows for etID and inserts newHours.
func (h *Handler) replaceReminders(ctx context.Context, etID string, newHours []int) error {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM event_type_reminders WHERE event_type_id = ?`, etID); err != nil {
		return err
	}
	for _, hb := range newHours {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO event_type_reminders (id, event_type_id, hours_before) VALUES (?, ?, ?)`,
			uid.New(), etID, hb); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteEventType handles DELETE /v1/event-types/{slug}.
func (h *Handler) DeleteEventType(w http.ResponseWriter, r *http.Request) {
	user, _ := userFromContext(r.Context())
	etID, ownerID := h.eventTypeForEditor(w, r, r.PathValue("slug"), user)
	if etID == "" {
		return
	}

	res, err := h.db.ExecContext(r.Context(), `DELETE FROM event_types WHERE id = ?`, etID)
	if err != nil {
		if db.IsForeignKeyViolation(err) {
			h.writeError(w, http.StatusConflict, "this event type has bookings in its history (including cancelled ones) and can't be deleted — deactivate it instead")
			return
		}
		h.logger.ErrorContext(r.Context(), "delete event type", "error", err)
		h.writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		h.writeError(w, http.StatusNotFound, "event type not found")
		return
	}
	h.logForeignEventTypeChange(r.Context(), "delete", etID, ownerID, user)
	w.WriteHeader(http.StatusNoContent)
}
