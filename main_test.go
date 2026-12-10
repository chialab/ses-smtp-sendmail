package main

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
)

// fakeSender records what would be sent to SES, and fails with err if set.
type fakeSender struct {
	mu               sync.Mutex
	err              error
	configurationSet string
	from             string
	to               []string
	msg              string
	calls            int
}

func (f *fakeSender) Send(_ context.Context, from string, to []string, msg []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	f.from, f.to, f.msg = from, to, string(msg)

	return "fake-message-id", f.err
}

// newSender returns the fake as a newSenderFunc, or fails with err.
func (f *fakeSender) newSender(err error) newSenderFunc {
	return func(_ context.Context, configurationSet string) (sender, error) {
		if err != nil {
			return nil, err
		}

		f.configurationSet = configurationSet

		return f, nil
	}
}

func noEnv(string) string { return "" }

func TestRun(t *testing.T) {
	t.Parallel()

	const msg = "From: a@example.com\nTo: b@example.com\nSubject: hi\n\nbody\n"

	tests := map[string]struct {
		args   []string
		code   int
		stdout string
		stderr string
		calls  int
	}{
		"Version":   {[]string{"ses-smtp-sendmail", "--version"}, 0, "dev\n", "", 0},
		"Help":      {[]string{"ses-smtp-sendmail", "-h"}, 0, "", "Usage: ses-smtp-sendmail <command>", 0},
		"NoCommand": {[]string{"ses-smtp-sendmail"}, exitUsage, "", "Usage: ses-smtp-sendmail <command>", 0},
		"SMTPHelp":  {[]string{"ses-smtp-sendmail", "smtp", "--help"}, 0, "", "Usage: ses-smtp-sendmail smtp", 0},
		"SendmailHelp": {
			[]string{"ses-smtp-sendmail", "sendmail", "--help"},
			0,
			"",
			"Usage: ses-smtp-sendmail sendmail",
			0,
		},
		"SendmailCmd":    {[]string{"ses-smtp-sendmail", "sendmail", "-t"}, 0, "", "", 1},
		"SendmailByName": {[]string{"/usr/sbin/sendmail", "-t", "-i"}, 0, "", "", 1},
		"SendmailExe":    {[]string{"/opt/bin/sendmail.exe", "-t"}, 0, "", "", 1},
		"UnknownCommand": {
			[]string{"ses-smtp-sendmail", "relay"},
			exitUsage, "",
			"ses-smtp-sendmail: unknown command \"relay\"\nUsage:", 0,
		},
		"SMTPBadFlag": {
			[]string{"ses-smtp-sendmail", "smtp", "--port=25"},
			exitUsage, "",
			"ses-smtp-sendmail: flag provided but not defined: -port\nUsage: ses-smtp-sendmail smtp", 0,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				stdout, stderr bytes.Buffer
				fake           fakeSender
			)

			code := run(t.Context(), tt.args, strings.NewReader(msg), &stdout, &stderr, noEnv, fake.newSender(nil))
			if code != tt.code {
				t.Errorf("expected exit code %d, got %d", tt.code, code)
			}

			if stdout.String() != tt.stdout {
				t.Errorf("expected stdout %q, got %q", tt.stdout, stdout.String())
			}

			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "") != (stderr.Len() == 0) {
				t.Errorf("expected stderr containing %q, got %q", tt.stderr, stderr.String())
			}

			if fake.calls != tt.calls {
				t.Errorf("expected %d sends, got %d", tt.calls, fake.calls)
			}
		})
	}
}
