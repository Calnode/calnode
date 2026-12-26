package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/calnode/calnode/internal/booking"
	"github.com/calnode/calnode/internal/i18n"
	"github.com/calnode/calnode/internal/mailer"
)

// emailAnswer is what the booker's pages read before they say that an email was sent.
type emailAnswer struct {
	ID                string `json:"id"`
	WillEmailAttendee *bool  `json:"will_email_attendee"`
}

func (f *inviteFixture) answer(t *testing.T, fn http.HandlerFunc, token, body string, code int) emailAnswer {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.SetPathValue("token", token)
	rec := httptest.NewRecorder()
	fn(rec, req)
	var a emailAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); rec.Code != code || err != nil {
		t.Fatalf("got %d (%v): %s; want %d", rec.Code, err, rec.Body, code)
	}
	return a
}

func (f *inviteFixture) setPrefs(t *testing.T, set string) {
	t.Helper()
	if _, err := f.h.db.Exec(`UPDATE users SET ` + set); err != nil {
		t.Fatal(err)
	}
}

func (f *inviteFixture) managePage(t *testing.T, bookingID, locale string) (token, page string) {
	t.Helper()
	token, err := f.h.bookingSvc.IssueManageToken(context.Background(), bookingID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/manage/"+token+"?lang="+locale, nil)
	req.SetPathValue("token", token)
	rec := httptest.NewRecorder()
	f.h.ManagePage(rec, req)
	return token, html.UnescapeString(rec.Body.String())
}

// The answers to booking, and to moving and cancelling by link, say whether the booker gets
// an email. Without email set up, or with that kind turned off by the host, none is sent.
func TestWillEmailAttendee(t *testing.T) {
	for _, tc := range []struct {
		name, prefs string
		noMailer    bool
		want        bool
	}{
		{name: "emails on", prefs: "notify_reminder = 1", want: true},
		{name: "turned off by the host", prefs: "notify_confirmation = 0, notify_reschedule = 0, notify_cancellation = 0"},
		{name: "email not set up", prefs: "notify_reminder = 1", noMailer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInviteFixture(t, false)
			f.setPrefs(t, tc.prefs)
			if tc.noMailer {
				f.h.SetMailer(&mailer.Noop{}, "https://book.team.example")
			}
			if rec := f.createEventType(t, "intro", booking.InviteByCalendar); rec.Code != http.StatusCreated {
				t.Fatalf("create event type: %d %s", rec.Code, rec.Body)
			}
			start := time.Now().UTC().Add(72 * time.Hour).Truncate(24 * time.Hour).Add(10 * time.Hour)
			check := func(what string, a emailAnswer) {
				t.Helper()
				if a.WillEmailAttendee == nil || *a.WillEmailAttendee != tc.want {
					got, _ := json.Marshal(a.WillEmailAttendee)
					t.Errorf("%s: will_email_attendee = %s; want %v", what, got, tc.want)
				}
			}
			made := f.answer(t, f.h.CreateBooking, "", fmt.Sprintf(
				`{"event_type_slug":"intro","start_at":%q,"name":"Guest","email":%q,"timezone":"UTC"}`,
				start.Format(time.RFC3339), inviteBookerEmail), http.StatusCreated)
			check("booking", made)
			tok, _ := f.managePage(t, made.ID, "en")
			check("moving", f.answer(t, f.h.RescheduleByToken, tok,
				fmt.Sprintf(`{"start_at":%q}`, start.Add(2*time.Hour).Format(time.RFC3339)), http.StatusOK))
			// Moving replaces the link in the background, so this cancels another booking.
			other := f.answer(t, f.h.CreateBooking, "", fmt.Sprintf(
				`{"event_type_slug":"intro","start_at":%q,"name":"Guest","email":%q,"timezone":"UTC"}`,
				start.Add(4*time.Hour).Format(time.RFC3339), inviteBookerEmail), http.StatusCreated)
			tok, _ = f.managePage(t, other.ID, "en")
			check("cancelling", f.answer(t, f.h.CancelByToken, tok, `{}`, http.StatusOK))

			// The chat assistant writes its own confirmation, from the tool result.
			result, chat := f.h.runAssistantTool(context.Background(), "intro", "UTC", "en", "book", fmt.Sprintf(
				`{"slot_start":%q,"name":"Guest","email":%q}`, start.Add(6*time.Hour).Format(time.RFC3339), inviteBookerEmail))
			if chat == nil {
				t.Fatalf("booking by the assistant: %s", result)
			}
			check("booking by the assistant", emailAnswer{WillEmailAttendee: &chat.WillEmailAttendee})
			if want := fmt.Sprintf("will_email_attendee=%v", tc.want); !strings.Contains(result, want) {
				t.Errorf("the assistant is told %q; want %s in it", result, want)
			}
			if prompt, ok := f.h.assistantSystemPrompt(context.Background(), "intro", "UTC", "en"); !ok || !strings.Contains(prompt, "will_email_attendee=true") {
				t.Error("the assistant's rules do not say when it may announce an email")
			}
		})
	}
}

