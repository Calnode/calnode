package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/buildinfo"
)

// MCPServer builds the Model Context Protocol server exposing Calnode's booking
// operations as typed tools (PRD §11). The same server instance is served over both
// transports: stdio (the `calnode mcp` subcommand, for local agents) and Streamable
// HTTP (mounted at POST /mcp behind API-key auth, for remote agents). Tools call the
// same internal services the REST handlers use — no parallel code path.
func (h *Handler) MCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "calnode",
		Title:   "Calnode booking",
		Version: buildinfo.Get().Version,
	}, nil)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_event_types",
		Description: "List the bookable event types in this workspace (active and public). Returns each type's slug (use it as event_type_id in other tools), name, duration, and location.",
	}, h.mcpListEventTypes)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_event_type",
		Description: "Get full details for one event type by slug: duration, location, hosts, and especially its intake QUESTIONS (which are required, and any allowed options). Call this before create_booking so you can supply the required answers.",
	}, h.mcpGetEventType)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_available_slots",
		Description: "List bookable time slots for an event type over a date range, in the given timezone. Returns slot start/end as RFC3339 timestamps. Use a slot's exact start as slot_start in create_booking.",
	}, h.mcpGetAvailableSlots)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_booking",
		Description: "Fetch a single booking by its id, returning its event type, host, start/end times, status, location, and payment (payment_status + amount_paid_cents/currency for paid bookings).",
	}, h.mcpGetBooking)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_bookings",
		Description: "List bookings in this workspace, newest first, with optional filters (status, date range, event type, host). Times are RFC3339 in UTC. Each booking includes payment fields (payment_status + amount_paid_cents/currency) for paid bookings — usable for revenue reporting.",
	}, h.mcpListBookings)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "create_booking",
		Description: "Book a slot on an event type. slot_start must be an exact start from get_available_slots. Answers the event type's required intake questions if any. Returns the created booking (with its id and assigned host). Workspace owners and admins may set skip_availability to book a time that was never offered (outside working hours, inside the minimum notice, beyond the booking window); it is refused for anyone else, and a time that collides with an existing booking, or that is already in the past, is refused either way.",
	}, h.mcpCreateBooking)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "reschedule_booking",
		Description: "Move an existing booking to a new start time (RFC3339). The duration is preserved. Fails if the new slot is taken, outside availability, or the booking is cancelled. Workspace owners and admins may set skip_availability to move it to a time outside availability (working hours, minimum notice, booking window); it is refused for anyone else, and a time that collides with another booking, or that is already in the past, is refused either way.",
	}, h.mcpRescheduleBooking)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_booking",
		Description: "Cancel a booking by id, with an optional reason. Removes the calendar event(s) and notifies attendee and hosts.",
	}, h.mcpCancelBooking)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_meeting_notes",
		Description: "Get the AI-generated meeting notes (Markdown) for a booking's built-in video call, produced by the notetaker after a recorded meeting. exists=false if the meeting wasn't recorded or notes aren't ready. NOTE: contains the meeting's spoken content.",
	}, h.mcpGetMeetingNotes)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_transcript",
		Description: "Get the raw speech-to-text transcript for a booking's built-in video call (speakers labelled Speaker 0, Speaker 1, …). exists=false if the meeting wasn't recorded/transcribed. NOTE: contains the meeting's spoken content.",
	}, h.mcpGetTranscript)

	return s
}

// ── list_event_types ─────────────────────────────────────────────────────────

type listEventTypesIn struct{}

type eventTypeBrief struct {
	ID              string `json:"id" jsonschema:"the event type's slug — pass this as event_type_id to other tools"`
	Name            string `json:"name"`
	DurationMinutes int    `json:"duration_minutes"`
	LocationType    string `json:"location_type"`
	Description     string `json:"description,omitempty"`
}

type listEventTypesOut struct {
	EventTypes []eventTypeBrief `json:"event_types"`
}

