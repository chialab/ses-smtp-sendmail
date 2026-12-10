package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/aws/smithy-go"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

const (
	defaultListen   = ":2525"
	sendTimeout     = time.Minute
	readTimeout     = 5 * time.Minute // RFC 5321 suggests 5 minutes for most commands
	writeTimeout    = time.Minute
	shutdownTimeout = 25 * time.Second // below the 30 s Docker and ECS wait before killing
)

var (
	errOpenRelay    = errors.New("refusing to run without authentication: set --htpasswd or --allow-unauthenticated")
	errAuthConflict = errors.New("--htpasswd and --allow-unauthenticated are mutually exclusive")
	errInsecureAuth = errors.New(
		"refusing to accept passwords in clear text: set --tls-cert/--tls-key or --allow-insecure-auth",
	)
	errTLSIncomplete  = errors.New("--tls-cert and --tls-key must be set together")
	errInvalidEnvBool = errors.New("invalid boolean")

	// errAuthRequired is the RFC 4954 reply; go-smtp's ErrAuthRequired uses 502 instead.
	errAuthRequired = &smtp.SMTPError{
		Code: replyAuthRequired, EnhancedCode: smtp.EnhancedCode{5, 7, 0}, Message: "Authentication required",
	}
)

// SMTP reply codes (RFC 5321, RFC 4954).
const (
	replyLocalError        = 451
	replyAuthRequired      = 530
	replyTransactionFailed = 554
)

const smtpUsage = `Usage: ses-smtp-sendmail smtp [options]

Run an SMTP relay that sends every message it receives through Amazon SES.
Credentials and region are read from the environment, as the AWS CLI does.

Options (environment variable in brackets):
      --listen ADDR             address to listen on (default ":2525") [SES_SMTP_LISTEN]
      --hostname NAME           name in the greeting (default: system hostname) [SES_SMTP_HOSTNAME]
      --htpasswd FILE           users allowed to send, bcrypt hashes only (htpasswd -B) [SES_SMTP_HTPASSWD]
      --tls-cert FILE           PEM certificate (chain) for STARTTLS [SES_SMTP_TLS_CERT]
      --tls-key FILE            PEM private key for STARTTLS [SES_SMTP_TLS_KEY]
      --allow-unauthenticated   accept mail from anyone who can connect [SES_SMTP_ALLOW_UNAUTHENTICATED]
      --allow-insecure-auth     accept passwords without TLS [SES_SMTP_ALLOW_INSECURE_AUTH]
      --configuration-set NAME  SES configuration set for every message [SES_SMTP_CONFIGURATION_SET]
      --log-level LEVEL         debug, info, warn or error (default "info") [SES_SMTP_LOG_LEVEL]
  -h, --help                    print this help and exit
`

type smtpConfig struct {
	listen, hostname, htpasswd, tlsCert, tlsKey, configurationSet string
	allowUnauthenticated, allowInsecureAuth                       bool
	logLevel                                                      slog.Level
}

// parseSMTPFlags reads flags, falling back to environment variables, then to defaults.
func parseSMTPFlags(args []string, getenv func(string) string) (smtpConfig, error) {
	cfg := smtpConfig{listen: defaultListen}

	env := func(key, def string) string {
		v := getenv(key)
		if v == "" {
			return def
		}

		return v
	}

	flags := flag.NewFlagSet("ses-smtp-sendmail smtp", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // errors are reported by warn, with the command name
	flags.StringVar(&cfg.listen, "listen", env("SES_SMTP_LISTEN", defaultListen), "")
	flags.StringVar(&cfg.hostname, "hostname", getenv("SES_SMTP_HOSTNAME"), "")
	flags.StringVar(&cfg.htpasswd, "htpasswd", getenv("SES_SMTP_HTPASSWD"), "")
	flags.StringVar(&cfg.tlsCert, "tls-cert", getenv("SES_SMTP_TLS_CERT"), "")
	flags.StringVar(&cfg.tlsKey, "tls-key", getenv("SES_SMTP_TLS_KEY"), "")
	flags.BoolVar(&cfg.allowUnauthenticated, "allow-unauthenticated", false, "")
	flags.BoolVar(&cfg.allowInsecureAuth, "allow-insecure-auth", false, "")
	flags.StringVar(&cfg.configurationSet, "configuration-set", getenv("SES_SMTP_CONFIGURATION_SET"), "")
	flags.TextVar(&cfg.logLevel, "log-level", slog.LevelInfo, "")

	err := flags.Parse(args)
	if err != nil {
		return cfg, err //nolint:wrapcheck // flag errors are already descriptive, and ErrHelp must stay comparable
	}

	if flags.NArg() > 0 {
		return cfg, fmt.Errorf("%w: %q", errUnexpectedArgs, flags.Args())
	}

	err = cfg.applyEnv(flags, getenv)
	if err != nil {
		return cfg, err
	}

	return cfg, cfg.validate()
}

// applyEnv reads the variables that need parsing, only for flags not given: an invalid variable
// must not break a command line that overrides it.
func (cfg *smtpConfig) applyEnv(flags *flag.FlagSet, getenv func(string) string) error {
	given := map[string]bool{}

	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })

	var err error

	if !given["allow-unauthenticated"] {
		cfg.allowUnauthenticated, err = envBool(getenv, "SES_SMTP_ALLOW_UNAUTHENTICATED")
		if err != nil {
			return err
		}
	}

	if !given["allow-insecure-auth"] {
		cfg.allowInsecureAuth, err = envBool(getenv, "SES_SMTP_ALLOW_INSECURE_AUTH")
		if err != nil {
			return err
		}
	}

	level := getenv("SES_SMTP_LOG_LEVEL")
	if !given["log-level"] && level != "" {
		err = cfg.logLevel.UnmarshalText([]byte(level))
		if err != nil {
			return fmt.Errorf("SES_SMTP_LOG_LEVEL: %w", err)
		}
	}

	return nil
}

