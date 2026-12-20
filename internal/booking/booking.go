package booking

import (
	"errors"
	"time"
)

var (
	ErrDoubleBooked        = errors.New("booking: time slot is no longer available")
	ErrNotFound            = errors.New("booking: not found")
	ErrAlreadyCancelled    = errors.New("booking: already cancelled")
	ErrTokenNotFound       = errors.New("booking: manage token not found or expired")
	ErrBookingLimitReached = errors.New("booking: active booking limit reached for this invitee")
	ErrEmailThrottled      = errors.New("booking: too many bookings from this email address")
	// ErrHostAlreadyAssigned: a reassign targeted a host who already attends the booking
	// (e.g. a collective's co-host). Moving the primary seat onto them would collapse two
	// seats into one, which booking_hosts' UNIQUE(booking_id, user_id) rightly refuses.
	ErrHostAlreadyAssigned = errors.New("booking: host already attends this booking")
)

// Who sends a booking's calendar invite to the booker (event_types/bookings.invite_delivery,
// migrations 00068 and 00071).
const (
	// InviteByCalendar: the booker is a guest on each host's calendar event, and the host's
	// provider (Google, Microsoft) emails the invite from the host's own account.
	InviteByCalendar = "calendar"
	// InviteByCalnode: the hosts' events are created without guests, and Calnode sends the
	// invite itself, organized by the instance's sender identity instead of any one host.
	InviteByCalnode = "calnode"
	// InviteByNone: the hosts' events are created without guests, as for InviteByCalnode,
	// but Calnode attaches no invite either. For integrations that deliver the invite
	// themselves; with Calnode's own email set up, the booker's emails still go out.
	InviteByNone = "none"
)

// Booking is a confirmed or cancelled appointment.
type Booking struct {
	ID                 string
	EventTypeID        string
	HostID             string
	StartAt            time.Time
	EndAt              time.Time
	Status             string
	CancellationReason string
	LocationValue      string
	LocationType       string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	PaymentStatus      string // none | pending | paid | refunded | refunding (refund claimed, Stripe call in flight)
	AmountPaidCents    int
	AmountPaidCurrency string
	// ConfirmFailed reports whether the initial confirmation email failed (after
	// retry). Operator-visible via the booking JSON; see migration 00064.
	ConfirmFailed bool
	// InviteDelivery is who sent this booking's invite (InviteByCalendar/InviteByCalnode/
	// InviteByNone), fixed at creation; reschedule, cancel and reassign follow it.
	InviteDelivery string
	// AvailabilityOverrideBy is the id of the owner or admin who placed this booking at
	// a time outside normal availability (migration 00080); empty when it sits in a
	// normally bookable slot. Internal audit data, not part of any API response.
	AvailabilityOverrideBy string
}

// Attendee is a participant in a booking (the person who made the booking).
type Attendee struct {
	Name         string
	Email        string
	IANATimezone string
	// Locale is the attendee's resolved page locale at booking time (e.g. "es"), captured
	// once and stored — see internal/db/migrations/00051_booking_attendee_locale.sql for why
	// this can't be reconstructed later. Empty defaults to English at the DB layer.
	Locale string
}

// Answer is a booker's response to a custom event-type question.
type Answer struct {
	QuestionID string
	Value      string
	// RawValue is what the attendee typed when Value is a normalised form of it (a phone
	// question's E.164 number, #260); empty otherwise, and stored as NULL.
	RawValue string
}

// CreateParams is the input to Service.Create.
type CreateParams struct {
	EventTypeID string
	// HostIDs are the candidate hosts. For RoutingMode "round_robin" Create picks
	// ONE free candidate (least-loaded for this event type; the slice order breaks
	// ties). For any other mode every candidate must be free and host_id is set to
	// the first. For Phase A there is a single candidate for fixed.
	HostIDs     []string
	RoutingMode string
	// RequiredHosts always attend and must all be free, in ADDITION to the normal
	// host selection. Used for round_robin "fixed hosts" — a host who joins every
	// booking alongside the rotation pick. (For fixed/collective the attending
	// hosts come through HostIDs, so RequiredHosts is left empty there.)
	RequiredHosts []string
	// RRStrategy chooses the rotation pick for RoutingMode "round_robin":
	// "even" (least-loaded; default), "priority" (lowest-priority-number free host),
	// or "soonest" (falls back to even at assignment time — the slot is already fixed).
	RRStrategy string
	// OptionalHosts attend only if free at booking time; they never block the
	// booking (Group/collective "optional" hosts). Busy ones are simply omitted.
	OptionalHosts []string
	StartAt       time.Time
	EndAt         time.Time
	LocationValue string
	LocationType  string
	Organizer     Attendee
	Answers       []Answer
	// MaxActivePerInvitee caps how many active (upcoming, non-cancelled) bookings
	// the organizer's email may already hold for this event type. 0 = unlimited.
	MaxActivePerInvitee int
	// MaxBookingsPerHour caps how many bookings the organizer's email may create
	// workspace-wide in the trailing hour (cancelled bookings count, so
	// book/cancel/rebook churn is bounded). 0 = unlimited. Checked inside the
	// creation transaction, next to the active cap, so concurrent submissions
	// can't both slip past a read-then-write check.
	MaxBookingsPerHour int
	// InviteDelivery records who sends the booker's calendar invite for this booking:
	// InviteByCalendar (the hosts' connected calendars; the default when empty) or
	// InviteByCalnode (Calnode's own .ics, with the hosts' events created guestless) or
	// InviteByNone (guestless host events and no .ics; the integration sends the invite).
	// Stored on the booking so its reschedule and cancel follow the mode it was created
	// with, not whatever the event type is set to by then.
	InviteDelivery string
	// AvailabilityOverrideBy is the id of the owner or admin who is placing this booking
	// outside normal availability, recorded in the same INSERT as the booking. Empty
	// (the default, and what every public path passes) records nothing. It never
	// relaxes the overlap checks in Create.
	AvailabilityOverrideBy string
	// Metadata is the booking's integration data as EncodeMetadata returned it, written
	// in the same INSERT as the booking (migration 00082). Empty stores NULL. Only the
	// REST create path sets it; it reaches webhooks that select it and nothing else.
	Metadata string
}
