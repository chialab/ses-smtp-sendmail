package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"
)

var (
	errSESRejected = fmt.Errorf("%w: %w", errPermanent,
		&smithy.GenericAPIError{Code: "MessageRejected", Message: "Email address is not verified."})
	errSESThrottled = fmt.Errorf("%w: %w", errTemporary,
		&smithy.GenericAPIError{Code: "TooManyRequestsException", Message: "Too many requests."})
	errStillReading = errors.New("stdin still read after the dot line")
)

func TestSendmail(t *testing.T) {
	t.Parallel()

	const (
		msg  = "From: a@example.com\nTo: b@example.com\nBcc: c@example.com\nSubject: hi\n\nbody\n"
		sent = "From: a@example.com\r\nTo: b@example.com\r\nSubject: hi\r\n\r\nbody\r\n"
	)

	tests := map[string]struct {
		args         []string
		stdin        string
		sendErr      error
		newSenderErr error
		code         int
		from         string
		to           []string
		msg          string
		stderr       string
	}{
		"Headers": {
			args: []string{"-t"}, stdin: msg,
			from: "a@example.com", to: []string{"b@example.com", "c@example.com"}, msg: sent,
		},
		"Args": {
			args: []string{"x@example.com, Y <y@example.com>"}, stdin: msg,
			from: "a@example.com", to: []string{"x@example.com", "y@example.com"}, msg: sent,
		},
		"HeadersAndArgs": {
			// b@EXAMPLE.COM and b@example.com are the same mailbox, B@example.com may not be
			args: []string{
				"-t",
				"--",
				"x@example.com",
				"b@EXAMPLE.COM",
				"B@example.com",
			},
			stdin: msg,
			from:  "a@example.com",
			to:    []string{"x@example.com", "b@EXAMPLE.COM", "B@example.com", "c@example.com"},
			msg:   sent,
		},
		"RepeatedHeaders": {
			args:  []string{"-t"},
			stdin: "To: b@example.com\nCc:\nBcc: c@example.com\nBcc: d@example.com\n\nbody\n",
			to: []string{
				"b@example.com",
				"c@example.com",
				"d@example.com",
			},
			msg: "To: b@example.com\r\nCc:\r\n\r\nbody\r\n",
		},
		"NamedFrom": {
			args:  []string{"x@example.com"},
			stdin: "From: \"A, Inc.\" <a@example.com>\n\nbody\n",
			from:  "a@example.com",
			to:    []string{"x@example.com"},
			msg:   "From: \"A, Inc.\" <a@example.com>\r\n\r\nbody\r\n",
		},
		"Sender": {
			args: []string{"-f", "s@example.com", "x@example.com"}, stdin: msg,
			from: "s@example.com", to: []string{"x@example.com"}, msg: sent,
		},
		"SenderAttached": {
			args: []string{"-rs@example.com", "x@example.com"}, stdin: msg,
			from: "s@example.com", to: []string{"x@example.com"}, msg: sent,
		},
		"Ignored": {
			args:  []string{"-FCron Daemon", "-oem", "-B", "8BITMIME", "-odi", "-bm", "-v", "-i", "x@example.com"},
			stdin: msg, from: "a@example.com", to: []string{"x@example.com"}, msg: sent,
		},
		"DotEndsMessage": {
			args: []string{"x@example.com"}, stdin: "Subject: s\n\nbody\n.\nnot sent\n",
			to: []string{"x@example.com"}, msg: "Subject: s\r\n\r\nbody\r\n",
		},
		"DotWithStrayCR": {
			args: []string{"x@example.com"}, stdin: "Subject: s\n\nbody\n.\r\r\nsent\n",
			// not a terminator: what follows is sent (line endings normalized)
			to: []string{"x@example.com"}, msg: "Subject: s\r\n\r\nbody\r\n.\r\nsent\r\n",
		},
		"DotKeptWithI": {
			args: []string{"-oi", "x@example.com"}, stdin: "Subject: s\r\n\r\nbody\r\n.\r\nsent\r\n",
			to: []string{"x@example.com"}, msg: "Subject: s\r\n\r\nbody\r\n.\r\nsent\r\n",
		},
		"Rejected": {
			args: []string{"-t"}, stdin: msg, sendErr: errSESRejected, code: exUnavailable, from: "a@example.com",
			to: []string{"b@example.com", "c@example.com"}, msg: sent, stderr: "Email address is not verified.",
		},
		"Throttled": {
			args: []string{"-t"}, stdin: msg, sendErr: errSESThrottled, code: exTempFail, from: "a@example.com",
			to: []string{"b@example.com", "c@example.com"}, msg: sent, stderr: "Too many requests.",
		},
		"NoRegion": {
			args: []string{"-t"}, stdin: msg, newSenderErr: errNoRegion, code: exConfig, stderr: "no AWS region",
		},
		"NoRecipients":   {stdin: msg, code: exDataErr, stderr: "no recipients"},
		"Empty":          {args: []string{"x@example.com"}, stdin: ".\nlate\n", code: exDataErr, stderr: "empty"},
		"BadHeaders":     {args: []string{"-t"}, stdin: "To: <<<\n\nbody\n", code: exDataErr, stderr: "To header"},
		"LocalRecipient": {args: []string{"root"}, stdin: msg, code: exUsage, stderr: "invalid recipient \"root\""},
		"Unsupported":    {args: []string{"-bs"}, stdin: msg, code: exUsage, stderr: "unsupported option -bs"},
		"MissingValue":   {args: []string{"x@example.com", "-f"}, stdin: msg, code: exUsage, stderr: "missing value"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				stdout, stderr bytes.Buffer
				fake           = fakeSender{err: tt.sendErr}
			)

			code := runSendmail(t.Context(), tt.args, strings.NewReader(tt.stdin), &stdout, &stderr, noEnv,
				fake.newSender(tt.newSenderErr))
			if code != tt.code {
				t.Errorf("expected exit code %d, got %d (stderr %q)", tt.code, code, stderr.String())
			}

			if fake.from != tt.from || !slices.Equal(fake.to, tt.to) || fake.msg != tt.msg {
				t.Errorf("expected from %q, to %q, msg %q; got %q, %q, %q",
					tt.from, tt.to, tt.msg, fake.from, fake.to, fake.msg)
			}

			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "") != (stderr.Len() == 0) {
				t.Errorf("expected stderr containing %q, got %q", tt.stderr, stderr.String())
			}
		})
	}
}

