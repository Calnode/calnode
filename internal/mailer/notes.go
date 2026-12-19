package mailer

// The notes every new event type starts with. A host who leaves one as it is gets it
// sent in the reader's language; a note of their own goes out exactly as written.
const (
	DefaultNoteConfirmation = "Looking forward to our meeting! Feel free to reply if you have any questions beforehand."
	DefaultNoteCancellation = "Apologies for the cancellation. You're welcome to rebook at any time."
	DefaultNoteReschedule   = "Apologies for the change — looking forward to connecting at the new time!"
	DefaultNoteReminder     = "Please reach out if you need to make any last-minute changes."
)

var defaultNoteKeys = map[string]string{
	DefaultNoteConfirmation: "email_note_confirmation",
	DefaultNoteCancellation: "email_note_cancellation",
	DefaultNoteReschedule:   "email_note_reschedule",
	DefaultNoteReminder:     "email_note_reminder",
}

// Note is CustomNote as it should appear in an email.
func (d BookingData) Note() string {
	if key, ok := defaultNoteKeys[d.CustomNote]; ok {
		return d.T(key)
	}
	return d.CustomNote
}
