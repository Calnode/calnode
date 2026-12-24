package mailer

import (
	"context"
	"errors"
	"testing"
)

type mailerFunc func(context.Context, Message) error

func (f mailerFunc) Send(ctx context.Context, m Message) error { return f(ctx, m) }

func TestFallback(t *testing.T) {
	down, smtpDown := errors.New("service down"), errors.New("smtp down")
	expired, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	cancelled, cancel2 := context.WithCancel(context.Background())
	cancel2()
	for name, tc := range map[string]struct {
		ctx             context.Context
		primary, backup error
		wantBackup      bool
		wantErrs        []error
	}{
		"service works":           {context.Background(), nil, nil, false, nil},
		"service fails":           {context.Background(), down, nil, true, nil},
		"both fail":               {context.Background(), down, smtpDown, true, []error{down, smtpDown}},
		"service took all time":   {expired, down, nil, true, nil},
		"caller gave up":          {cancelled, down, nil, false, []error{down}},
		"address nobody can take": {context.Background(), ErrInvalidRecipient, nil, false, []error{ErrInvalidRecipient}},
	} {
		t.Run(name, func(t *testing.T) {
			used := false
			f := &Fallback{
				Primary: mailerFunc(func(context.Context, Message) error { return tc.primary }),
				Backup: mailerFunc(func(ctx context.Context, _ Message) error {
					used = true
					if ctx.Err() != nil {
						t.Error("the fallback got a context that is already done")
					}
					return tc.backup
				}),
			}
			err := f.Send(tc.ctx, Message{})
			if used != tc.wantBackup || (err == nil) != (tc.wantErrs == nil) {
				t.Fatalf("used fallback = %v, err = %v", used, err)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("err = %v; want it to include %v", err, want)
				}
			}
		})
	}
	if n := len(Routes(NewLive(&Fallback{}))); n != 2 {
		t.Errorf("Routes = %d; want 2", n)
	}
}
