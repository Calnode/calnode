package mailer

import (
	"context"
	"errors"
	"log/slog"
)

// Fallback sends through Primary and, when that fails, through Backup. It only exists when
// the admin switched it on, and every use of Backup is logged with the reason.
//
// shortcut: a service that accepted the message but did not answer in time makes Backup send
// it again. A duplicate beats a lost booking email; an idempotency key per service would
// avoid it.
type Fallback struct{ Primary, Backup Mailer }

func (f *Fallback) Send(ctx context.Context, msg Message) error {
	err := f.Primary.Send(ctx, msg)
	if err == nil || errors.Is(err, ErrInvalidRecipient) || errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	slog.WarnContext(ctx, "mailer: email service failed, sending over the SMTP fallback", "error", err)
	// Primary may have used up the caller's deadline. SMTP then applies its own.
	if backupErr := f.Backup.Send(context.WithoutCancel(ctx), msg); backupErr != nil {
		return errors.Join(err, backupErr)
	}
	return nil
}

// Routes returns the mailers m can deliver through, so that each can be tested on its own:
// a working Backup would otherwise hide a broken Primary.
func Routes(m Mailer) []Mailer {
	if l, ok := m.(*Live); ok {
		l.mu.RLock()
		m = l.current
		l.mu.RUnlock()
	}
	if f, ok := m.(*Fallback); ok {
		return []Mailer{f.Primary, f.Backup}
	}
	return []Mailer{m}
}
