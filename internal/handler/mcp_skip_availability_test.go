package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/db"
	"github.com/calnode/calnode/internal/slots"
	"github.com/calnode/calnode/internal/uid"
)

// Tests for skip_availability on the MCP booking tools (#270). They call the tool
// handlers directly with a bound caller rather than through connectMCP: the in-memory
// transport binds no caller, which is the stdio case, and every rule under test hangs on
// who the caller is.

// skipAvailabilityFixture is a workspace with an owner, a second admin and a member, and
// one 30-minute event type hosted by the owner, who works 09:00-17:00 UTC every day. That
// gives an unambiguous "outside availability" (22:00) and "inside" (10:00).
type skipAvailabilityFixture struct {
	h        *Handler
	db       *sql.DB
	etID     string
	ownerID  string
	adminID  string
	memberID string

	ownerCtx  context.Context
	adminCtx  context.Context
	memberCtx context.Context
}

const skipAvailabilitySlug = "after-hours"

func newSkipAvailabilityFixture(t *testing.T) *skipAvailabilityFixture {
	t.Helper()
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatalf("db open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := New(database, slog.Default())

	// Owner (first user → owner+admin).
	rec := httptest.NewRecorder()
	h.Setup(rec, httptest.NewRequest(http.MethodPost, "/v1/setup",
		strings.NewReader(`{"name":"Owner","email":"owner@example.com","timezone":"UTC"}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d — %s", rec.Code, rec.Body.String())
	}
	var setup struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setup); err != nil {
		t.Fatalf("decode setup: %v", err)
	}
	f := &skipAvailabilityFixture{h: h, db: database, ownerID: setup.UserID, adminID: "admin-2", memberID: "member-1"}

	if _, err := database.Exec(`INSERT INTO users (id, email, name, iana_timezone, is_admin) VALUES (?, ?, ?, ?, 1)`,
		f.adminID, "admin@example.com", "Admin", "UTC"); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO users (id, email, name, iana_timezone) VALUES (?, ?, ?, ?)`,
		f.memberID, "member@example.com", "Member", "UTC"); err != nil {
		t.Fatalf("insert member: %v", err)
	}

	ereq := httptest.NewRequest(http.MethodPost, "/v1/event-types",
		strings.NewReader(`{"slug":"`+skipAvailabilitySlug+`","name":"After hours","duration_minutes":30,"location_type":"phone","location_value":"+1 555 111 2222","max_future_days":0}`))
	ereq = ereq.WithContext(context.WithValue(ereq.Context(), ctxKeyUser, AuthUser{ID: f.ownerID, IsAdmin: true, IsOwner: true}))
	erec := httptest.NewRecorder()
	h.CreateEventType(erec, ereq)
	if erec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d — %s", erec.Code, erec.Body.String())
	}
	if err := database.QueryRow(`SELECT id FROM event_types WHERE slug = ?`, skipAvailabilitySlug).Scan(&f.etID); err != nil {
		t.Fatalf("event type id: %v", err)
	}

	for day := 0; day < 7; day++ {
		if _, err := database.Exec(
			`INSERT INTO availability_rules (id, user_id, day_of_week, start_time, end_time) VALUES (?, ?, ?, '09:00', '17:00')`,
			uid.New(), f.ownerID, day); err != nil {
			t.Fatalf("seed availability day %d: %v", day, err)
		}
	}

	f.ownerCtx = withMCPCaller(context.Background(), mcpCaller{UserID: f.ownerID, IsAdmin: true})
	f.adminCtx = withMCPCaller(context.Background(), mcpCaller{UserID: f.adminID, IsAdmin: true})
	f.memberCtx = withMCPCaller(context.Background(), mcpCaller{UserID: f.memberID, IsAdmin: false})
	return f
}

// at is a time on 2027-02-01, inside the 365-day window of the pinned test clock
// (2026-06-01, see testmain_test.go).
func (f *skipAvailabilityFixture) at(hour, minute int) time.Time {
	return time.Date(2027, 2, 1, hour, minute, 0, 0, time.UTC)
}

// create calls the create_booking tool. Every call uses its own attendee address so the
// per-invitee limits never decide the outcome.
func (f *skipAvailabilityFixture) create(ctx context.Context, start time.Time, attendee string, skip bool) (bookingJSON, error) {
	_, out, err := f.h.mcpCreateBooking(ctx, nil, createBookingIn{
		EventTypeID:      skipAvailabilitySlug,
		SlotStart:        start.Format(time.RFC3339),
		AttendeeName:     "Pat Booker",
		AttendeeEmail:    attendee,
		SkipAvailability: skip,
	})
	return out, err
}

func (f *skipAvailabilityFixture) mustCreate(t *testing.T, ctx context.Context, start time.Time, attendee string, skip bool) string {
	t.Helper()
	out, err := f.create(ctx, start, attendee, skip)
	if err != nil {
		t.Fatalf("create_booking at %s (skip_availability=%v): %v", start.Format(time.RFC3339), skip, err)
	}
	return out.ID
}

func (f *skipAvailabilityFixture) bookingCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM bookings`).Scan(&n); err != nil {
		t.Fatalf("count bookings: %v", err)
	}
	return n
}

// overrideBy reads the stored column as it is, so "cleared" means NULL and not an empty
// string.
func (f *skipAvailabilityFixture) overrideBy(t *testing.T, bookingID string) sql.NullString {
	t.Helper()
	var v sql.NullString
	if err := f.db.QueryRow(`SELECT availability_override_by FROM bookings WHERE id = ?`, bookingID).Scan(&v); err != nil {
		t.Fatalf("read availability_override_by: %v", err)
	}
	return v
}

// Test 1 of #270: the override never bypasses the double-booking check on create.
func TestMCP_skipAvailability_createStillRefusesConflict(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.mustCreate(t, f.ownerCtx, f.at(22, 0), "first@example.com", true)

	// 22:15 overlaps the 22:00-22:30 booking.
	_, err := f.create(f.ownerCtx, f.at(22, 15), "second@example.com", true)
	if err == nil {
		t.Fatal("create_booking with skip_availability on a colliding time succeeded; want a refusal")
	}
	if n := f.bookingCount(t); n != 1 {
		t.Fatalf("bookings after refused override = %d; want 1 (no row created)", n)
	}

	// The tool reports a conflict in the same words as an unavailable slot, so pin the
	// cause one layer down: it is the overlap check that refuses, not availability.
	_, err = f.h.createBookingForSlug(context.Background(), skipAvailabilitySlug, f.at(22, 15),
		booking.Attendee{Name: "Pat Booker", Email: "third@example.com", IANATimezone: "UTC"}, nil, f.ownerID)
	if !errors.Is(err, booking.ErrDoubleBooked) {
		t.Fatalf("override on a colliding time: err = %v; want booking.ErrDoubleBooked", err)
	}
	if n := f.bookingCount(t); n != 1 {
		t.Fatalf("bookings after second refused override = %d; want 1", n)
	}

	// Control: the same request on a free time outside availability goes through, so the
	// refusals above are about the collision and nothing else.
	f.mustCreate(t, f.ownerCtx, f.at(23, 0), "fourth@example.com", true)
	if n := f.bookingCount(t); n != 2 {
		t.Fatalf("bookings after override on a free time = %d; want 2", n)
	}
}

// Test 3 of #270: a caller who is not owner or admin is refused explicitly, and nothing
// is booked. The flag is never silently dropped, not even for a time the member could
// have booked without it.
func TestMCP_skipAvailability_memberRefused(t *testing.T) {
	f := newSkipAvailabilityFixture(t)

	for name, start := range map[string]time.Time{
		"outside availability": f.at(22, 0),
		"inside availability":  f.at(10, 0),
	} {
		_, err := f.create(f.memberCtx, start, "member-guest@example.com", true)
		if !errors.Is(err, errAvailabilityOverrideForbidden) {
			t.Errorf("%s: member with skip_availability: err = %v; want errAvailabilityOverrideForbidden", name, err)
		}
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after refused member requests = %d; want 0", n)
	}

	// Control: without the flag the member's ordinary booking still works.
	f.mustCreate(t, f.memberCtx, f.at(10, 0), "member-guest@example.com", false)
}

// The stdio transport binds no caller, so there is nobody to record. The flag is refused
// there instead of being attributed to no one; a bound caller without a user id is the
// same case.
func TestMCP_skipAvailability_needsAnIdentity(t *testing.T) {
	f := newSkipAvailabilityFixture(t)

	for name, ctx := range map[string]context.Context{
		"no caller bound (stdio)": context.Background(),
		"caller without user id":  withMCPCaller(context.Background(), mcpCaller{UserID: "", IsAdmin: true}),
	} {
		_, err := f.create(ctx, f.at(22, 0), "guest@example.com", true)
		if !errors.Is(err, errAvailabilityOverrideNoIdentity) {
			t.Errorf("%s: err = %v; want errAvailabilityOverrideNoIdentity", name, err)
		}
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after refused requests = %d; want 0", n)
	}

	// Control: stdio without the flag keeps working as before.
	f.mustCreate(t, context.Background(), f.at(10, 0), "guest@example.com", false)
}

// Test 4 of #270: an authorised override that succeeds records the acting user.
func TestMCP_skipAvailability_recordsActingUser(t *testing.T) {
	f := newSkipAvailabilityFixture(t)

	// Without the flag the same time is refused as before, also for the owner.
	if _, err := f.create(f.ownerCtx, f.at(22, 0), "late@example.com", false); err == nil {
		t.Fatal("create_booking outside availability without skip_availability succeeded; want the existing refusal")
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after refused request = %d; want 0", n)
	}

	id := f.mustCreate(t, f.ownerCtx, f.at(22, 0), "late@example.com", true)
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by = %+v; want the owner's id %q", got, f.ownerID)
	}

	// The acting user is the caller, not the host: a second admin booking the owner's
	// event type is the one recorded.
	id = f.mustCreate(t, f.adminCtx, f.at(23, 0), "later@example.com", true)
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.adminID {
		t.Errorf("availability_override_by = %+v; want the acting admin's id %q", got, f.adminID)
	}

	// An ordinary booking records nothing.
	id = f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", false)
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by on a normal booking = %q; want NULL", got.String)
	}
}

// The override is recorded only when it was needed. An owner who sends the flag for a
// time that is normally bookable gets an ordinary booking: the column means "where this
// booking currently sits", and this one sits in a regular slot.
func TestMCP_skipAvailability_notRecordedForBookableSlot(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", true)
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by for a normally bookable slot = %q; want NULL", got.String)
	}
}

// makeRoundRobin turns the fixture event type into a round robin between the owner
// (works 09:00-17:00) and the member, who has no availability at all and is therefore
// outside their hours at any time.
func (f *skipAvailabilityFixture) makeRoundRobin(t *testing.T) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE event_types SET routing_mode = 'round_robin' WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("set round_robin: %v", err)
	}
	if _, err := f.db.Exec(`DELETE FROM event_type_hosts WHERE event_type_id = ?`, f.etID); err != nil {
		t.Fatalf("clear hosts: %v", err)
	}
	for i, id := range []string{f.ownerID, f.memberID} {
		if _, err := f.db.Exec(`INSERT INTO event_type_hosts (id, event_type_id, user_id, role, priority) VALUES (?, ?, ?, 'rotation', ?)`,
			uid.New(), f.etID, id, i); err != nil {
			t.Fatalf("insert rotation host: %v", err)
		}
	}
}

func (f *skipAvailabilityFixture) hostOf(t *testing.T, bookingID string) string {
	t.Helper()
	var hostID string
	if err := f.db.QueryRow(`SELECT host_id FROM bookings WHERE id = ?`, bookingID).Scan(&hostID); err != nil {
		t.Fatalf("read host: %v", err)
	}
	return hostID
}

// Round robin, where "the slot exists" and "who takes it" are two questions. The slot
// exists as soon as one rotation host is within hours, so the rules can pass while that
// host is already taken. The host outside their hours is then the only one left, and
// booking them is what the override is for: it goes through, lands on that host, and is
// recorded. Without the flag it is refused as before, and when the in-hours host is
// free the flag changes nothing.
func TestMCP_skipAvailability_roundRobinFallsBackToHostOutsideHours(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.makeRoundRobin(t)

	// The owner is within hours and free: an ordinary booking on the owner, with the flag
	// or without it, and nothing recorded.
	first := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "first@example.com", true)
	if got := f.hostOf(t, first); got != f.ownerID {
		t.Fatalf("host of the first booking = %q; want the in-hours host %q", got, f.ownerID)
	}
	if got := f.overrideBy(t, first); got.Valid {
		t.Errorf("availability_override_by on a regular round-robin booking = %q; want NULL", got.String)
	}

	// Now the owner is taken at 10:00 and the member is outside their hours. Without the
	// flag nobody is left.
	if _, err := f.create(f.ownerCtx, f.at(10, 0), "second@example.com", false); err == nil {
		t.Fatal("create_booking without skip_availability succeeded with the only in-hours host taken")
	}
	if n := f.bookingCount(t); n != 1 {
		t.Fatalf("bookings after the refused request = %d; want 1", n)
	}

	// With the flag the member is booked, outside their hours, and that is recorded.
	second := f.mustCreate(t, f.adminCtx, f.at(10, 0), "second@example.com", true)
	if got := f.hostOf(t, second); got != f.memberID {
		t.Errorf("host of the override booking = %q; want the host outside their hours %q", got, f.memberID)
	}
	if got := f.overrideBy(t, second); !got.Valid || got.String != f.adminID {
		t.Errorf("availability_override_by = %+v; want the acting admin's id %q", got, f.adminID)
	}

	// Both hosts are taken now: the override does not get past the overlap check.
	_, err := f.h.createBookingForSlug(context.Background(), skipAvailabilitySlug, f.at(10, 0),
		booking.Attendee{Name: "Pat Booker", Email: "third@example.com", IANATimezone: "UTC"}, nil, f.ownerID)
	if !errors.Is(err, booking.ErrDoubleBooked) {
		t.Errorf("override with every rotation host taken: err = %v; want booking.ErrDoubleBooked", err)
	}
	if n := f.bookingCount(t); n != 2 {
		t.Fatalf("bookings = %d; want 2", n)
	}

	// A time outside everyone's hours still works under the override and is recorded.
	late := f.mustCreate(t, f.ownerCtx, f.at(22, 0), "late@example.com", true)
	if got := f.overrideBy(t, late); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by at 22:00 = %+v; want %q", got, f.ownerID)
	}
}

// busyCalendar is a fake calendar provider that reports the given users as busy.
type busyCalendar struct {
	calendar.Provider
	busy map[string][]slots.Interval
}

func (p *busyCalendar) Name() string { return "google" }
func (p *busyCalendar) FreeBusy(_ context.Context, id string, from, to time.Time) ([]slots.Interval, error) {
	var out []slots.Interval
	for _, iv := range p.busy[id] {
		if iv.Start.Before(to) && iv.End.After(from) {
			out = append(out, iv)
		}
	}
	return out, nil
}

// The same round-robin fallback when what takes the in-hours host is their external
// calendar rather than another booking. The calendar busy check is never waived: with
// the flag the booking goes to the host outside their hours, whose calendar is free; a
// host whose calendar is busy is not booked, in hours or out.
func TestMCP_skipAvailability_roundRobinFallbackOnCalendarBusy(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.makeRoundRobin(t)
	slot := slots.Interval{Start: f.at(10, 0), End: f.at(10, 30)}
	provider := &busyCalendar{busy: map[string][]slots.Interval{f.ownerID: {slot}}}
	svc := calendar.NewService(f.db)
	svc.Register(provider)
	f.h.SetCalendar(svc)

	if _, err := f.create(f.ownerCtx, f.at(10, 0), "first@example.com", false); err == nil {
		t.Fatal("create_booking without skip_availability succeeded with the in-hours host's calendar busy")
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after the refused request = %d; want 0", n)
	}

	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "first@example.com", true)
	if got := f.hostOf(t, id); got != f.memberID {
		t.Errorf("host = %q; want the host outside their hours %q", got, f.memberID)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by = %+v; want %q", got, f.ownerID)
	}

	// At 11:00 the owner's calendar is free but the member's is busy: the regular booking
	// goes to the owner, unrecorded. At 12:00 both calendars are busy: the override does
	// not get past the calendar check for the host outside their hours either.
	provider.busy = map[string][]slots.Interval{
		f.memberID: {{Start: f.at(11, 0), End: f.at(12, 30)}},
		f.ownerID:  {{Start: f.at(12, 0), End: f.at(12, 30)}},
	}
	id = f.mustCreate(t, f.ownerCtx, f.at(11, 0), "second@example.com", true)
	if got := f.hostOf(t, id); got != f.ownerID {
		t.Errorf("host at 11:00 = %q; want the in-hours host %q", got, f.ownerID)
	}
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by at 11:00 = %q; want NULL", got.String)
	}
	if _, err := f.create(f.ownerCtx, f.at(12, 0), "third@example.com", true); err == nil {
		t.Error("create_booking with skip_availability succeeded although every host's calendar is busy")
	}
	if n := f.bookingCount(t); n != 2 {
		t.Fatalf("bookings = %d; want 2", n)
	}
}

// The override waives the availability refusal (errSlotUnavailable) and nothing else.
// Every other reason a booking cannot be made is reported as it is, with the flag as
// without it, and nothing is written.
func TestMCP_skipAvailability_waivesOnlyTheAvailabilityRefusal(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	outside := f.at(22, 0)

	// An infrastructure error from the rules themselves is not a refusal to waive.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	et := &bookableEventType{ID: f.etID}
	overridden, err := f.h.validateBookingTime(cancelled, et, "fixed", []string{f.ownerID}, nil, outside, outside.Add(30*time.Minute), true)
	if err == nil || errors.Is(err, errSlotUnavailable) || overridden {
		t.Errorf("validateBookingTime on a failing lookup: overridden=%v err=%v; want the error back and nothing waived", overridden, err)
	}

	// Unknown event type.
	_, _, err = f.h.mcpCreateBooking(f.ownerCtx, nil, createBookingIn{
		EventTypeID: "no-such-event", SlotStart: outside.Format(time.RFC3339),
		AttendeeName: "Pat Booker", AttendeeEmail: "pat@example.com", SkipAvailability: true,
	})
	if err == nil || !strings.Contains(err.Error(), "event type not found") {
		t.Errorf("unknown event type: err = %v; want \"event type not found\"", err)
	}

	// Invalid attendee address and unparsable time.
	if _, err := f.create(f.ownerCtx, outside, "not-an-address", true); err == nil {
		t.Error("invalid attendee email was accepted under skip_availability")
	}
	_, _, err = f.h.mcpCreateBooking(f.ownerCtx, nil, createBookingIn{
		EventTypeID: skipAvailabilitySlug, SlotStart: "tomorrow at ten",
		AttendeeName: "Pat Booker", AttendeeEmail: "pat@example.com", SkipAvailability: true,
	})
	if err == nil {
		t.Error("unparsable slot_start was accepted under skip_availability")
	}

	// A paid event type cannot be booked through MCP at all.
	if _, err := f.db.Exec(`UPDATE event_types SET price_cents = 5000 WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("set price: %v", err)
	}
	if _, err := f.create(f.ownerCtx, outside, "pat@example.com", true); !errors.Is(err, errPaymentRequired) {
		t.Errorf("paid event type: err = %v; want errPaymentRequired", err)
	}
	if _, err := f.db.Exec(`UPDATE event_types SET price_cents = 0 WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("reset price: %v", err)
	}

	// An event type that is not bookable (deactivated).
	if _, err := f.db.Exec(`UPDATE event_types SET is_active = 0 WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if _, err := f.create(f.ownerCtx, outside, "pat@example.com", true); err == nil {
		t.Error("deactivated event type was booked under skip_availability")
	}

	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after refused requests = %d; want 0", n)
	}
}