func envBool(getenv func(string) string, key string) (bool, error) {
	value := getenv(key)
	if value == "" {
		return false, nil
	}

	b, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s: %w %q", key, errInvalidEnvBool, value)
	}

	return b, nil
}

func (cfg *smtpConfig) validate() error {
	tlsEnabled := cfg.tlsCert != "" || cfg.tlsKey != ""

	switch {
	case (cfg.tlsCert == "") != (cfg.tlsKey == ""):
		return errTLSIncomplete
	case cfg.htpasswd == "" && !cfg.allowUnauthenticated:
		return errOpenRelay
	case cfg.htpasswd != "" && cfg.allowUnauthenticated:
		return errAuthConflict
	case cfg.htpasswd != "" && !tlsEnabled && !cfg.allowInsecureAuth:
		return errInsecureAuth
	}

	return nil
}

func runSMTP(
	ctx context.Context,
	args []string,
	stderr io.Writer,
	getenv func(string) string,
	newSender newSenderFunc,
) int {
	// Only the relay shuts down gracefully: sendmail keeps the default signal behavior, so Ctrl-C
	// stops it even while it waits on stdin.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := parseSMTPFlags(args, getenv)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(stderr, smtpUsage)

		return 0
	}

	if err != nil {
		warn(stderr, err)
		_, _ = fmt.Fprint(stderr, smtpUsage)

		return exitUsage
	}

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: cfg.logLevel}))

	err = serveSMTP(ctx, &cfg, logger, newSender)
	if err != nil {
		logger.Error("SMTP relay failed", "error", err)

		return exitFailure
	}

	return 0
}

// serveSMTP runs the relay until ctx is canceled, then waits for running sessions to end.
func serveSMTP(ctx context.Context, cfg *smtpConfig, logger *slog.Logger, newSender newSenderFunc) error {
	snd, err := newSender(ctx, cfg.configurationSet)
	if err != nil {
		return err
	}

	srv, err := newSMTPServer(ctx, cfg, snd, logger)
	if err != nil {
		return err
	}

	var lc net.ListenConfig

	listener, err := lc.Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("listening: %w", err)
	}

	logger.Info("SMTP relay listening", "address", listener.Addr().String(), "version", version,
		"tls", srv.TLSConfig != nil, "auth", cfg.htpasswd != "")

	errc := make(chan error, 1)

	go func() { errc <- srv.Serve(listener) }()

	select {
	case err = <-errc:
		return fmt.Errorf("serving: %w", err)
	case <-ctx.Done():
	}

	logger.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	err = srv.Shutdown(shutdownCtx)
	if err != nil {
		_ = srv.Close()

		return fmt.Errorf("shutting down: %w", err)
	}

	return nil
}