// TestSendmailDotWithoutEOF checks that the dot line ends the message even if stdin stays open,
// as callers that wait for the outcome before closing the pipe expect.
func TestSendmailDotWithoutEOF(t *testing.T) {
	t.Parallel()

	stdin, writer := io.Pipe()
	done := make(chan struct{})

	defer close(done)

	go func() {
		_, _ = io.WriteString(writer, "Subject: s\n\nbody\n.\n")

		select {
		case <-done:
		case <-time.After(5 * time.Second): // regression: unblock the read so the test fails instead of hanging
			_ = writer.CloseWithError(errStillReading)
		}
	}()

	var (
		stdout, stderr bytes.Buffer
		fake           fakeSender
	)

	code := runSendmail(t.Context(), []string{"x@example.com"}, stdin, &stdout, &stderr, noEnv, fake.newSender(nil))
	if code != 0 || fake.msg != "Subject: s\r\n\r\nbody\r\n" {
		t.Errorf("expected exit code 0 and the message up to the dot, got %d and %q (stderr %q)",
			code, fake.msg, stderr.String())
	}
}

func TestSendmailConfigurationSet(t *testing.T) {
	t.Parallel()

	env := func(key string) string {
		if key == "SES_SMTP_CONFIGURATION_SET" {
			return "from-env"
		}

		return ""
	}

	tests := map[string]struct {
		args []string
		want string
	}{
		"Env":      {[]string{"x@example.com"}, "from-env"},
		"Flag":     {[]string{"--configuration-set", "from-flag", "x@example.com"}, "from-flag"},
		"FlagJoin": {[]string{"--configuration-set=from-flag", "x@example.com"}, "from-flag"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var (
				stdout, stderr bytes.Buffer
				fake           fakeSender
			)

			code := runSendmail(t.Context(), tt.args, strings.NewReader("Subject: s\n\nbody\n"), &stdout, &stderr,
				env, fake.newSender(nil))
			if code != 0 || fake.configurationSet != tt.want {
				t.Errorf("expected exit code 0 and configuration set %q, got %d and %q (stderr %q)",
					tt.want, code, fake.configurationSet, stderr.String())
			}
		})
	}
}