// setBookingWindow changes the fixture event type's minimum notice and booking window.
func (f *skipAvailabilityFixture) setBookingWindow(t *testing.T, minNoticeMinutes, maxFutureDays int) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE event_types SET min_notice_minutes = ?, max_future_days = ? WHERE id = ?`,
		minNoticeMinutes, maxFutureDays, f.etID); err != nil {
		t.Fatalf("set booking window: %v", err)
	}
}

// The other two rules the override waives, each on its own and inside the hosts' hours,
// so the availability windows cannot be what decides: minimum notice, and the booking
// window (max_future_days). The test clock is pinned to 2026-06-01T00:00Z.
func TestMCP_skipAvailability_waivesMinNoticeAndBookingWindow(t *testing.T) {
	cases := []struct {
		name             string
		minNoticeMinutes int
		maxFutureDays    int
		start            time.Time
	}{
		{
			name:             "inside the minimum notice",
			minNoticeMinutes: 48 * 60,
			start:            time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC), // 10h ahead, 48h required
		},
		{
			name:          "beyond the booking window",
			maxFutureDays: 30,
			start:         time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC), // 92 days ahead, 30 allowed
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSkipAvailabilityFixture(t)
			f.setBookingWindow(t, tc.minNoticeMinutes, tc.maxFutureDays)

			if _, err := f.create(f.ownerCtx, tc.start, "guest@example.com", false); err == nil {
				t.Fatal("create_booking without skip_availability succeeded; the fixture does not exercise the rule")
			}
			if n := f.bookingCount(t); n != 0 {
				t.Fatalf("bookings after refused request = %d; want 0", n)
			}
			if _, err := f.create(f.memberCtx, tc.start, "guest@example.com", true); !errors.Is(err, errAvailabilityOverrideForbidden) {
				t.Errorf("member with skip_availability: err = %v; want errAvailabilityOverrideForbidden", err)
			}

			id := f.mustCreate(t, f.ownerCtx, tc.start, "guest@example.com", true)
			if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
				t.Errorf("availability_override_by = %+v; want the owner's id %q", got, f.ownerID)
			}
		})
	}
}

// mcpOverHTTP serves the MCP endpoint the way the server mounts /mcp: bearer
// authentication, then MCPCallerMiddleware, then the streamable handler. It returns a
// function that opens a client session authenticated with the given API key.
func (f *skipAvailabilityFixture) mcpOverHTTP(t *testing.T) func(apiKey string) *mcp.ClientSession {
	t.Helper()
	srv := f.h.MCPServer()
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
	ts := httptest.NewServer(auth.RequireBearerToken(f.h.VerifyMCPBearer, nil)(f.h.MCPCallerMiddleware(streamable)))
	t.Cleanup(ts.Close)

	return func(apiKey string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
		cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
			Endpoint:             ts.URL,
			HTTPClient:           &http.Client{Transport: bearerRoundTripper{token: apiKey}},
			DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("MCP connect over HTTP: %v", err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		return cs
	}
}

type bearerRoundTripper struct{ token string }

func (b bearerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// issueAPIKey stores an API key for userID and returns the raw key.
func (f *skipAvailabilityFixture) issueAPIKey(t *testing.T, userID string) string {
	t.Helper()
	raw := "cno_test_" + uid.New()
	if _, err := f.db.Exec(`INSERT INTO api_keys (id, user_id, name, key_hash, created_at) VALUES (?, ?, 'test', ?, ?)`,
		uid.New(), userID, hashAPIKey(raw), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("insert api key: %v", err)
	}
	return raw
}

func toolResultText(res *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String()
}

// Test 3 of #270 end to end: the privilege comes from the authenticated caller, resolved
// server-side by MCPCallerMiddleware from the bearer token, and from nothing in the
// request. A member's token with skip_availability is refused explicitly and books
// nothing, also when the arguments try to claim a role; the owner's token with the very
// same arguments books and is recorded.
func TestMCP_skipAvailability_overHTTP_identityComesFromTheToken(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	connect := f.mcpOverHTTP(t)
	args := map[string]any{
		"event_type_id":     skipAvailabilitySlug,
		"slot_start":        f.at(22, 0).Format(time.RFC3339),
		"attendee_name":     "Pat Booker",
		"attendee_email":    "pat@example.com",
		"skip_availability": true,
	}

	member := connect(f.issueAPIKey(t, f.memberID))
	res, err := member.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_booking", Arguments: args})
	if err != nil {
		t.Fatalf("member create_booking call: %v", err)
	}
	if !res.IsError {
		t.Fatalf("member create_booking with skip_availability was not refused: %+v", res.Content)
	}
	if got := toolResultText(res); !strings.Contains(got, errAvailabilityOverrideForbidden.Error()) {
		t.Errorf("member refusal = %q; want it to carry %q", got, errAvailabilityOverrideForbidden.Error())
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after the member's refused request = %d; want 0", n)
	}

	// Fields that assert a privilege are not part of the tool's input. Whatever the SDK
	// does with them (it rejects unknown arguments), no booking may come of it.
	claiming := map[string]any{"is_admin": true, "role": "owner", "user_id": f.ownerID, "availability_override_by": f.ownerID}
	for k, v := range args {
		claiming[k] = v
	}
	res, err = member.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_booking", Arguments: claiming})
	if err == nil && !res.IsError {
		t.Errorf("member create_booking claiming a role in its arguments was not refused: %+v", res.Content)
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings after the member's role-claiming request = %d; want 0", n)
	}

	owner := connect(f.issueAPIKey(t, f.ownerID))
	res, err = owner.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_booking", Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("owner create_booking with skip_availability: err=%v result=%+v", err, res)
	}
	var id string
	var by sql.NullString
	if err := f.db.QueryRow(`SELECT id, availability_override_by FROM bookings`).Scan(&id, &by); err != nil {
		t.Fatalf("read the owner's booking: %v", err)
	}
	if !by.Valid || by.String != f.ownerID {
		t.Errorf("availability_override_by = %+v; want the owner's id %q, taken from the token", by, f.ownerID)
	}
}

// reschedule calls the reschedule_booking tool.
func (f *skipAvailabilityFixture) reschedule(ctx context.Context, bookingID string, newStart time.Time, skip bool) error {
	_, _, err := f.h.mcpRescheduleBooking(ctx, nil, rescheduleBookingIn{
		BookingID:        bookingID,
		NewSlotStart:     newStart.Format(time.RFC3339),
		SkipAvailability: skip,
	})
	return err
}

func (f *skipAvailabilityFixture) startAt(t *testing.T, bookingID string) time.Time {
	t.Helper()
	b, err := f.h.bookingSvc.Get(context.Background(), bookingID)
	if err != nil {
		t.Fatalf("get booking: %v", err)
	}
	return b.StartAt
}

// rescheduleConflictText is what reschedule_booking says when the target collides with
// another booking. Tests 2 and 5 hold it apart from the availability refusal.
const rescheduleConflictText = "that time slot is no longer available"

// Test 2 of #270: the override never bypasses the double-booking check on reschedule
// either. Its own test, because reschedule is a separate path from create.
func TestMCP_skipAvailability_rescheduleStillRefusesConflict(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.mustCreate(t, f.ownerCtx, f.at(22, 0), "evening@example.com", true)
	normal := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", false)

	for name, target := range map[string]time.Time{
		"exact start": f.at(22, 0),
		"overlap":     f.at(22, 15),
	} {
		err := f.reschedule(f.ownerCtx, normal, target, true)
		if err == nil {
			t.Fatalf("%s: reschedule_booking with skip_availability onto a taken time succeeded; want a refusal", name)
		}
		if err.Error() != rescheduleConflictText {
			t.Errorf("%s: err = %q; want the conflict refusal %q", name, err, rescheduleConflictText)
		}
		if errors.Is(err, errRescheduleOutsideAvailability) {
			t.Errorf("%s: a collision was reported as an availability refusal", name)
		}
	}
	if got := f.startAt(t, normal); !got.Equal(f.at(10, 0)) {
		t.Errorf("start_at after refused reschedule = %s; want it unchanged at 10:00", got)
	}
	if got := f.overrideBy(t, normal); got.Valid {
		t.Errorf("availability_override_by after refused reschedule = %q; want NULL", got.String)
	}

	// Control: the same request onto a free time outside availability goes through.
	if err := f.reschedule(f.ownerCtx, normal, f.at(23, 0), true); err != nil {
		t.Fatalf("reschedule_booking with skip_availability onto a free time: %v", err)
	}
}

// Test 3 of #270, reschedule half: a member sending the flag is refused explicitly and
// the booking does not move - for their own booking, for someone else's, and for one
// that does not exist, all with the same error.
func TestMCP_skipAvailability_memberRefusedOnReschedule(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	start := f.at(10, 0)
	own, err := f.h.bookingSvc.Create(context.Background(), booking.CreateParams{
		EventTypeID: f.etID,
		HostIDs:     []string{f.memberID},
		RoutingMode: "fixed",
		StartAt:     start,
		EndAt:       start.Add(30 * time.Minute),
		Organizer:   booking.Attendee{Name: "Booker", Email: "booker@example.com", IANATimezone: "UTC"},
	})
	if err != nil {
		t.Fatalf("create member-hosted booking: %v", err)
	}
	others := f.mustCreate(t, f.ownerCtx, f.at(11, 0), "other@example.com", false)

	for name, id := range map[string]string{
		"own booking":     own.ID,
		"owner's booking": others,
		"unknown booking": "does-not-exist",
	} {
		for _, target := range []time.Time{f.at(22, 0), f.at(14, 0)} {
			err := f.reschedule(f.memberCtx, id, target, true)
			if !errors.Is(err, errAvailabilityOverrideForbidden) {
				t.Errorf("%s → %s: err = %v; want errAvailabilityOverrideForbidden", name, target.Format("15:04"), err)
			}
		}
	}
	if got := f.startAt(t, own.ID); !got.Equal(start) {
		t.Errorf("member's booking moved to %s; want it unchanged", got)
	}
	if got := f.overrideBy(t, own.ID); got.Valid {
		t.Errorf("availability_override_by = %q; want NULL", got.String)
	}

	// The stdio transport is refused here as on create: nobody to record.
	if err := f.reschedule(context.Background(), others, f.at(22, 0), true); !errors.Is(err, errAvailabilityOverrideNoIdentity) {
		t.Errorf("stdio with skip_availability: err = %v; want errAvailabilityOverrideNoIdentity", err)
	}
	if got := f.startAt(t, others); !got.Equal(f.at(11, 0)) {
		t.Errorf("owner's booking moved to %s; want it unchanged", got)
	}
}

// Test 4 of #270, reschedule half: an override on reschedule records whoever made this
// move, replacing an earlier actor, in the same statement as the new time.
func TestMCP_skipAvailability_rescheduleRecordsActingUser(t *testing.T) {
	f := newSkipAvailabilityFixture(t)

	// A normal booking moved outside availability by the owner.
	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "guest@example.com", false)
	if err := f.reschedule(f.ownerCtx, id, f.at(22, 0), true); err != nil {
		t.Fatalf("reschedule_booking with skip_availability: %v", err)
	}
	if got := f.startAt(t, id); !got.Equal(f.at(22, 0)) {
		t.Fatalf("start_at = %s; want 22:00", got)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by = %+v; want the owner's id %q", got, f.ownerID)
	}

	// A second admin moves it again under the override: the column now names them.
	if err := f.reschedule(f.adminCtx, id, f.at(23, 0), true); err != nil {
		t.Fatalf("second reschedule_booking with skip_availability: %v", err)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.adminID {
		t.Errorf("availability_override_by = %+v; want the second admin's id %q", got, f.adminID)
	}
}

// Test 5 of #270: moving a booking to a target outside availability without the flag is
// refused with a message that names the reason and the way out, not the generic slot
// error. The gate hangs on the target time, not on the booking's history, so it reads
// the same for a normal booking and for one placed by an override.
func TestMCP_reschedule_unavailableTargetNeedsFlag(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	normal := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", false)
	overridden := f.mustCreate(t, f.ownerCtx, f.at(20, 0), "evening@example.com", true)

	for name, id := range map[string]string{"normal booking": normal, "override booking": overridden} {
		err := f.reschedule(f.ownerCtx, id, f.at(22, 0), false)
		if !errors.Is(err, errRescheduleOutsideAvailability) {
			t.Fatalf("%s: err = %v; want errRescheduleOutsideAvailability", name, err)
		}
		if !strings.Contains(err.Error(), "skip_availability") {
			t.Errorf("%s: refusal %q does not name skip_availability", name, err)
		}
		if err.Error() == rescheduleConflictText || err.Error() == errSlotUnavailable.Error() {
			t.Errorf("%s: refusal %q is the generic slot error", name, err)
		}
	}
	if got := f.startAt(t, normal); !got.Equal(f.at(10, 0)) {
		t.Errorf("normal booking moved to %s; want it unchanged", got)
	}
	if got := f.overrideBy(t, normal); got.Valid {
		t.Errorf("normal booking: availability_override_by = %q; want NULL", got.String)
	}
	// A refused move leaves an existing record alone.
	if got := f.startAt(t, overridden); !got.Equal(f.at(20, 0)) {
		t.Errorf("override booking moved to %s; want it unchanged", got)
	}
	if got := f.overrideBy(t, overridden); !got.Valid || got.String != f.ownerID {
		t.Errorf("override booking: availability_override_by = %+v; want it still %q", got, f.ownerID)
	}
}

// Test 6 of #270: a normal reschedule into a valid slot succeeds and clears the column,
// which means "where this booking currently sits".
func TestMCP_reschedule_normalMoveClearsOverride(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	id := f.mustCreate(t, f.ownerCtx, f.at(22, 0), "evening@example.com", true)
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Fatalf("availability_override_by before the move = %+v; want %q", got, f.ownerID)
	}

	if err := f.reschedule(f.ownerCtx, id, f.at(11, 0), false); err != nil {
		t.Fatalf("normal reschedule_booking into a valid slot: %v", err)
	}
	if got := f.startAt(t, id); !got.Equal(f.at(11, 0)) {
		t.Errorf("start_at = %s; want 11:00", got)
	}
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by after a normal move = %q; want NULL", got.String)
	}
}

// The override is recorded only when it was needed, on reschedule as on create: with
// the flag, a move into a normally bookable slot is an ordinary move. It records nothing
// for a normal booking and clears the column of one an override had placed.
func TestMCP_skipAvailability_rescheduleNotRecordedForBookableTarget(t *testing.T) {
	f := newSkipAvailabilityFixture(t)

	normal := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", false)
	if err := f.reschedule(f.ownerCtx, normal, f.at(14, 0), true); err != nil {
		t.Fatalf("reschedule_booking with skip_availability into a bookable slot: %v", err)
	}
	if got := f.startAt(t, normal); !got.Equal(f.at(14, 0)) {
		t.Errorf("start_at = %s; want 14:00", got)
	}
	if got := f.overrideBy(t, normal); got.Valid {
		t.Errorf("availability_override_by after a move into a bookable slot = %q; want NULL", got.String)
	}

	overridden := f.mustCreate(t, f.ownerCtx, f.at(22, 0), "evening@example.com", true)
	if got := f.overrideBy(t, overridden); !got.Valid {
		t.Fatal("availability_override_by before the move is NULL; the fixture booking is not an override")
	}
	if err := f.reschedule(f.adminCtx, overridden, f.at(11, 0), true); err != nil {
		t.Fatalf("reschedule_booking with skip_availability into a bookable slot: %v", err)
	}
	if got := f.overrideBy(t, overridden); got.Valid {
		t.Errorf("availability_override_by after a move into a bookable slot = %q; want NULL (cleared)", got.String)
	}
}

// Minimum notice and the booking window on reschedule, each on its own and inside the
// hosts' hours: refused with the specific message without the flag, waived and recorded
// with it. The test clock is pinned to 2026-06-01T00:00Z.
func TestMCP_skipAvailability_rescheduleWaivesMinNoticeAndBookingWindow(t *testing.T) {
	cases := []struct {
		name             string
		minNoticeMinutes int
		maxFutureDays    int
		target           time.Time
	}{
		{
			name:             "inside the minimum notice",
			minNoticeMinutes: 48 * 60,
			target:           time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
		},
		{
			name:          "beyond the booking window",
			maxFutureDays: 30,
			target:        time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSkipAvailabilityFixture(t)
			f.setBookingWindow(t, tc.minNoticeMinutes, tc.maxFutureDays)
			// 2026-06-10 10:00 satisfies both rules, so the booking itself is ordinary.
			origin := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
			id := f.mustCreate(t, f.ownerCtx, origin, "guest@example.com", false)

			if err := f.reschedule(f.ownerCtx, id, tc.target, false); !errors.Is(err, errRescheduleOutsideAvailability) {
				t.Fatalf("without skip_availability: err = %v; want errRescheduleOutsideAvailability", err)
			}
			if got := f.startAt(t, id); !got.Equal(origin) {
				t.Fatalf("booking moved to %s by a refused request", got)
			}

			if err := f.reschedule(f.ownerCtx, id, tc.target, true); err != nil {
				t.Fatalf("with skip_availability: %v", err)
			}
			if got := f.startAt(t, id); !got.Equal(tc.target) {
				t.Errorf("start_at = %s; want %s", got, tc.target)
			}
			if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
				t.Errorf("availability_override_by = %+v; want the owner's id %q", got, f.ownerID)
			}
		})
	}
}

// The guest's manage link is one of the "normal reschedules" that clear the column: the
// booker of an override booking moves it into a regular slot through the public
// endpoint, which accepts no flag. The same link cannot move it to another time outside
// availability.
func TestRescheduleByToken_clearsAvailabilityOverride(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	id := f.mustCreate(t, f.ownerCtx, f.at(22, 0), "evening@example.com", true)
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Fatalf("availability_override_by before the move = %+v; want %q", got, f.ownerID)
	}
	tok, err := f.h.bookingSvc.IssueManageToken(context.Background(), id)
	if err != nil {
		t.Fatalf("issue manage token: %v", err)
	}
	viaLink := func(startAt time.Time, extra string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/manage/"+tok+"/reschedule",
			strings.NewReader(`{"start_at":"`+startAt.Format(time.RFC3339)+`"`+extra+`}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("token", tok)
		rec := httptest.NewRecorder()
		f.h.RescheduleByToken(rec, req)
		return rec
	}

	// Outside availability stays out of reach for the link holder, flag in the body or not.
	if rec := viaLink(f.at(23, 0), `,"skip_availability":true`); rec.Code != http.StatusConflict {
		t.Fatalf("manage-link move outside availability: status = %d; want 409 — %s", rec.Code, rec.Body.String())
	}
	if got := f.startAt(t, id); !got.Equal(f.at(22, 0)) {
		t.Fatalf("booking moved to %s by a refused manage-link request", got)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by after a refused move = %+v; want it still %q", got, f.ownerID)
	}

	if rec := viaLink(f.at(11, 0), ""); rec.Code != http.StatusOK {
		t.Fatalf("manage-link move into a valid slot: status = %d; want 200 — %s", rec.Code, rec.Body.String())
	}
	if got := f.startAt(t, id); !got.Equal(f.at(11, 0)) {
		t.Errorf("start_at = %s; want 11:00", got)
	}
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by after a manage-link move = %q; want NULL", got.String)
	}
}

