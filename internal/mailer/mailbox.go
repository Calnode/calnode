package mailer

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
)

// Mailbox is an IMAP inbox that RSVP replies arrive in, for when no email service can hand
// them over: with SMTP, which only sends, or a service that cannot receive.
type Mailbox struct {
	Host string // "imap.example.com", or with a port; always implicit TLS (993)
	User string
	Pass string
}

// recipientHeaders name who a message was delivered to; the last three are added by the
// receiving server, for messages whose To does not show it.
var recipientHeaders = []string{"To", "Cc", "Delivered-To", "X-Original-To", "Envelope-To"}

// mailboxRetry is how long a message that cannot be handled right now is tried again before
// it is skipped, so that one message never blocks the ones behind it for good.
const mailboxRetry = 24 * time.Hour

// mailboxTLS is a var so tests can trust their own server.
var mailboxTLS *tls.Config

// Opened reports whether cursor came from this mailbox, so whether it was ever read.
func (m Mailbox) Opened(cursor string) bool {
	return m.Host != "" && strings.HasPrefix(cursor, m.cursorKey())
}

func (m Mailbox) cursorKey() string { return m.Host + " " + m.User + " " }

// Poll passes every message that arrived since cursor and is addressed to a wanted recipient
// to handle, and returns the new cursor, which is also valid next to an error. A mailbox
// read for the first time starts at its end. The inbox is opened read-only: other mail in it
// is not downloaded beyond its recipients, and nothing is marked as read.
func (m Mailbox) Poll(ctx context.Context, cursor string, wanted func(recipients []string) bool, handle func(ReceivedEmail) error) (string, error) {
	addr := m.Host
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "993")
	}
	c, err := client.DialWithDialerTLS(&net.Dialer{Timeout: 10 * time.Second}, addr, mailboxTLS)
	if err != nil {
		return cursor, fmt.Errorf("connect to %s: %w", addr, err)
	}
	defer c.Logout() //nolint:errcheck // the session is over either way
	defer context.AfterFunc(ctx, func() { _ = c.Terminate() })()
	c.Timeout = 30 * time.Second

	if err := c.Login(m.User, m.Pass); err != nil {
		return cursor, fmt.Errorf("log in: %w", err)
	}
	inbox, err := c.Select("INBOX", true)
	if err != nil {
		return cursor, fmt.Errorf("open inbox: %w", err)
	}

	key := m.cursorKey() + strconv.FormatUint(uint64(inbox.UidValidity), 10) + " "
	at := func(uid uint32) string { return key + strconv.FormatUint(uint64(uid), 10) }
	rest, known := strings.CutPrefix(cursor, key)
	seen, err := strconv.ParseUint(rest, 10, 32)
	if !known || err != nil {
		if inbox.UidNext == 0 {
			return cursor, errors.New("open inbox: the server does not number its messages")
		}
		return at(inbox.UidNext - 1), nil
	}
	last := uint32(seen)

	news, err := fetch(c, last+1, 0, &imap.BodySectionName{
		BodyPartName: imap.BodyPartName{Specifier: imap.HeaderSpecifier, Fields: recipientHeaders}, Peek: true,
	})
	if err != nil {
		return cursor, err
	}
	sort.Slice(news, func(i, j int) bool { return news[i].Uid < news[j].Uid })
	for _, n := range news {
		if n.Uid <= last { // "n:*" always includes the newest message
			continue
		}
		if to := headerRecipients(body(n)); wanted(to) && n.Size <= maxRawEmail {
			full, err := fetch(c, n.Uid, n.Uid, &imap.BodySectionName{Peek: true})
			if err != nil {
				return at(last), err
			}
			for _, f := range full {
				err := handle(ReceivedEmail{Raw: body(f), Recipients: to})
				if err != nil && time.Since(n.InternalDate) < mailboxRetry {
					return at(last), err
				}
				if err != nil {
					slog.WarnContext(ctx, "rsvp mailbox: giving up on a message", "uid", n.Uid, "received", n.InternalDate, "error", err)
				}
			}
		}
		last = n.Uid
	}
	return at(last), nil
}

// fetch reads one section of the messages from..to (0: the newest).
func fetch(c *client.Client, from, to uint32, section *imap.BodySectionName) ([]*imap.Message, error) {
	set := new(imap.SeqSet)
	set.AddRange(from, to)
	ch, done := make(chan *imap.Message, 16), make(chan error, 1)
	go func() {
		done <- c.UidFetch(set, []imap.FetchItem{
			imap.FetchUid, imap.FetchRFC822Size, imap.FetchInternalDate, section.FetchItem(),
		}, ch)
	}()
	var out []*imap.Message
	for m := range ch {
		out = append(out, m)
	}
	if err := <-done; err != nil {
		return nil, fmt.Errorf("read inbox: %w", err)
	}
	return out, nil
}

// body is the one section that was asked for; servers differ in how they name it back.
func body(m *imap.Message) []byte {
	for _, section := range m.Body {
		if section != nil {
			b, _ := io.ReadAll(section)
			return b
		}
	}
	return nil
}

func headerRecipients(header []byte) []string {
	// An error is ignored: whatever fields were read before it still count.
	h, _ := textproto.NewReader(bufio.NewReader(strings.NewReader(string(header) + "\r\n"))).ReadMIMEHeader()
	var out []string
	for _, name := range recipientHeaders {
		for _, v := range h[textproto.CanonicalMIMEHeaderKey(name)] {
			list, err := addressParser.ParseList(v)
			if err != nil {
				continue
			}
			for _, a := range list {
				out = append(out, a.Address)
			}
		}
	}
	return out
}
