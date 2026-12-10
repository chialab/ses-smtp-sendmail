package main

import "testing"

func TestPrepareMessage(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in, want string
	}{
		"CRLF":         {"Subject: s\n\nline 1\r\nline 2\n", "Subject: s\r\n\r\nline 1\r\nline 2\r\n"},
		"Bcc":          {"To: a\nBcc: b\nSubject: s\n\nbody\n", "To: a\r\nSubject: s\r\n\r\nbody\r\n"},
		"BccFolded":    {"To: a\nBcc: b,\n\tc,\n  d\nSubject: s\n\nbody\n", "To: a\r\nSubject: s\r\n\r\nbody\r\n"},
		"BccCase":      {"BCC : b\nbcc:c\nSubject: s\n\nbody\n", "Subject: s\r\n\r\nbody\r\n"},
		"BccInBody":    {"Subject: s\n\nBcc: b\n", "Subject: s\r\n\r\nBcc: b\r\n"},
		"OtherHeader":  {"Bccx: b\nX-Bcc: c\n\nbody\n", "Bccx: b\r\nX-Bcc: c\r\n\r\nbody\r\n"},
		"HeadersOnly":  {"Subject: s\nBcc: b", "Subject: s"},
		"FoldedOthers": {"Subject: a\n b\nBcc: c\n\n", "Subject: a\r\n b\r\n\r\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := string(prepareMessage([]byte(tt.in)))
			if got != tt.want {
				t.Errorf("expected %q, got %q", tt.want, got)
			}
		})
	}
}
