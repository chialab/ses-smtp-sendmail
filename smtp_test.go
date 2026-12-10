package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

func TestParseSMTPFlags(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		args   []string
		env    map[string]string
		err    error
		listen string
	}{
		"OpenRelay":       {nil, nil, errOpenRelay, ""},
		"Unauthenticated": {[]string{"--allow-unauthenticated"}, nil, nil, ":2525"},
		"UnauthenticatedEnv": {
			nil, map[string]string{"SES_SMTP_ALLOW_UNAUTHENTICATED": "true"}, nil, ":2525",
		},
		"FlagBeatsEnvBool": {
			[]string{"--allow-unauthenticated=false"},
			map[string]string{"SES_SMTP_ALLOW_UNAUTHENTICATED": "1"},
			errOpenRelay, "",
		},
		"InvalidEnvBool": {nil, map[string]string{"SES_SMTP_ALLOW_INSECURE_AUTH": "yes"}, errInvalidEnvBool, ""},
		"FlagBeatsInvalidEnvBool": {
			[]string{"--allow-unauthenticated", "--allow-insecure-auth=false"},
			map[string]string{"SES_SMTP_ALLOW_INSECURE_AUTH": "yes"},
			nil, ":2525",
		},
		"AuthWithoutTLS": {[]string{"--htpasswd", "users"}, nil, errInsecureAuth, ""},
		"AuthInsecure":   {[]string{"--htpasswd", "users", "--allow-insecure-auth"}, nil, nil, ":2525"},
		"AuthTLS": {
			nil,
			map[string]string{"SES_SMTP_HTPASSWD": "u", "SES_SMTP_TLS_CERT": "c", "SES_SMTP_TLS_KEY": "k"},
			nil, ":2525",
		},
		"TLSIncomplete": {[]string{"--allow-unauthenticated", "--tls-cert", "c"}, nil, errTLSIncomplete, ""},
		"AuthConflict":  {[]string{"--htpasswd", "u", "--allow-unauthenticated"}, nil, errAuthConflict, ""},
		"ListenEnv": {
			[]string{"--allow-unauthenticated"}, map[string]string{"SES_SMTP_LISTEN": ":25"}, nil, ":25",
		},
		"ListenFlagBeatsEnv": {
			[]string{"--allow-unauthenticated", "--listen", ":587"},
			map[string]string{"SES_SMTP_LISTEN": ":25"},
			nil, ":587",
		},
		"UnexpectedArgs": {[]string{"--allow-unauthenticated", "now"}, nil, errUnexpectedArgs, ""},
		"Help":           {[]string{"-h"}, nil, flag.ErrHelp, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := parseSMTPFlags(tt.args, func(key string) string { return tt.env[key] })
			if !errors.Is(err, tt.err) {
				t.Fatalf("expected error %v, got %v", tt.err, err)
			}

			if err == nil && cfg.listen != tt.listen {
				t.Errorf("expected listen %q, got %q", tt.listen, cfg.listen)
			}
		})
	}
}

func TestParseSMTPFlagsLogLevel(t *testing.T) {
	t.Parallel()

	cfg, err := parseSMTPFlags([]string{"--allow-unauthenticated", "--log-level", "debug"}, noEnv)
	if err != nil || cfg.logLevel != slog.LevelDebug {
		t.Errorf("expected debug level, got %v, %v", cfg.logLevel, err)
	}

	loud := func(key string) string {
		if key == "SES_SMTP_LOG_LEVEL" {
			return "loud"
		}

		return ""
	}

	_, err = parseSMTPFlags([]string{"--allow-unauthenticated"}, loud)
	if err == nil {
		t.Error("expected an error for an invalid SES_SMTP_LOG_LEVEL")
	}

	cfg, err = parseSMTPFlags([]string{"--allow-unauthenticated", "--log-level", "debug"}, loud)
	if err != nil || cfg.logLevel != slog.LevelDebug {
		t.Errorf("expected the flag to win over an invalid SES_SMTP_LOG_LEVEL, got %v, %v", cfg.logLevel, err)
	}
}

