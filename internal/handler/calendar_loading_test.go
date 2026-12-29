package handler

import (
	"bytes"
	"strings"
	"testing"

	"github.com/calnode/calnode/internal/i18n"
)

// TestCalendarLoadingIndicatorOnBookAndManage pins the visible loading state on the
// two server-rendered calendars. The day grid starts empty, and without a loading
// line the visitor sees a blank calendar until /slots returns.
func TestCalendarLoadingIndicatorOnBookAndManage(t *testing.T) {
	var bookBuf, manageBuf bytes.Buffer
	if err := bookTmpl.Execute(&bookBuf, bookPageData{T: i18n.Default().T}); err != nil {
		t.Fatalf("book render: %v", err)
	}
	if err := manageTmpl.Execute(&manageBuf, managePageData{T: i18n.Default().T}); err != nil {
		t.Fatalf("manage render: %v", err)
	}

	for name, src := range map[string]string{
		"book.html":   bookBuf.String(),
		"manage.html": manageBuf.String(),
		"embed.js":    string(embedJS),
	} {
		for _, want := range []string{`cal-loading`, `loading`} {
			if !strings.Contains(src, want) {
				t.Errorf("%s missing %q: the calendar needs a loading indicator while /slots is in flight", name, want)
			}
		}
	}

	en := i18n.Default()
	if en.T("loading") == "loading" {
		t.Fatal(`locale key "loading" is missing from en.json`)
	}
}

// TestCalendarDoesNotPaintDaysAvailableBeforeSlotsLoad guards the flash where
// book.html and manage.html treated every in-window day as available, then redrew
// once /slots returned.
func TestCalendarDoesNotPaintDaysAvailableBeforeSlotsLoad(t *testing.T) {
	optimistic := "!availabilityLoaded || availableDates.has"
	for name, src := range map[string]string{
		"book.html":   bookTmplSrc,
		"manage.html": manageTmplSrc,
	} {
		if strings.Contains(src, optimistic) {
			t.Errorf("%s still paints days available before availability loads", name)
		}
		if !strings.Contains(src, "BookingLogic.dayIsAvailable") {
			t.Errorf("%s should decide day availability through BookingLogic.dayIsAvailable", name)
		}
	}
}
