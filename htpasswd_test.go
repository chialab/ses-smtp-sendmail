package main

import (
	"errors"
	"strings"
	"testing"
)

// aliceHash is "s3cr3t", from "htpasswd -nbB -C 4 alice s3cr3t" (cost 4 keeps tests fast).
const aliceHash = "$2y$04$HWSNcqCGI8PfTteSWy2cuOoPjL3vRe3NAlq02Ib.8lsFyouvF3vQK"

func TestParseHtpasswd(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		in  string
		err string
	}{
		"Valid": {
			"# users\n\nalice:" + aliceHash + "\nbob:" + strings.Replace(aliceHash, "$2y$", "$2b$", 1) + "\n",
			"",
		},
		"Empty":     {"# nobody\n", "no users"},
		"NoColon":   {"alice\n", "line 1: expected user:hash"},
		"NoUser":    {":" + aliceHash + "\n", "line 1: expected user:hash"},
		"Duplicate": {"alice:" + aliceHash + "\nalice:" + aliceHash + "\n", "line 2: duplicate user \"alice\""},
		"MD5":       {"alice:$apr1$r31.....$HqJZimcKQFAMYayBlzkrA/\n", "only bcrypt hashes"},
		"SHA1":      {"alice:{SHA}A0Yq8wIhmQ/z3KeKSyl7uYF7Bpo=\n", "only bcrypt hashes"},
		"Plain":     {"alice:s3cr3t\n", "only bcrypt hashes"},
		"Truncated": {"alice:$2y$04$HWSNcqCG\n", "user \"alice\""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := parseHtpasswd(strings.NewReader(tt.in))
			if tt.err == "" {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}

				return
			}

			if !errors.Is(err, errInvalidHtpasswd) || !strings.Contains(err.Error(), tt.err) {
				t.Errorf("expected error containing %q, got %v", tt.err, err)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	accounts, err := parseHtpasswd(strings.NewReader("alice:" + aliceHash + "\n"))
	if err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		user, password string
		ok             bool
	}{
		"Valid":         {"alice", "s3cr3t", true},
		"WrongPassword": {"alice", "secret", false},
		"UnknownUser":   {"bob", "s3cr3t", false},
		"Empty":         {"", "", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := accounts.verify(tt.user, tt.password)
			if (err == nil) != tt.ok || (err != nil && !errors.Is(err, errAuthFailed)) {
				t.Errorf("expected ok=%v, got %v", tt.ok, err)
			}
		})
	}
}

func TestLoginServer(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		responses  [][]byte
		challenges []string
	}{
		"Challenges":      {[][]byte{nil, []byte("alice"), []byte("s3cr3t")}, []string{"Username:", "Password:", ""}},
		"InitialResponse": {[][]byte{[]byte("alice"), []byte("s3cr3t")}, []string{"Password:", ""}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var gotUser, gotPassword string

			server := &loginServer{authenticate: func(username, password string) error {
				gotUser, gotPassword = username, password

				return nil
			}}

			for i, response := range tt.responses {
				challenge, done, err := server.Next(response)
				if err != nil || string(challenge) != tt.challenges[i] || done != (i == len(tt.responses)-1) {
					t.Fatalf("step %d: got challenge %q, done %v, error %v", i, challenge, done, err)
				}
			}

			if gotUser != "alice" || gotPassword != "s3cr3t" {
				t.Errorf("expected alice/s3cr3t, got %q/%q", gotUser, gotPassword)
			}
		})
	}
}