type testCert struct {
	certFile, keyFile string
	clientTLS         *tls.Config
}

// writeTestCert writes a self-signed certificate for 127.0.0.1 and returns its paths and a client config.
func writeTestCert(t *testing.T) testCert {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	writeFile(t, certFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	writeFile(t, keyFile, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})))

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	return testCert{certFile, keyFile, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	err := os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

// startSMTP serves cfg on a random local port until the test ends, and returns its address.
func startSMTP(t *testing.T, cfg *smtpConfig, snd sender) string {
	t.Helper()

	srv, err := newSMTPServer(t.Context(), cfg, snd, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	go func() { _ = srv.Serve(listener) }()

	t.Cleanup(func() { _ = srv.Close() })

	return listener.Addr().String()
}

// dialSMTP connects to addr, upgrading with STARTTLS if clientTLS isn't nil, until the test ends.
func dialSMTP(t *testing.T, addr string, clientTLS *tls.Config) *smtp.Client {
	t.Helper()

	var (
		client *smtp.Client
		err    error
	)

	if clientTLS != nil {
		client, err = smtp.DialStartTLS(addr, clientTLS)
	} else {
		client, err = smtp.Dial(addr)
	}

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = client.Close() })

	return client
}

func smtpCode(err error) int {
	smtpErr, ok := errors.AsType[*smtp.SMTPError](err)
	if !ok {
		return 0
	}

	return smtpErr.Code
}

func TestSMTPRelay(t *testing.T) {
	t.Parallel()

	cert := writeTestCert(t)
	certFile, keyFile := cert.certFile, cert.keyFile
	htpasswd := filepath.Join(t.TempDir(), "users")
	writeFile(t, htpasswd, "alice:"+aliceHash+"\n")

	const (
		msg  = "From: a@example.com\nTo: b@example.com\nBcc: c@example.com\nSubject: hi\n\nbody\n"
		sent = "From: a@example.com\r\nTo: b@example.com\r\nSubject: hi\r\n\r\nbody\r\n"
	)

	open := smtpConfig{allowUnauthenticated: true}
	openTLS := smtpConfig{allowUnauthenticated: true, tlsCert: certFile, tlsKey: keyFile}
	insecure := smtpConfig{htpasswd: htpasswd, allowInsecureAuth: true}
	secure := smtpConfig{htpasswd: htpasswd, tlsCert: certFile, tlsKey: keyFile}

	tests := map[string]struct {
		cfg      smtpConfig
		startTLS bool
		auth     sasl.Client
		sendErr  error
		authCode int // expected reply to AUTH
		sendCode int // expected reply to the transaction
		reply    string
	}{
		"Open":    {cfg: open},
		"OpenTLS": {cfg: openTLS, startTLS: true},
		"OpenTLSAuth": {
			cfg:      openTLS,
			startTLS: true,
			auth:     sasl.NewPlainClient("", "alice", "s3cr3t"),
			authCode: 504,
		},
		"AuthRequired": {cfg: insecure, sendCode: 530},
		"Plain":        {cfg: insecure, auth: sasl.NewPlainClient("", "alice", "s3cr3t")},
		"PlainIdentity": {
			cfg:      insecure,
			auth:     sasl.NewPlainClient("bob", "alice", "s3cr3t"),
			authCode: 535,
			sendCode: 530,
		},
		"Login":         {cfg: insecure, auth: sasl.NewLoginClient("alice", "s3cr3t")},
		"WrongPassword": {cfg: insecure, auth: sasl.NewPlainClient("", "alice", "nope"), authCode: 535, sendCode: 530},
		"UnknownUser":   {cfg: insecure, auth: sasl.NewLoginClient("bob", "s3cr3t"), authCode: 535, sendCode: 530},
		"NoAuthOffered": {cfg: open, auth: sasl.NewPlainClient("", "alice", "s3cr3t"), authCode: 523},
		"TLSRequired":   {cfg: secure, auth: sasl.NewPlainClient("", "alice", "s3cr3t"), authCode: 523, sendCode: 530},
		"AuthAfterTLS":  {cfg: secure, startTLS: true, auth: sasl.NewPlainClient("", "alice", "s3cr3t")},
		"Rejected": {
			cfg:      open,
			sendErr:  errSESRejected,
			sendCode: 554,
			reply:    "SES MessageRejected: Email address is not verified.",
		},
		"Throttled": {
			cfg:      open,
			sendErr:  errSESThrottled,
			sendCode: 451,
			reply:    "SES TooManyRequestsException: Too many requests.",
		},
		"NetworkError": {
			cfg:      open,
			sendErr:  classify(io.ErrUnexpectedEOF),
			sendCode: 451,
			reply:    "temporary failure, try again later",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fake := &fakeSender{err: tt.sendErr}
			addr := startSMTP(t, &tt.cfg, fake)

			var clientTLS *tls.Config
			if tt.startTLS {
				clientTLS = cert.clientTLS
			}

			client := dialSMTP(t, addr, clientTLS)

			if tt.auth != nil {
				err := client.Auth(tt.auth)
				if smtpCode(err) != tt.authCode {
					t.Fatalf("expected AUTH reply %d, got %v", tt.authCode, err)
				}
			}

			err := client.SendMail(
				"sender@example.com",
				[]string{"b@example.com", "c@example.com"},
				strings.NewReader(msg),
			)
			if smtpCode(err) != tt.sendCode || (err != nil && tt.sendCode == 0) {
				t.Fatalf("expected reply %d, got %v", tt.sendCode, err)
			}

			if tt.reply != "" && !strings.Contains(err.Error(), tt.reply) {
				t.Errorf("expected reply containing %q, got %q", tt.reply, err.Error())
			}

			checkRelayed(t, fake, tt.sendCode != replyAuthRequired, sent)
		})
	}
}

