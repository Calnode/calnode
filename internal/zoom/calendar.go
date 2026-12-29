package zoom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/calnode/calnode/internal/calendar"
	"github.com/calnode/calnode/internal/connstore"
	"github.com/calnode/calnode/internal/slots"
	"github.com/calnode/calnode/internal/uid"
)

// CalendarProvider is Zoom Calendar's name in calendar_connections.
const CalendarProvider = "zoom"

// ErrNoCalendarAccess means Zoom accepted the sign-in but not a calendar request, so the
// OAuth app lacks the calendar scopes or the account has no Zoom Calendar.
var ErrNoCalendarAccess = errors.New("zoom: no access to Zoom Calendar")

// statusError is an answer of the Calendar API that is not a success.
type statusError struct {
	method, body string
	status       int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("zoom: calendar %s status %d: %s", e.method, e.status, e.body)
}

// noAccess tells a refusal from a Zoom that is busy or down. Any 4xx counts, because Zoom
// reports a missing scope as 400 as well as 401.
func (e *statusError) noAccess() bool {
	return e.status >= 400 && e.status < 500 &&
		e.status != http.StatusRequestTimeout && e.status != http.StatusTooManyRequests
}

var _ calendar.Provider = (*Calendar)(nil)

// Calendar implements calendar.Provider for Zoom Calendar.
//
// It has no tokens of its own. Zoom keeps one valid token pair per user and app, so a second
// authorization would silently kill the one that mints meeting links. Both therefore use the
// row in zoom_connections, and the calendar_connections row only records the account and its
// flags. It follows that a user has at most one Zoom Calendar account.
type Calendar struct{ *Client }

// NewCalendar returns the calendar provider that shares c's app and tokens.
func NewCalendar(c *Client) *Calendar { return &Calendar{Client: c} }

func (c *Calendar) Name() string { return CalendarProvider }

// InvitesGuests is true: events are written with sendUpdates=all, as for Google.
func (c *Calendar) InvitesGuests() bool { return true }

// Exchange stores the tokens and records the account's primary calendar as connected.
func (c *Calendar) Exchange(ctx context.Context, userID, code, _ string) error {
	if err := c.Client.Exchange(ctx, userID, code); err != nil {
		return err
	}
	cals, err := c.ListCalendars(ctx, userID, "")
	var refused *statusError
	if errors.As(err, &refused) && refused.noAccess() {
		return fmt.Errorf("%w: %w", ErrNoCalendarAccess, err)
	}
	if err != nil {
		return err
	}
	for _, cal := range cals {
		if cal.Primary {
			return c.saveConnection(ctx, userID, cal.ID)
		}
	}
	return fmt.Errorf("%w: the account has no primary calendar", ErrNoCalendarAccess)
}