// The question before cancelling promises an email to the booker and to the host in one
// sentence. With either one off it is only the notice's own first sentence, in every language.
func TestManagePage_cancelQuestionPromisesOnlyEmailsThatAreSent(t *testing.T) {
	f := newInviteFixture(t, true)
	b, _ := f.modeBooking(t, booking.InviteByCalendar)
	for _, l := range i18n.SupportedLocales() {
		loc := i18n.Get(l.Code)
		full, first := loc.T("cancel_booking_notice"), loc.T("cancel_booking_notice_no_email")
		if rest, ok := strings.CutPrefix(full, first+" "); !ok || rest == "" || strings.Count(first, ".") != 1 {
			t.Errorf("%s: %q is not the first sentence of %q", l.Code, first, full)
		}
		for _, on := range [][2]int{{1, 1}, {0, 1}, {1, 0}} {
			f.setPrefs(t, fmt.Sprintf("notify_cancellation = %d, notify_host_cancel = %d", on[0], on[1]))
			_, page := f.managePage(t, b.ID, l.Code)
			// As drawn: the page also carries the whole catalogue for its script.
			want, other := ">"+first+"<", ">"+full+"<"
			if on == [2]int{1, 1} {
				want, other = other, want
			}
			if !strings.Contains(page, want) || strings.Contains(page, other) {
				t.Errorf("%s, emails to booker and host %v: the page does not ask with %q", l.Code, on, want)
			}
		}
	}
}

// The promise must match what the cancellation sends.
func TestCancelByLink_emailsMatchTheQuestion(t *testing.T) {
	for _, on := range [][2]int{{1, 1}, {0, 1}, {1, 0}, {0, 0}} {
		f := newInviteFixture(t, true)
		b, _ := f.modeBooking(t, booking.InviteByCalendar)
		f.waitFor(t, inviteHostEmail, 1)
		f.mail.mu.Lock()
		f.mail.msgs = nil
		f.mail.mu.Unlock()
		f.setPrefs(t, fmt.Sprintf("notify_cancellation = %d, notify_host_cancel = %d", on[0], on[1]))
		_, page := f.managePage(t, b.ID, "en")
		promised := strings.Contains(page, ">"+i18n.Get("en").T("cancel_booking_notice")+"<")
		if err := f.h.bookingSvc.CancelByID(context.Background(), b.ID, ""); err != nil {
			t.Fatal(err)
		}
		f.h.cancelSideEffects(*b)
		if both := f.mail.find(inviteBookerEmail) != nil && f.mail.find(inviteHostEmail) != nil; promised != both {
			t.Errorf("emails to booker and host %v: promised to both: %v, sent to both: %v", on, promised, both)
		}
	}
}

// The booker returns from the payment to a page that has no booking answer to read.
func TestBookingCheckout_successURLSaysWhenNoEmailFollows(t *testing.T) {
	f := newInviteFixture(t, true)
	p := &captureCheckout{}
	f.h.SetPaymentProvider(p)
	if rec := f.createEventType(t, "paid", booking.InviteByCalendar); rec.Code != http.StatusCreated {
		t.Fatalf("create event type: %d %s", rec.Code, rec.Body)
	}
	if _, err := f.h.db.Exec(`UPDATE event_types SET price_cents = 2500, currency = 'eur'`); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(24 * time.Hour).Add(10 * time.Hour)
	for i, on := range []int{1, 0} {
		f.setPrefs(t, fmt.Sprintf("notify_confirmation = %d", on))
		f.answer(t, f.h.CreateBooking, "", fmt.Sprintf(
			`{"event_type_slug":"paid","start_at":%q,"name":"Guest","email":%q,"timezone":"UTC"}`,
			start.Add(time.Duration(i)*time.Hour).Format(time.RFC3339), inviteBookerEmail), http.StatusOK)
		if got := strings.Contains(p.req.SuccessURL, "&emailed=0&"); got != (on == 0) {
			t.Errorf("confirmation emails %d: success URL is %q", on, p.req.SuccessURL)
		}
	}
}

// The pages leave the sentence out when the answer denies it.
func TestPages_readWillEmailAttendee(t *testing.T) {
	f := newInviteFixture(t, true)
	b, _ := f.modeBooking(t, booking.InviteByCalendar)
	_, manage := f.managePage(t, b.ID, "en")
	req := httptest.NewRequest(http.MethodGet, "/book/intro", nil)
	req.SetPathValue("slug", "intro")
	book, embed := httptest.NewRecorder(), httptest.NewRecorder()
	f.h.BookPage(book, req)
	f.h.EmbedJS(embed, httptest.NewRequest(http.MethodGet, "/embed.js", nil))
	for _, c := range []struct {
		page, body, want string
		n                int
	}{
		{"manage", manage, "showEmailSent(await r.json().catch(() => null));", 2},
		{"manage", manage, `<span class="email-sent">A confirmation email has been sent to you.</span>`, 2},
		{"book", book.Body.String(), "!!booked && booked.will_email_attendee === false", 1},
		{"book", book.Body.String(), "finalize(b.id, b);", 1},
		{"book", book.Body.String(), "params.get('emailed') === '0' ? 'booking_confirmed' : 'payment_confirmed_sub'", 1},
		{"embed", embed.Body.String(), "res.data.will_email_attendee === false", 1},
		{"embed", embed.Body.String(), "booking.will_email_attendee !== false", 1},
		{"embed", embed.Body.String(), "this.state.emailed ? [el('p'", 1},
	} {
		if n := strings.Count(c.body, c.want); n != c.n {
			t.Errorf("%s has %q %d times; want %d", c.page, c.want, n, c.n)
		}
	}
}
