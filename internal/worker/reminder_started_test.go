package worker_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/worker"
)

// A reminder job can run late: the server was down, or the mail server was and the job retried.
// Once the meeting has started it must end without an email and without booking.reminder.
//
// The same goes for a booking that is not paid yet. An earlier version queued reminders when such
// a booking was moved.
func TestWorker_noReminderAfterTheMeetingStartedOrBeforeThePayment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		start   time.Duration
		payment string
		want    int
	}{
		{"starts in ten minutes", 10 * time.Minute, "none", 1},
		{"started a minute ago", -time.Minute, "none", 0},
		{"over since yesterday", -24 * time.Hour, "none", 0},
		{"paid", 10 * time.Minute, "paid", 1},
		{"not paid yet", 10 * time.Minute, "pending", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, svc := setup(t)
			ctx := context.Background()
			now := time.Now().UTC()
			start := now.Add(tc.start)
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO event_types (id, user_id, slug, name, duration_minutes) VALUES ('et-1','host-01','late','Late',30)`, nil},
				{`INSERT INTO bookings (id, event_type_id, host_id, start_at, end_at, status, payment_status) VALUES ('bk-1','et-1','host-01',?,?,'confirmed',?)`,
					[]any{start.Format(time.RFC3339), start.Add(30 * time.Minute).Format(time.RFC3339), tc.payment}},
				{`INSERT INTO booking_attendees (id, booking_id, name, email, iana_timezone, is_organizer)
				  VALUES ('att-1','bk-1','Alice','alice@example.com','UTC',1)`, nil},
				{`INSERT INTO webhooks (id, user_id, url, events, secret_enc, is_active)
				  VALUES ('wh-1','host-01','https://hooks.example.com','["booking.reminder"]','x',1)`, nil},
				{`INSERT INTO jobs (id, type, payload, run_at, status, attempts, max_attempts)
				  VALUES ('job-1','reminder.send','{"booking_id":"bk-1","hours_before":24}',?,'pending',0,3)`,
					[]any{now.Add(-time.Second).Format(time.RFC3339)}},
			} {
				if _, err := database.ExecContext(ctx, q.sql, q.args...); err != nil {
					t.Fatalf("seed: %v\n%s", err, q.sql)
				}
			}

			m := &captureMailer{}
			worker.New(database, svc, slog.Default(), worker.WithMailer(m)).Poll(ctx)

			if len(m.sent) != tc.want {
				t.Errorf("reminder emails = %d, want %d", len(m.sent), tc.want)
			}
			var hooks int
			if err := database.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE event = 'booking.reminder'`).Scan(&hooks); err != nil {
				t.Fatal(err)
			}
			if hooks != tc.want {
				t.Errorf("booking.reminder webhooks = %d, want %d", hooks, tc.want)
			}
			var status string
			if err := database.QueryRow(`SELECT status FROM jobs WHERE id = 'job-1'`).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status != "done" {
				t.Errorf("reminder job is %q, want done", status)
			}
		})
	}
}