// newSMTPServer builds the server from a validated configuration; ctx bounds the sends.
func newSMTPServer(ctx context.Context, cfg *smtpConfig, snd sender, logger *slog.Logger) (*smtp.Server, error) {
	handler := &backend{ctx: context.WithoutCancel(ctx), sender: snd, logger: logger}

	if cfg.htpasswd != "" {
		file, err := os.Open(cfg.htpasswd) //nolint:gosec // the path comes from whoever starts the relay
		if err != nil {
			return nil, fmt.Errorf("reading htpasswd file: %w", err)
		}

		handler.users, err = parseHtpasswd(file)

		_ = file.Close() // read-only file: nothing to lose on close

		if err != nil {
			return nil, err
		}
	}

	srv := smtp.NewServer(handler)
	srv.Domain = cfg.hostname
	srv.MaxMessageBytes = maxMessageBytes
	srv.MaxRecipients = maxRecipients
	srv.ReadTimeout = readTimeout
	srv.WriteTimeout = writeTimeout
	srv.AllowInsecureAuth = cfg.allowInsecureAuth
	srv.ErrorLog = smtpLogger{logger}

	if srv.Domain == "" {
		srv.Domain, _ = os.Hostname() // best effort: go-smtp falls back to "localhost"
	}

	if cfg.tlsCert != "" {
		cert, err := tls.LoadX509KeyPair(cfg.tlsCert, cfg.tlsKey)
		if err != nil {
			return nil, fmt.Errorf("loading TLS certificate: %w", err)
		}

		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	return srv, nil
}

// smtpLogger routes go-smtp's internal errors (I/O, protocol) to slog.
type smtpLogger struct{ logger *slog.Logger }

func (l smtpLogger) Printf(format string, v ...any) { l.logger.Warn(fmt.Sprintf(format, v...)) }
func (l smtpLogger) Println(v ...any)               { l.logger.Warn(fmt.Sprint(v...)) }

type backend struct {
	ctx    context.Context //nolint:containedctx // sends outlive the SMTP command that starts them
	sender sender
	users  *users // nil: no authentication
	logger *slog.Logger
}

func (b *backend) NewSession(c *smtp.Conn) (smtp.Session, error) {
	return &session{backend: b, logger: b.logger.With("remote", c.Conn().RemoteAddr().String())}, nil
}

type session struct {
	*backend

	logger        *slog.Logger
	authenticated bool
	from          string
	to            []string
}

func (s *session) AuthMechanisms() []string {
	if s.users == nil {
		return nil
	}

	return []string{sasl.Plain, sasl.Login}
}

func (s *session) Auth(mech string) (sasl.Server, error) {
	if s.users == nil {
		return nil, smtp.ErrAuthUnknownMechanism // go-smtp forwards AUTH after STARTTLS even with no mechanisms
	}

	check := func(username, password string) error {
		err := s.users.verify(username, password)
		if err != nil {
			s.logger.Warn("authentication failed", "user", username)

			return smtp.ErrAuthFailed
		}

		s.authenticated = true
		s.logger = s.logger.With("user", username)

		return nil
	}

	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(identity, username, password string) error {
			if identity != "" && identity != username {
				return smtp.ErrAuthFailed
			}

			return check(username, password)
		}), nil
	case sasl.Login:
		return &loginServer{authenticate: check}, nil
	default:
		return nil, smtp.ErrAuthUnknownMechanism
	}
}

func (s *session) Mail(from string, _ *smtp.MailOptions) error {
	if s.users != nil && !s.authenticated {
		return errAuthRequired
	}

	s.from, s.to = from, nil

	return nil
}

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.to = append(s.to, to)

	return nil
}

func (s *session) Data(r io.Reader) error {
	msg, err := io.ReadAll(r)
	if err != nil {
		return err //nolint:wrapcheck // go-smtp turns its own errors (e.g. message too large) into replies
	}

	msg = prepareMessage(msg)

	ctx, cancel := context.WithTimeout(s.ctx, sendTimeout)
	defer cancel()

	messageID, err := s.sender.Send(ctx, s.from, s.to, msg)
	if err != nil {
		s.logger.Warn("message not sent", "from", s.from, "recipients", len(s.to), "error", err)

		return smtpError(err)
	}

	s.logger.Info("message sent", "from", s.from, "recipients", len(s.to), "bytes", len(msg), "message_id", messageID)

	return nil
}

func (s *session) Reset() { s.from, s.to = "", nil }

func (*session) Logout() error { return nil }

// smtpError turns a send failure into a reply: 554 when retrying won't help, 451 otherwise.
// Only the SES error code and message reach the client, not request IDs or network details.
func smtpError(err error) *smtp.SMTPError {
	msg := "temporary failure, try again later"

	apiErr, ok := errors.AsType[smithy.APIError](err)
	if ok {
		msg = "SES " + apiErr.ErrorCode() + ": " + apiErr.ErrorMessage()
	}

	if errors.Is(err, errPermanent) {
		return &smtp.SMTPError{Code: replyTransactionFailed, EnhancedCode: smtp.EnhancedCode{5, 3, 0}, Message: msg}
	}

	return &smtp.SMTPError{Code: replyLocalError, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: msg}
}
