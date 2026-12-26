package handler

import "context"

// willEmailAttendee reports whether the booker gets an email about a change to a booking of
// hostID, its primary host: email is set up and the host has not turned that kind off. The
// pages say that an email was sent only when this is true.
func (h *Handler) willEmailAttendee(ctx context.Context, bookingID, hostID string, kind func(hostPrefs) bool) bool {
	return h.isEmailEnabled() && kind(h.hostPrefsOrDefault(ctx, bookingID, hostID))
}

func confirmationPref(p hostPrefs) bool { return p.NotifyConfirmation }
func cancellationPref(p hostPrefs) bool { return p.NotifyCancellation }
func reschedulePref(p hostPrefs) bool   { return p.NotifyReschedule }

// cancelNoticePref is for the manage page's question, which promises an email to the booker
// and to the host in one sentence: it holds only when both are sent.
func cancelNoticePref(p hostPrefs) bool { return p.NotifyCancellation && p.NotifyHostCancel }
