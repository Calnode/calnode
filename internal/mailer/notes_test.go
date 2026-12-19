package mailer

import (
	"testing"

	"github.com/calnode/calnode/internal/i18n"
)

func TestNote(t *testing.T) {
	de, en := i18n.Get("de"), i18n.Default()
	for note, key := range defaultNoteKeys {
		if got := (BookingData{CustomNote: note, Locale: en}).Note(); got != note {
			t.Errorf("en %s = %q; want the stored default unchanged", key, got)
		}
		if got := (BookingData{CustomNote: note, Locale: de}).Note(); got == note || got == key || got == "" {
			t.Errorf("de %s = %q; want a translation", key, got)
		}
	}
	const own = "Bring your plans."
	if got := (BookingData{CustomNote: own, Locale: de}).Note(); got != own {
		t.Errorf("own note = %q; want %q", got, own)
	}
}