// checkRelayed checks that the relay handed the message to the sender, or didn't call it at all.
func checkRelayed(t *testing.T, fake *fakeSender, relayed bool, sent string) {
	t.Helper()

	if !relayed {
		if fake.calls != 0 {
			t.Errorf("expected no send, got %d", fake.calls)
		}

		return
	}

	if fake.from != "sender@example.com" || !slices.Equal(fake.to, []string{"b@example.com", "c@example.com"}) ||
		fake.msg != sent {
		t.Errorf("unexpected send: from %q, to %q, msg %q", fake.from, fake.to, fake.msg)
	}
}

// cancelOnWrite cancels a context when the log mentions the relay listening.
type cancelOnWrite struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	log    strings.Builder
}

func (w *cancelOnWrite) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if strings.Contains(string(data), "SMTP relay listening") {
		w.cancel()
	}

	return w.log.Write(data) //nolint:wrapcheck // strings.Builder never fails
}

func TestRunSMTP(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		args         []string
		newSenderErr error
		code         int
		log          string
	}{
		"GracefulShutdown": {[]string{"--allow-unauthenticated", "--listen", "127.0.0.1:0"}, nil, 0, "shutting down"},
		"NoRegion": {
			[]string{"--allow-unauthenticated", "--listen", "127.0.0.1:0"}, errNoRegion, exitFailure, "no AWS region",
		},
		"MissingHtpasswd": {
			[]string{"--htpasswd", "/nonexistent", "--allow-insecure-auth", "--listen", "127.0.0.1:0"},
			nil,
			exitFailure, "reading htpasswd file",
		},
		"BadListen": {[]string{"--allow-unauthenticated", "--listen", "127.0.0.1:-1"}, nil, exitFailure, "listening"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			var fake fakeSender

			stderr := &cancelOnWrite{cancel: cancel}

			code := runSMTP(ctx, tt.args, stderr, noEnv, fake.newSender(tt.newSenderErr))
			if code != tt.code || !strings.Contains(stderr.log.String(), tt.log) {
				t.Errorf("expected exit code %d and log containing %q, got %d and %q",
					tt.code, tt.log, code, stderr.log.String())
			}
		})
	}
}