// saveConnection records account (the primary calendar's id, an email address) as the user's
// Zoom Calendar, replacing another Zoom account whose tokens were just overwritten.
func (c *Calendar) saveConnection(ctx context.Context, userID, account string) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("zoom: save calendar: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	for _, table := range []string{"calendar_connections", "connection_calendars"} {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE user_id = ? AND provider = 'zoom' AND account_email != ?`, // #nosec G202 -- table is one of the two constants above
			userID, account); err != nil {
			return fmt.Errorf("zoom: drop previous calendar: %w", err)
		}
	}
	check, dest, _, err := connstore.ResolveFlags(ctx, tx, userID, CalendarProvider, account)
	if err != nil {
		return fmt.Errorf("zoom: save calendar: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM calendar_connections WHERE user_id = ? AND provider = 'zoom'`, userID); err != nil {
		return fmt.Errorf("zoom: save calendar: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO calendar_connections
		    (id, user_id, provider, account_email, access_token_enc, calendar_id, check_conflicts, is_destination, created_at)
		VALUES (?, ?, 'zoom', ?, '', ?, ?, ?, ?)`,
		uid.New(), userID, account, account, check, dest, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("zoom: save calendar: %w", err)
	}
	return tx.Commit()
}

// connection returns the user's Zoom Calendar account and its two flags; account is ""
// when there is none.
func (c *Calendar) connection(ctx context.Context, userID string) (account string, check, dest bool, err error) {
	conns, err := calendar.NewService(c.db).Connections(ctx, userID)
	if err != nil {
		return "", false, false, fmt.Errorf("zoom: load calendar connection: %w", err)
	}
	for _, cn := range conns {
		if cn.Provider == CalendarProvider {
			return cn.AccountEmail, cn.CheckConflicts, cn.IsDestination, nil
		}
	}
	return "", false, false, nil
}

// Connected reports whether userID has connected Zoom Calendar, which is more than having
// connected Zoom for meeting links.
func (c *Calendar) Connected(ctx context.Context, userID string) (bool, error) {
	account, _, _, err := c.connection(ctx, userID)
	return account != "", err
}

// Disconnect forgets the calendar and keeps the tokens, which still mint meeting links.
func (c *Calendar) Disconnect(ctx context.Context, userID string) error {
	_, err := c.db.ExecContext(ctx,
		`DELETE FROM calendar_connections WHERE user_id = ? AND provider = 'zoom'`, userID)
	return err
}

func (c *Calendar) HasDestination(ctx context.Context, userID string) (bool, error) {
	_, _, dest, err := c.connection(ctx, userID)
	return dest, err
}

// call sends one Calendar API request and decodes the answer into out, if any. Statuses in
// ok count as success next to 2xx.
func (c *Calendar) call(ctx context.Context, userID, method, path string, in, out any, ok ...int) error {
	hc, err := c.authedClient(ctx, userID)
	if err != nil {
		return err
	}
	if hc == nil {
		// Never "nothing to do": the caller would read it as a free calendar.
		return fmt.Errorf("zoom: user %s has a calendar but no Zoom connection", userID)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase+"/calendars"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("zoom: calendar call: %w", err)
	}
	defer resp.Body.Close()
	for _, status := range ok {
		if resp.StatusCode == status {
			return nil
		}
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 600))
		return &statusError{method: method, status: resp.StatusCode, body: string(bytes.TrimSpace(b))}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("zoom: calendar decode: %w", err)
	}
	return nil
}

// ListCalendars returns every calendar in the user's list. accountEmail is unused: there is
// one Zoom account per user.
func (c *Calendar) ListCalendars(ctx context.Context, userID, _ string) ([]calendar.CalendarInfo, error) {
	var out []calendar.CalendarInfo
	for page := ""; ; {
		var list struct {
			Items []struct {
				ID         string `json:"id"`
				Summary    string `json:"summary"`
				Primary    bool   `json:"primary"`
				AccessRole string `json:"accessRole"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		path := "/users/me/calendarList"
		if page != "" {
			path += "?pageToken=" + url.QueryEscape(page)
		}
		if err := c.call(ctx, userID, http.MethodGet, path, nil, &list); err != nil {
			return nil, err
		}
		for _, it := range list.Items {
			name := it.Summary
			if name == "" {
				name = it.ID
			}
			out = append(out, calendar.CalendarInfo{ID: it.ID, Name: name, Primary: it.Primary,
				Writable: it.AccessRole == "owner" || it.AccessRole == "writer"})
		}
		if list.NextPageToken == "" || list.NextPageToken == page {
			return out, nil
		}
		page = list.NextPageToken
	}
}

func (c *Calendar) FreeBusy(ctx context.Context, userID string, from, to time.Time) ([]slots.Interval, error) {
	account, check, _, err := c.connection(ctx, userID)
	if err != nil || !check {
		return nil, err
	}
	ids, err := calendar.ConflictCalendarIDs(ctx, c.db, CalendarProvider, userID, account, account)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	items := make([]map[string]string, len(ids))
	for i, id := range ids {
		items[i] = map[string]string{"id": id}
	}
	// Unlike Google's otherwise identical API, the answer is a list rather than a map.
	var answer struct {
		Calendars []struct {
			ID     string            `json:"id"`
			Errors []json.RawMessage `json:"errors"`
			Busy   []struct {
				Start time.Time `json:"start"`
				End   time.Time `json:"end"`
			} `json:"busy"`
		} `json:"calendars"`
	}
	if err := c.call(ctx, userID, http.MethodPost, "/freeBusy", map[string]any{
		"timeMin": from.UTC().Format(time.RFC3339), "timeMax": to.UTC().Format(time.RFC3339),
		"timeZone": "UTC", "items": items,
	}, &answer); err != nil {
		return nil, err
	}
	var out []slots.Interval
	for _, id := range ids {
		found := false
		for _, cal := range answer.Calendars {
			if !strings.EqualFold(cal.ID, id) || len(cal.Errors) > 0 {
				continue
			}
			found = true
			for _, b := range cal.Busy {
				if b.Start.IsZero() || b.End.IsZero() {
					return nil, fmt.Errorf("zoom: invalid busy interval")
				}
				out = append(out, slots.Interval{Start: b.Start, End: b.End})
			}
		}
		if !found { // unknown is not free
			return nil, fmt.Errorf("zoom: calendar busy status unavailable")
		}
	}
	return out, nil
}

func eventTime(t time.Time) map[string]string {
	return map[string]string{"dateTime": t.UTC().Format(time.RFC3339), "timeZone": "UTC"}
}

func eventPath(calendarID, eventID string) string {
	return "/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID) + "?sendUpdates=all"
}

// CreateEvent writes to the user's destination calendar. It never returns a join URL: the
// Calendar API cannot create a meeting, and Zoom-located bookings get theirs from
// CreateMeeting.
func (c *Calendar) CreateEvent(ctx context.Context, userID string, p calendar.CreateEventParams) (eventID, joinURL, calendarID string, err error) {
	calendarID, err = c.destination(ctx, userID, "")
	if err != nil || calendarID == "" {
		return "", "", "", err
	}
	event := map[string]any{"summary": p.Summary, "start": eventTime(p.Start), "end": eventTime(p.End)}
	if p.Description != "" {
		event["description"] = p.Description
	}
	if p.Location != "" {
		event["location"] = p.Location
	}
	if p.OrganizerEmail != "" {
		event["attendees"] = []map[string]string{{"email": p.OrganizerEmail, "displayName": p.OrganizerName}}
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := c.call(ctx, userID, http.MethodPost,
		"/"+url.PathEscape(calendarID)+"/events?sendUpdates=all", event, &created); err != nil {
		return "", "", "", err
	}
	return created.ID, "", calendarID, nil
}

// destination returns calendarID, or the calendar bookings go to when that is empty. The
// result is "" when the user has no Zoom Calendar to write to.
func (c *Calendar) destination(ctx context.Context, userID, calendarID string) (string, error) {
	account, _, dest, err := c.connection(ctx, userID)
	if err != nil || account == "" {
		return "", err
	}
	if calendarID != "" || !dest {
		return calendarID, nil
	}
	if id, ok, err := connstore.DestinationCalendarID(ctx, c.db, userID, CalendarProvider, account); err != nil || ok {
		return id, err
	}
	return account, nil
}

func (c *Calendar) UpdateEvent(ctx context.Context, userID, calendarID, eventID string, start, end time.Time) error {
	calendarID, err := c.destination(ctx, userID, calendarID)
	if err != nil || calendarID == "" || eventID == "" {
		return err
	}
	return c.call(ctx, userID, http.MethodPatch, eventPath(calendarID, eventID),
		map[string]any{"start": eventTime(start), "end": eventTime(end)}, nil)
}

func (c *Calendar) CancelEvent(ctx context.Context, userID, calendarID, eventID string) error {
	calendarID, err := c.destination(ctx, userID, calendarID)
	if err != nil || calendarID == "" || eventID == "" {
		return err
	}
	return c.call(ctx, userID, http.MethodDelete, eventPath(calendarID, eventID), nil, nil,
		http.StatusNotFound, http.StatusGone) // already deleted
}
