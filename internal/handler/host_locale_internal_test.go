package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/booking"
)

// A German instance must send every host notification in German, not only the new-booking
// one: reschedule and reassignment build their host copy outside hostBookingData, and
// mailer.BookingData.HostLocale is the only thing that makes those emails follow the
// operator's language (nil keeps them English).
func germanInstance(t *testing.T, f *inviteFixture) {
	t.Helper()
	if _, err := f.h.db.Exec(`UPDATE server_settings SET fallback_locale = 'de' WHERE id = 1`); err != nil {
		t.Fatalf("set fallback locale: %v", err)
	}
}

func TestHostLocale_rescheduleEmailFollowsOperatorLocale(t *testing.T) {
	f := newInviteFixture(t, true)
	germanInstance(t, f)
	b, etID := f.modeBooking(t, booking.InviteByNone)

	newStart := b.StartAt.Add(24 * time.Hour)
	updated, err := f.h.bookingSvc.Reschedule(context.Background(), b.ID, newStart, newStart.Add(30*time.Minute), "")
	if err != nil {
		t.Fatalf("reschedule: %v", err)
	}
	f.h.rescheduleSideEffects(*updated, etID, b.StartAt, b.EndAt)

	// Message 1 to the host is the new-booking notification, message 2 the reschedule.
	msg := f.waitFor(t, inviteHostEmail, 2)
	if !strings.HasPrefix(msg.Subject, "Termin verschoben:") {
		t.Errorf("host reschedule subject = %q; want the German %q", msg.Subject, "Termin verschoben: …")
	}
}

func TestHostLocale_reassignEmailFollowsOperatorLocale(t *testing.T) {
	f := newInviteFixture(t, true)
	germanInstance(t, f)
	b, _ := f.modeBooking(t, booking.InviteByNone)

	const newHostEmail = "colleague@host.example"
	if _, err := f.h.db.Exec(`INSERT INTO users (id, email, name, iana_timezone, is_admin, created_at)
		VALUES ('host-2', ?, 'Colleague', 'UTC', 0, '2026-01-01T00:00:00Z')`, newHostEmail); err != nil {
		t.Fatalf("seed second host: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/bookings/"+b.ID+"/reassign", strings.NewReader(`{"host_id":"host-2"}`))
	req.SetPathValue("id", b.ID)
	req.Header.Set("X-API-Key", f.apiKey)
	rec := httptest.NewRecorder()
	f.h.RequireAuth(f.h.ReassignBooking)(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reassign: %d — %s", rec.Code, rec.Body.String())
	}

	msg := f.waitFor(t, newHostEmail, 1)
	if !strings.HasPrefix(msg.Subject, "Neue Buchung:") {
		t.Errorf("new host's confirmation subject = %q; want the German %q", msg.Subject, "Neue Buchung: …")
	}
}