// Test 3 of #270 end to end, reschedule half: a member's token with skip_availability is
// refused by reschedule_booking through the real /mcp stack, and the booking stays put.
func TestMCP_skipAvailability_overHTTP_memberRefusedOnReschedule(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "morning@example.com", false)

	member := f.mcpOverHTTP(t)(f.issueAPIKey(t, f.memberID))
	res, err := member.CallTool(context.Background(), &mcp.CallToolParams{Name: "reschedule_booking", Arguments: map[string]any{
		"booking_id":        id,
		"new_slot_start":    f.at(22, 0).Format(time.RFC3339),
		"skip_availability": true,
	}})
	if err != nil {
		t.Fatalf("member reschedule_booking call: %v", err)
	}
	if !res.IsError {
		t.Fatalf("member reschedule_booking with skip_availability was not refused: %+v", res.Content)
	}
	if got := toolResultText(res); !strings.Contains(got, errAvailabilityOverrideForbidden.Error()) {
		t.Errorf("member refusal = %q; want it to carry %q", got, errAvailabilityOverrideForbidden.Error())
	}
	if got := f.startAt(t, id); !got.Equal(f.at(10, 0)) {
		t.Errorf("booking moved to %s by the member's refused request", got)
	}
}

// On reschedule, too, the override waives only the availability refusal: a cancelled or
// unknown booking and an unparsable time are reported as they are.
func TestMCP_skipAvailability_rescheduleWaivesOnlyTheAvailabilityRefusal(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "guest@example.com", false)

	if err := f.reschedule(f.ownerCtx, "does-not-exist", f.at(22, 0), true); err == nil || !strings.Contains(err.Error(), "booking not found") {
		t.Errorf("unknown booking: err = %v; want \"booking not found\"", err)
	}
	_, _, err := f.h.mcpRescheduleBooking(f.ownerCtx, nil, rescheduleBookingIn{BookingID: id, NewSlotStart: "tomorrow at ten", SkipAvailability: true})
	if err == nil {
		t.Error("unparsable new_slot_start was accepted under skip_availability")
	}

	if err := f.h.bookingSvc.CancelByID(context.Background(), id, "test"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := f.reschedule(f.ownerCtx, id, f.at(22, 0), true); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Errorf("cancelled booking: err = %v; want the cancelled refusal", err)
	}
	if got := f.startAt(t, id); !got.Equal(f.at(10, 0)) {
		t.Errorf("cancelled booking moved to %s", got)
	}
	if got := f.overrideBy(t, id); got.Valid {
		t.Errorf("availability_override_by = %q; want NULL", got.String)
	}
}

