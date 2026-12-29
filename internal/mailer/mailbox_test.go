package mailer

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/backend/memory"
	"github.com/emersion/go-imap/server"
)

func TestMailboxPoll(t *testing.T) {
	be := memory.New() // one user, one old message
	user, err := be.Login(nil, "username", "password")
	if err != nil {
		t.Fatal(err)
	}
	inbox, _ := user.GetMailbox("INBOX")
	received := time.Now()
	deliver := func(to, body string) {
		t.Helper()
		if err := inbox.CreateMessage(nil, received, strings.NewReader("From: a@example.org\r\nTo: Someone <"+to+">\r\n\r\n"+body)); err != nil {
			t.Fatal(err)
		}
	}
	web := httptest.NewTLSServer(nil) // for its certificate
	defer web.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: web.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(be)
	go srv.Serve(ln) //nolint:errcheck // ends with Close
	defer srv.Close()
	mailboxTLS = &tls.Config{RootCAs: web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	defer func() { mailboxTLS = nil }()

	box := Mailbox{Host: ln.Addr().String(), User: "username", Pass: "password"}
	var got []string
	var fail error
	cursor := ""
	poll := func() error {
		t.Helper()
		got = nil
		var err error
		cursor, err = box.Poll(context.Background(), cursor,
			func(to []string) bool { return len(to) == 1 && to[0] == replyTo },
			func(m ReceivedEmail) error {
				_, text, _ := strings.Cut(string(m.Raw), "\r\n\r\n")
				got = append(got, text)
				return fail
			})
		return err
	}

	if (Mailbox{Host: box.Host, User: "username", Pass: "wrong"}).Opened(cursor) {
		t.Error("a mailbox that was never read counts as opened")
	}
	bad := box
	bad.Pass = "wrong"
	if _, err := bad.Poll(context.Background(), "", nil, nil); err == nil {
		t.Error("a wrong password was accepted")
	}

	if err := poll(); err != nil || len(got) != 0 || !box.Opened(cursor) {
		t.Fatalf("first read: %q, %v, cursor %q; want nothing old, and opened", got, err, cursor)
	}
	deliver("someone@example.com", "private")
	deliver(replyTo, "one")
	deliver(replyTo, "two")
	fail = errors.New("not now")
	if err := poll(); err == nil || len(got) != 1 {
		t.Fatalf("failing handler: %q, %v; want to stop at the first", got, err)
	}
	fail = nil
	if err := poll(); err != nil || strings.Join(got, ",") != "one,two" {
		t.Fatalf("after the failure: %q, %v; want both, in order", got, err)
	}
	if err := poll(); err != nil || len(got) != 0 {
		t.Fatalf("nothing new: %q, %v", got, err)
	}
	// Too old to keep trying: skipped, but not without a trace.
	var log bytes.Buffer
	prevLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(prevLog)
	received = time.Now().Add(-2 * mailboxRetry)
	deliver(replyTo, "old")
	fail = errors.New("still not")
	if err := poll(); err != nil || len(got) != 1 || !strings.Contains(log.String(), "still not") {
		t.Fatalf("old message: %q, %v, log %q; want it skipped and logged", got, err, log.String())
	}
	if err := poll(); err != nil || len(got) != 0 {
		t.Fatalf("after skipping: %q, %v", got, err)
	}
	if other := (Mailbox{Host: box.Host, User: "else"}); other.Opened(cursor) {
		t.Error("another mailbox counts as opened")
	}
}