func (h *Handler) mcpListEventTypes(ctx context.Context, _ *mcp.CallToolRequest, _ listEventTypesIn) (*mcp.CallToolResult, listEventTypesOut, error) {
	rows, err := h.db.QueryContext(ctx, `
		SELECT slug, name, duration_minutes, location_type, COALESCE(description, '')
		FROM event_types
		WHERE is_active = 1 AND visibility = 'public'
		ORDER BY name`)
	if err != nil {
		return nil, listEventTypesOut{}, fmt.Errorf("list event types: %w", err)
	}
	defer rows.Close()
	out := listEventTypesOut{EventTypes: []eventTypeBrief{}}
	for rows.Next() {
		var e eventTypeBrief
		if err := rows.Scan(&e.ID, &e.Name, &e.DurationMinutes, &e.LocationType, &e.Description); err != nil {
			return nil, listEventTypesOut{}, fmt.Errorf("list event types: scan: %w", err)
		}
		out.EventTypes = append(out.EventTypes, e)
	}
	return nil, out, rows.Err()
}

// ── get_event_type ───────────────────────────────────────────────────────────

type eventTypeQuestion struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Type     string   `json:"type"`
	Options  []string `json:"options,omitempty"`
	Required bool     `json:"required"`
}

type eventTypeHostBrief struct {
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

type getEventTypeIn struct {
	EventTypeID string `json:"event_type_id" jsonschema:"the event type slug (from list_event_types)"`
}

type getEventTypeOut struct {
	ID              string               `json:"id"`
	Name            string               `json:"name"`
	Description     string               `json:"description,omitempty"`
	DurationMinutes int                  `json:"duration_minutes"`
	LocationType    string               `json:"location_type"`
	Hosts           []eventTypeHostBrief `json:"hosts,omitempty"`
	Questions       []eventTypeQuestion  `json:"questions"`
}

func (h *Handler) mcpGetEventType(ctx context.Context, _ *mcp.CallToolRequest, in getEventTypeIn) (*mcp.CallToolResult, getEventTypeOut, error) {
	out := getEventTypeOut{ID: in.EventTypeID, Questions: []eventTypeQuestion{}}
	var etID string
	var isActive int
	err := h.db.QueryRowContext(ctx, `
		SELECT id, name, COALESCE(description, ''), duration_minutes, location_type, is_active
		FROM event_types WHERE slug = ?`, in.EventTypeID).
		Scan(&etID, &out.Name, &out.Description, &out.DurationMinutes, &out.LocationType, &isActive)
	if err != nil || isActive == 0 {
		return nil, getEventTypeOut{}, fmt.Errorf("event type not found: %s", in.EventTypeID)
	}

	// Intake questions, in form order. Materialize fully before the host queries below
	// — the single-connection pool can't run a second query while this cursor is open.
	rows, err := h.db.QueryContext(ctx, `
		SELECT id, label, type, COALESCE(options, ''), required
		FROM event_type_questions WHERE event_type_id = ? ORDER BY position, id`, etID)
	if err != nil {
		return nil, getEventTypeOut{}, fmt.Errorf("load questions: %w", err)
	}
	func() {
		defer rows.Close()
		for rows.Next() {
			var q eventTypeQuestion
			var opts string
			var req int
			if err := rows.Scan(&q.ID, &q.Label, &q.Type, &opts, &req); err != nil {
				continue
			}
			q.Required = req != 0
			if opts != "" {
				_ = json.Unmarshal([]byte(opts), &q.Options)
			}
			out.Questions = append(out.Questions, q)
		}
	}()

	// Configured hosts (display names), so an agent knows who the booking is with.
	if hosts, err := h.resolveEventTypeHosts(ctx, etID); err == nil {
		ids := make([]string, 0, len(hosts))
		for _, hh := range hosts {
			ids = append(ids, hh.UserID)
		}
		dm := h.hostDisplayMap(ctx, ids)
		for _, id := range ids {
			if d, ok := dm[id]; ok {
				out.Hosts = append(out.Hosts, eventTypeHostBrief{Name: d["name"], AvatarURL: d["avatar_url"]})
			}
		}
	}
	return nil, out, nil
}

// ── get_available_slots ──────────────────────────────────────────────────────

type getSlotsIn struct {
	EventTypeID string `json:"event_type_id" jsonschema:"the event type slug (from list_event_types)"`
	DateFrom    string `json:"date_from,omitempty" jsonschema:"start date YYYY-MM-DD; defaults to today"`
	DateTo      string `json:"date_to,omitempty" jsonschema:"end date YYYY-MM-DD; defaults to the event type's max future window"`
	Timezone    string `json:"timezone,omitempty" jsonschema:"IANA timezone the returned times are expressed in and the dates are read in (e.g. Pacific/Auckland); without one the times are in UTC and the dates are the host's own days"`
}

type getSlotsOut struct {
	Slots []slotJSON `json:"slots"`
}

func (h *Handler) mcpGetAvailableSlots(ctx context.Context, _ *mcp.CallToolRequest, in getSlotsIn) (*mcp.CallToolResult, getSlotsOut, error) {
	// includeTaken is false and must stay false. An agent that receives unbookable
	// times alongside bookable ones will eventually offer one, and the caller has no
	// way to tell them apart.
	res, err := h.computeSlots(ctx, in.EventTypeID, in.Timezone, in.DateFrom, in.DateTo, slotsWanted{})
	if err != nil {
		// The sentinel errors (not found / invalid timezone / bad range) are already
		// human-readable; surface them as the tool error.
		return nil, getSlotsOut{}, err
	}
	return nil, getSlotsOut{Slots: res.Slots}, nil
}

// ── get_booking ──────────────────────────────────────────────────────────────

type getBookingIn struct {
	BookingID string `json:"booking_id" jsonschema:"the booking's id (as returned by create_booking or list_bookings)"`
}

func (h *Handler) mcpGetBooking(ctx context.Context, _ *mcp.CallToolRequest, in getBookingIn) (*mcp.CallToolResult, bookingJSON, error) {
	b, err := h.bookingSvc.Get(ctx, in.BookingID)
	if err != nil {
		if errors.Is(err, booking.ErrNotFound) {
			return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
		}
		return nil, bookingJSON{}, fmt.Errorf("get booking: %w", err)
	}
	// A member may only read bookings they host; don't reveal others' bookings.
	if userID, fullAccess := mcpCallerScope(ctx); !fullAccess && !h.userHostsBooking(ctx, userID, b.ID) {
		return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
	}
	out := toBookingJSON(b)
	out.EventTypeSlug = h.slugForEventTypeID(ctx, b.EventTypeID)
	return nil, out, nil
}

// ── list_bookings ────────────────────────────────────────────────────────────

type listBookingsIn struct {
	Status      string `json:"status,omitempty" jsonschema:"filter by status: confirmed, cancelled, or rescheduled. Omit to see every status except cancelled"`
	DateFrom    string `json:"date_from,omitempty" jsonschema:"only bookings starting on/after this date (YYYY-MM-DD, UTC)"`
	DateTo      string `json:"date_to,omitempty" jsonschema:"only bookings starting on/before this date (YYYY-MM-DD, UTC)"`
	EventTypeID string `json:"event_type_id,omitempty" jsonschema:"filter to this event type slug"`
	HostID      string `json:"host_id,omitempty" jsonschema:"filter to this host's user id"`
	TeamID      string `json:"team_id,omitempty" jsonschema:"filter to bookings hosted by any member of this team id"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum bookings to return (default 50, maximum 200)"`
	Offset      int    `json:"offset,omitempty" jsonschema:"how many bookings to skip, for paging through results"`
}

type listBookingsOut struct {
	Bookings []bookingJSON `json:"bookings"`
	Total    int           `json:"total" jsonschema:"how many bookings match the filter in total, which may exceed the number returned"`
}

// mcpListBookings filters and pages in SQL through booking.List, the same path the
// REST endpoint uses. It previously loaded every booking the caller could see and
// filtered the slice in Go, which meant host_id= still pulled the whole workspace
// into memory, and status="cancelled" could never match anything because the
// underlying query hardcoded a cancelled exclusion.
func (h *Handler) mcpListBookings(ctx context.Context, _ *mcp.CallToolRequest, in listBookingsIn) (*mcp.CallToolResult, listBookingsOut, error) {
	// Members see only bookings they host; admins/owner (and the local stdio operator)
	// see the whole workspace.
	userID, fullAccess := mcpCallerScope(ctx)

	f := booking.ListFilter{
		Now:    time.Now().UTC(),
		HostID: in.HostID,
		TeamID: in.TeamID,
		Status: in.Status,
		Limit:  bookingsPageDefault,
		Offset: max(in.Offset, 0),
	}
	if !fullAccess {
		f.ViewerID = userID
	}
	if in.Status != "" && !bookingStatuses[in.Status] {
		return nil, listBookingsOut{}, fmt.Errorf("status must be one of confirmed, cancelled, rescheduled")
	}
	if in.Limit > 0 {
		f.Limit = min(in.Limit, bookingsPageMax)
	}

	// The tool exposes event types by slug; bookings store the id.
	slugByID, idBySlug := h.eventTypeSlugMaps(ctx)
	if in.EventTypeID != "" {
		if id := idBySlug[in.EventTypeID]; id != "" {
			f.EventTypeID = id
		} else {
			return nil, listBookingsOut{Bookings: []bookingJSON{}}, nil // unknown slug → no matches
		}
	}

	var err error
	if f.From, err = parseDayStart(in.DateFrom); err != nil {
		return nil, listBookingsOut{}, fmt.Errorf("date_from must be YYYY-MM-DD")
	}
	if f.To, err = parseDayStart(in.DateTo); err != nil {
		return nil, listBookingsOut{}, fmt.Errorf("date_to must be YYYY-MM-DD")
	}
	if !f.To.IsZero() {
		f.To = f.To.AddDate(0, 0, 1) // inclusive of the whole day
	}

	all, err := h.bookingSvc.List(ctx, f)
	if err != nil {
		return nil, listBookingsOut{}, fmt.Errorf("list bookings: %w", err)
	}
	// Drained above, so this second query is safe on the single-connection pool.
	counts, err := h.bookingSvc.Counts(ctx, f)
	if err != nil {
		return nil, listBookingsOut{}, fmt.Errorf("count bookings: %w", err)
	}

	out := listBookingsOut{Bookings: make([]bookingJSON, 0, len(all)), Total: counts.Total()}
	for i := range all {
		bj := toBookingJSON(&all[i])
		bj.EventTypeSlug = slugByID[all[i].EventTypeID]
		out.Bookings = append(out.Bookings, bj)
	}
	return nil, out, nil
}

// eventTypeSlugMaps returns id→slug and slug→id maps for all event types. Used by the
// MCP booking tools to translate between the internal id stored on bookings and the
// slug the tools expose as event_type_id.
func (h *Handler) eventTypeSlugMaps(ctx context.Context) (slugByID, idBySlug map[string]string) {
	slugByID, idBySlug = map[string]string{}, map[string]string{}
	rows, err := h.db.QueryContext(ctx, `SELECT id, slug FROM event_types`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id, slug string
		if err := rows.Scan(&id, &slug); err != nil {
			continue
		}
		slugByID[id], idBySlug[slug] = slug, id
	}
	return
}

func (h *Handler) slugForEventTypeID(ctx context.Context, id string) string {
	var slug string
	_ = h.db.QueryRowContext(ctx, `SELECT slug FROM event_types WHERE id = ?`, id).Scan(&slug)
	return slug
}

// ── create_booking ───────────────────────────────────────────────────────────

type mcpAnswer struct {
	QuestionID string `json:"question_id"`
	Value      string `json:"value"`
}

type createBookingIn struct {
	EventTypeID   string      `json:"event_type_id" jsonschema:"the event type slug (from list_event_types)"`
	SlotStart     string      `json:"slot_start" jsonschema:"the slot's exact start as RFC3339, taken from get_available_slots"`
	AttendeeName  string      `json:"attendee_name"`
	AttendeeEmail string      `json:"attendee_email"`
	Timezone      string      `json:"timezone,omitempty" jsonschema:"attendee IANA timezone; defaults to UTC"`
	Answers       []mcpAnswer `json:"answers,omitempty" jsonschema:"answers to the event type's intake questions, if any are required"`
	// SkipAvailability is only a request. Whether it is honoured is decided from the
	// authenticated caller's role in mcpAvailabilityOverride, never from this field.
	SkipAvailability bool `json:"skip_availability,omitempty" jsonschema:"owners and admins only: book this time even though it is outside the hosts' availability, inside the minimum notice or beyond the booking window. Never bypasses the double-booking check, and never books a time in the past. Refused, with nothing booked, for any other caller"`
}

func (h *Handler) mcpCreateBooking(ctx context.Context, _ *mcp.CallToolRequest, in createBookingIn) (*mcp.CallToolResult, bookingJSON, error) {
	// First, before anything is parsed or loaded: a caller who may not use the override
	// is refused outright, never booked without it.
	overrideBy, err := mcpAvailabilityOverride(ctx, in.SkipAvailability)
	if err != nil {
		return nil, bookingJSON{}, err
	}
	if in.EventTypeID == "" || in.SlotStart == "" || in.AttendeeName == "" || in.AttendeeEmail == "" {
		return nil, bookingJSON{}, fmt.Errorf("event_type_id, slot_start, attendee_name, and attendee_email are required")
	}
	tz := in.Timezone
	if tz == "" {
		tz = "UTC"
	}
	startAt, err := time.Parse(time.RFC3339, in.SlotStart)
	if err != nil {
		return nil, bookingJSON{}, fmt.Errorf("slot_start must be RFC3339 (e.g. 2026-06-15T09:00:00Z)")
	}

	raw := make([]booking.Answer, len(in.Answers))
	for i, a := range in.Answers {
		raw[i] = booking.Answer{QuestionID: a.QuestionID, Value: a.Value}
	}

	// Shared creation path (also used by the conversational booking assistant + REST).
	// Locale intentionally left unset (defaults to English at the DB layer) — an MCP
	// caller is an agent/automation, not a browser with a resolved page locale.
	b, err := h.createBookingForSlug(ctx, in.EventTypeID, startAt,
		booking.Attendee{Name: in.AttendeeName, Email: in.AttendeeEmail, IANATimezone: tz}, raw, overrideBy)
	if err != nil {
		switch {
		case errors.Is(err, errCalendarUnavailable):
			return nil, bookingJSON{}, errCalendarUnavailable
		case errors.Is(err, errEventTypeNotFound):
			return nil, bookingJSON{}, fmt.Errorf("event type not found: %s", in.EventTypeID)
		case errors.Is(err, booking.ErrDoubleBooked), errors.Is(err, errNoHostAvailable), errors.Is(err, errSlotUnavailable):
			return nil, bookingJSON{}, fmt.Errorf("this slot is no longer available")
		case errors.Is(err, booking.ErrBookingLimitReached):
			return nil, bookingJSON{}, fmt.Errorf("the attendee already holds the maximum number of upcoming bookings for this event")
		case errors.Is(err, booking.ErrEmailThrottled):
			return nil, bookingJSON{}, fmt.Errorf("too many booking attempts from this email address — please try again later")
		default:
			return nil, bookingJSON{}, err // *answerError and others are human-readable
		}
	}

	out := toBookingJSON(b)
	out.EventTypeSlug = in.EventTypeID
	for _, hd := range h.displayHostsForBooking(ctx, b.ID) {
		out.Hosts = append(out.Hosts, hostBrief{ID: hd.ID, Name: hd.Name, AvatarURL: hd.AvatarURL})
	}
	return nil, out, nil
}

// ── reschedule_booking ───────────────────────────────────────────────────────

type rescheduleBookingIn struct {
	BookingID    string `json:"booking_id"`
	NewSlotStart string `json:"new_slot_start" jsonschema:"the new start as RFC3339; the duration is preserved"`
	// SkipAvailability is only a request; see createBookingIn.
	SkipAvailability bool `json:"skip_availability,omitempty" jsonschema:"owners and admins only: move the booking to this time even though it is outside the hosts' availability, inside the minimum notice or beyond the booking window. Never bypasses the double-booking check, and never moves to a time in the past. Refused, with nothing changed, for any other caller"`
}

// errRescheduleOutsideAvailability is reschedule_booking's refusal for a target that
// fails minimum notice, the booking window or the hosts' hours (errSlotUnavailable from
// validateRescheduleTime). It is worded apart from the double-booking refusal on
// purpose: this one an owner or admin can lift with skip_availability, a collision
// nobody can.
var errRescheduleOutsideAvailability = errors.New("the new time is outside availability (working hours, minimum notice or booking window); an owner or admin can resend with skip_availability")

func (h *Handler) mcpRescheduleBooking(ctx context.Context, _ *mcp.CallToolRequest, in rescheduleBookingIn) (*mcp.CallToolResult, bookingJSON, error) {
	// First, before the booking is loaded and before the member visibility check below: a
	// caller who may not use the override gets the same explicit refusal whether or not
	// the booking exists or is theirs.
	overrideBy, err := mcpAvailabilityOverride(ctx, in.SkipAvailability)
	if err != nil {
		return nil, bookingJSON{}, err
	}
	if in.BookingID == "" || in.NewSlotStart == "" {
		return nil, bookingJSON{}, fmt.Errorf("booking_id and new_slot_start are required")
	}
	newStart, err := time.Parse(time.RFC3339, in.NewSlotStart)
	if err != nil {
		return nil, bookingJSON{}, fmt.Errorf("new_slot_start must be RFC3339")
	}
	b, err := h.bookingSvc.Get(ctx, in.BookingID)
	if err != nil {
		if errors.Is(err, booking.ErrNotFound) {
			return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
		}
		return nil, bookingJSON{}, fmt.Errorf("get booking: %w", err)
	}
	// Members may reschedule only bookings they primarily host (matching cancel).
	if userID, fullAccess := mcpCallerScope(ctx); !fullAccess && b.HostID != userID {
		return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
	}
	var durMins int
	if err := h.db.QueryRowContext(ctx, `SELECT duration_minutes FROM event_types WHERE id = ?`, b.EventTypeID).Scan(&durMins); err != nil {
		return nil, bookingJSON{}, fmt.Errorf("load duration: %w", err)
	}
	newEnd := newStart.Add(time.Duration(durMins) * time.Minute)
	overridden, err := h.validateRescheduleTime(ctx, b.ID, b.EventTypeID, b.HostID, newStart, newEnd, overrideBy != "")
	if err != nil {
		// A target that has already passed is refused with or without the flag, and
		// must not be answered with "resend with skip_availability": that would not help.
		if errors.Is(err, errStartInPast) || (errors.Is(err, errSlotUnavailable) && startInPast(newStart)) {
			return nil, bookingJSON{}, errStartInPast
		}
		if errors.Is(err, errSlotUnavailable) {
			return nil, bookingJSON{}, errRescheduleOutsideAvailability
		}
		return nil, bookingJSON{}, fmt.Errorf("validate reschedule time: %w", err)
	}
	if !overridden {
		// The target is normally bookable (or no override was asked for): this is an
		// ordinary move, which records nothing and clears an earlier override.
		overrideBy = ""
	}

	previousStart, previousEnd := b.StartAt, b.EndAt
	// overrideBy goes into the same UPDATE as the new times: set to the acting user when
	// the override was needed, cleared by a normal move.
	updated, err := h.bookingSvc.Reschedule(ctx, b.ID, newStart, newEnd, overrideBy)
	if err != nil {
		switch {
		case errors.Is(err, booking.ErrDoubleBooked):
			return nil, bookingJSON{}, fmt.Errorf("that time slot is no longer available")
		case errors.Is(err, booking.ErrAlreadyCancelled):
			return nil, bookingJSON{}, fmt.Errorf("this booking has been cancelled")
		case errors.Is(err, booking.ErrNotFound):
			return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
		default:
			return nil, bookingJSON{}, fmt.Errorf("reschedule: %w", err)
		}
	}
	out := toBookingJSON(updated)
	out.EventTypeSlug = h.slugForEventTypeID(ctx, updated.EventTypeID)
	go h.rescheduleSideEffects(*updated, b.EventTypeID, previousStart, previousEnd) // #nosec G118 -- deliberately its own context.Background(); see rescheduleSideEffects' doc comment
	return nil, out, nil
}

// ── cancel_booking ───────────────────────────────────────────────────────────

type cancelBookingIn struct {
	BookingID string `json:"booking_id"`
	Reason    string `json:"reason,omitempty"`
}

func (h *Handler) mcpCancelBooking(ctx context.Context, _ *mcp.CallToolRequest, in cancelBookingIn) (*mcp.CallToolResult, bookingJSON, error) {
	if in.BookingID == "" {
		return nil, bookingJSON{}, fmt.Errorf("booking_id is required")
	}
	// Admins/owner (and the local stdio operator) may cancel any booking; a member may
	// cancel only one they primarily host (Cancel enforces host_id, returning ErrNotFound
	// otherwise — so a member can't probe or cancel others' bookings).
	userID, fullAccess := mcpCallerScope(ctx)
	var cancelErr error
	if fullAccess {
		cancelErr = h.bookingSvc.CancelByID(ctx, in.BookingID, in.Reason)
	} else {
		cancelErr = h.bookingSvc.Cancel(ctx, userID, in.BookingID, in.Reason)
	}
	if err := cancelErr; err != nil {
		switch {
		case errors.Is(err, booking.ErrNotFound):
			return nil, bookingJSON{}, fmt.Errorf("booking not found: %s", in.BookingID)
		case errors.Is(err, booking.ErrAlreadyCancelled):
			return nil, bookingJSON{}, fmt.Errorf("booking already cancelled")
		default:
			return nil, bookingJSON{}, fmt.Errorf("cancel booking: %w", err)
		}
	}
	b, err := h.bookingSvc.Get(ctx, in.BookingID)
	if err != nil {
		return nil, bookingJSON{}, fmt.Errorf("fetch cancelled booking: %w", err)
	}
	out := toBookingJSON(b)
	out.EventTypeSlug = h.slugForEventTypeID(ctx, b.EventTypeID)
	go h.cancelSideEffects(*b) // #nosec G118 -- deliberately its own context.Background(); see cancelSideEffects' doc comment
	return nil, out, nil
}

// ── get_meeting_notes ─────────────────────────────────────────────────────────

type getMeetingNotesIn struct {
	BookingID string `json:"booking_id" jsonschema:"the booking's id (as returned by list_bookings)"`
}

type meetingNotesOut struct {
	Exists  bool   `json:"exists"`
	Content string `json:"content,omitempty"`
	Status  string `json:"status,omitempty"`
}

func (h *Handler) mcpGetMeetingNotes(ctx context.Context, _ *mcp.CallToolRequest, in getMeetingNotesIn) (*mcp.CallToolResult, meetingNotesOut, error) {
	// A member may only read meetings they host; don't reveal others' meeting content.
	if userID, fullAccess := mcpCallerScope(ctx); !fullAccess && !h.userHostsBooking(ctx, userID, in.BookingID) {
		return nil, meetingNotesOut{}, fmt.Errorf("booking not found: %s", in.BookingID)
	}
	var content, status string
	switch err := h.db.QueryRowContext(ctx,
		`SELECT content, status FROM notes WHERE booking_id = ?`, in.BookingID).Scan(&content, &status); err {
	case nil:
	case sql.ErrNoRows:
		return nil, meetingNotesOut{Exists: false}, nil
	default:
		return nil, meetingNotesOut{}, fmt.Errorf("get notes: %w", err)
	}
	return nil, meetingNotesOut{Exists: content != "", Content: content, Status: status}, nil
}

// ── get_transcript ────────────────────────────────────────────────────────────

type getTranscriptIn struct {
	BookingID string `json:"booking_id" jsonschema:"the booking's id (as returned by list_bookings)"`
}

type transcriptOut struct {
	Exists bool   `json:"exists"`
	Text   string `json:"text,omitempty"`
}

func (h *Handler) mcpGetTranscript(ctx context.Context, _ *mcp.CallToolRequest, in getTranscriptIn) (*mcp.CallToolResult, transcriptOut, error) {
	if userID, fullAccess := mcpCallerScope(ctx); !fullAccess && !h.userHostsBooking(ctx, userID, in.BookingID) {
		return nil, transcriptOut{}, fmt.Errorf("booking not found: %s", in.BookingID)
	}
	rows, err := h.db.QueryContext(ctx,
		`SELECT text FROM transcripts WHERE booking_id = ? AND status = 'complete' ORDER BY created_at`, in.BookingID)
	if err != nil {
		return nil, transcriptOut{}, fmt.Errorf("get transcript: %w", err)
	}
	var parts []string
	for rows.Next() {
		var t string
		if rows.Scan(&t) == nil && t != "" {
			parts = append(parts, t)
		}
	}
	rows.Close() // #nosec G104 -- rows already fully consumed above; nothing actionable on close error
	return nil, transcriptOut{Exists: len(parts) > 0, Text: strings.Join(parts, "\n\n")}, nil
}