// Round robin under a waived minimum notice (review of #305). The waived rule says
// nothing about hours, so the rotation must still prefer the host who is within theirs.
// The rotation is by priority with the member first, so over the unfiltered pool it
// would pick the member, who is outside their hours. The booking is still recorded as
// an override, because the notice was waived.
func TestMCP_skipAvailability_roundRobinKeepsHostFilterUnderWaivedNotice(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.makeRoundRobin(t)
	f.setBookingWindow(t, 48*60, 0)
	if _, err := f.db.Exec(`UPDATE event_types SET rr_strategy = 'priority' WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("set priority strategy: %v", err)
	}
	if _, err := f.db.Exec(`UPDATE event_type_hosts SET priority = -1 WHERE event_type_id = ? AND user_id = ?`, f.etID, f.memberID); err != nil {
		t.Fatalf("put the member first: %v", err)
	}

	// 10h ahead of the pinned clock with 48h required, inside the owner's hours.
	soon := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if _, err := f.create(f.adminCtx, soon, "soon@example.com", false); err == nil {
		t.Fatal("create_booking inside the minimum notice succeeded without skip_availability")
	}
	id := f.mustCreate(t, f.adminCtx, soon, "soon@example.com", true)
	if got := f.hostOf(t, id); got != f.ownerID {
		t.Errorf("host = %q; want the host within their hours %q, not the one outside", got, f.ownerID)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.adminID {
		t.Errorf("availability_override_by = %+v; want the acting admin's id %q (the notice was waived)", got, f.adminID)
	}

	// The in-hours host is now taken at that time: the fallback to the host outside
	// their hours still applies, and is recorded.
	second := f.mustCreate(t, f.adminCtx, soon, "second@example.com", true)
	if got := f.hostOf(t, second); got != f.memberID {
		t.Errorf("host of the second booking = %q; want the host outside their hours %q", got, f.memberID)
	}
	if got := f.overrideBy(t, second); !got.Valid || got.String != f.adminID {
		t.Errorf("availability_override_by on the fallback = %+v; want %q", got, f.adminID)
	}
}

// A collective event type under the override keeps every host: the one outside their
// hours is booked along with the others, not filtered out of the booking.
func TestMCP_skipAvailability_collectiveKeepsEveryHost(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	f.makeRoundRobin(t)
	if _, err := f.db.Exec(`UPDATE event_types SET routing_mode = 'collective' WHERE id = ?`, f.etID); err != nil {
		t.Fatalf("set collective: %v", err)
	}
	if _, err := f.db.Exec(`UPDATE event_type_hosts SET role = 'required' WHERE event_type_id = ?`, f.etID); err != nil {
		t.Fatalf("set required hosts: %v", err)
	}
	// 10:00 is inside the owner's hours and outside the member's (who has none).
	if _, err := f.create(f.ownerCtx, f.at(10, 0), "group@example.com", false); err == nil {
		t.Fatal("collective booking with a host outside their hours succeeded without skip_availability")
	}
	id := f.mustCreate(t, f.ownerCtx, f.at(10, 0), "group@example.com", true)
	var n int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM booking_hosts WHERE booking_id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("count booking hosts: %v", err)
	}
	if n != 2 {
		t.Errorf("hosts on the collective override booking = %d; want both", n)
	}
	if got := f.overrideBy(t, id); !got.Valid || got.String != f.ownerID {
		t.Errorf("availability_override_by = %+v; want %q", got, f.ownerID)
	}
}

// "Not in the past" is a floor the override does not lift (review of #305): waiving the
// minimum notice does not make a start bookable that has already passed. The time is
// inside the host's hours, so the floor alone decides. The test clock is pinned to
// 2026-06-01T00:00Z.
func TestMCP_skipAvailability_createRefusesStartInPast(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	past := time.Date(2026, 5, 31, 10, 0, 0, 0, time.UTC)

	if _, err := f.create(f.ownerCtx, past, "past@example.com", true); !errors.Is(err, errStartInPast) {
		t.Errorf("create_booking in the past with skip_availability: err = %v; want errStartInPast", err)
	}
	// Without the flag it is the ordinary refusal, as before.
	if _, err := f.create(f.ownerCtx, past, "past@example.com", false); err == nil || errors.Is(err, errStartInPast) {
		t.Errorf("create_booking in the past without skip_availability: err = %v; want the ordinary refusal", err)
	}
	// One second ago is in the past as well; minimum notice 0 does not change that.
	if _, err := f.create(f.ownerCtx, time.Date(2026, 5, 31, 23, 59, 59, 0, time.UTC), "past@example.com", true); !errors.Is(err, errStartInPast) {
		t.Errorf("create_booking one second in the past: err = %v; want errStartInPast", err)
	}
	if n := f.bookingCount(t); n != 0 {
		t.Fatalf("bookings = %d; want 0", n)
	}
}

// The same floor on reschedule: a target in the past is refused with the flag, the
// booking stays where it was and its override record is untouched. The refusal is not
// the "resend with skip_availability" one, with or without the flag.
func TestMCP_skipAvailability_rescheduleRefusesTargetInPast(t *testing.T) {
	f := newSkipAvailabilityFixture(t)
	origin := f.at(22, 0)
	id := f.mustCreate(t, f.adminCtx, origin, "guest@example.com", true)
	past := time.Date(2026, 5, 31, 10, 0, 0, 0, time.UTC)

	for _, skip := range []bool{true, false} {
		err := f.reschedule(f.ownerCtx, id, past, skip)
		if !errors.Is(err, errStartInPast) {
			t.Errorf("reschedule_booking into the past (skip_availability=%v): err = %v; want errStartInPast", skip, err)
		}
		if got := f.startAt(t, id); !got.Equal(origin) {
			t.Fatalf("booking moved to %s by a refused request (skip_availability=%v)", got, skip)
		}
		if got := f.overrideBy(t, id); !got.Valid || got.String != f.adminID {
			t.Errorf("availability_override_by after the refused move = %+v; want it untouched (%q)", got, f.adminID)
		}
	}
}
