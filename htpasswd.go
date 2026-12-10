package main

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/emersion/go-sasl"
	"golang.org/x/crypto/bcrypt"
)

var (
	errInvalidHtpasswd = errors.New("invalid htpasswd file")
	errAuthFailed      = errors.New("invalid username or password")

	errExpectedUserHash = errors.New("expected user:hash")
	errDuplicateUser    = errors.New("duplicate user")
	errNotBcrypt        = errors.New("only bcrypt hashes are supported (htpasswd -B)")
)

// users maps usernames to bcrypt hashes, read from an htpasswd file.
type users struct {
	hashes map[string][]byte
	// dummy is compared against for unknown users, so they take as long as wrong passwords.
	dummy []byte
}

// parseHtpasswd reads "user:hash" lines; only bcrypt hashes ("htpasswd -B") are accepted.
func parseHtpasswd(r io.Reader) (*users, error) {
	accounts := &users{hashes: map[string][]byte{}}
	scanner := bufio.NewScanner(r)

	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		err := accounts.add(line)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", errInvalidHtpasswd, lineNo, err)
		}
	}

	err := scanner.Err()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidHtpasswd, err)
	}

	if len(accounts.hashes) == 0 {
		return nil, fmt.Errorf("%w: no users", errInvalidHtpasswd)
	}

	accounts.dummy, err = bcrypt.GenerateFromPassword([]byte(rand.Text()), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("generating dummy hash: %w", err)
	}

	return accounts, nil
}

// add checks a "user:hash" line and stores it.
func (u *users) add(line string) error {
	name, hash, found := strings.Cut(line, ":")

	switch {
	case !found || name == "":
		return errExpectedUserHash
	case u.hashes[name] != nil:
		return fmt.Errorf("%w %q", errDuplicateUser, name)
	case !strings.HasPrefix(hash, "$2a$") && !strings.HasPrefix(hash, "$2b$") && !strings.HasPrefix(hash, "$2y$"):
		return fmt.Errorf("user %q: %w", name, errNotBcrypt)
	}

	_, err := bcrypt.Cost([]byte(hash))
	if err != nil {
		return fmt.Errorf("user %q: %w", name, err)
	}

	u.hashes[name] = []byte(hash)

	return nil
}

func (u *users) verify(name, password string) error {
	hash, ok := u.hashes[name]
	if !ok {
		hash = u.dummy
	}

	err := bcrypt.CompareHashAndPassword(hash, []byte(password))
	if !ok || err != nil {
		return errAuthFailed
	}

	return nil
}

// loginServer implements the server side of the non-standard but widespread LOGIN mechanism,
// which go-sasl doesn't provide.
type loginServer struct {
	authenticate func(username, password string) error
	username     string
	step         int
}

const (
	loginStepStart = iota
	loginStepUsername
	loginStepPassword
)

func (s *loginServer) Next(response []byte) ([]byte, bool, error) {
	switch s.step {
	case loginStepStart:
		if response == nil { // no initial response: ask for the username
			s.step = loginStepUsername

			return []byte("Username:"), false, nil
		}

		s.username, s.step = string(response), loginStepPassword

		return []byte("Password:"), false, nil
	case loginStepUsername:
		s.username, s.step = string(response), loginStepPassword

		return []byte("Password:"), false, nil
	default:
		return nil, true, s.authenticate(s.username, string(response))
	}
}

var _ sasl.Server = (*loginServer)(nil)
