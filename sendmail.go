package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"strings"
)

// Exit codes from sysexits.h, which sendmail callers (cron, PHP, mail clients) understand.
const (
	exUsage       = 64
	exDataErr     = 65
	exUnavailable = 69
	exTempFail    = 75
	exConfig      = 78
)

var (
	errMissingValue      = errors.New("missing value for option")
	errUnsupportedOption = errors.New("unsupported option")
	errInvalidRecipient  = errors.New("invalid recipient")
	errNoRecipients      = errors.New("no recipients")
	errInvalidMessage    = errors.New("invalid message")
	errMessageTooLarge   = fmt.Errorf("%w: larger than %d bytes", errInvalidMessage, maxMessageBytes)
)

const sendmailUsage = `Usage: ses-smtp-sendmail sendmail [options] [recipient ...]
       sendmail [options] [recipient ...]   (when installed or linked as "sendmail")

Read a message from stdin and send it through Amazon SES, like sendmail.
Credentials and region are read from the environment, as the AWS CLI does.

Options (environment variable in brackets):
  -t                        also send to the To, Cc and Bcc recipients of the message
  -f ADDR, -r ADDR          envelope sender (default: taken from the From header)
  -i, -oi                   don't end the message at a line with a single dot
      --configuration-set NAME
                            SES configuration set for the message [SES_SMTP_CONFIGURATION_SET]
      --version             print version and exit
      --help                print this help and exit

Accepted and ignored, for compatibility: -F NAME, -B TYPE, -N DSN, -R RET, -V ENVID, -bm, -o..., -v.
The Bcc header is never sent. Exit codes follow sysexits.h: 64 usage, 65 invalid message,
69 rejected by SES, 75 temporary failure (retry later), 78 AWS configuration missing.
`

type sendmailOptions struct {
	from, configurationSet  string
	fromHeaders, ignoreDots bool
	help, version           bool
	recipients              []string
}

//nolint:cyclop // one flat case per sendmail option reads better than options split across helpers
func parseSendmailArgs(args []string, getenv func(string) string) (sendmailOptions, error) {
	opts := sendmailOptions{configurationSet: getenv("SES_SMTP_CONFIGURATION_SET")}

	for pos := 0; pos < len(args); pos++ {
		arg := args[pos]

		// value returns the option's argument, attached ("-fADDR") or separate ("-f ADDR").
		value := func(prefixLen int) (string, error) {
			if len(arg) > prefixLen {
				return arg[prefixLen:], nil
			}

			pos++
			if pos >= len(args) {
				return "", fmt.Errorf("%w %s", errMissingValue, arg)
			}

			return args[pos], nil
		}

		var err error

		switch {
		case arg == "--":
			opts.recipients = append(opts.recipients, args[pos+1:]...)
			pos = len(args)
		case arg == "--help":
			opts.help = true
		case arg == "--version":
			opts.version = true
		case arg == "--configuration-set":
			opts.configurationSet, err = value(len(arg))
		case strings.HasPrefix(arg, "--configuration-set="):
			opts.configurationSet = strings.TrimPrefix(arg, "--configuration-set=")
		case arg == "-t":
			opts.fromHeaders = true
		case arg == "-i", arg == "-oi":
			opts.ignoreDots = true
		case strings.HasPrefix(arg, "-f"), strings.HasPrefix(arg, "-r"):
			opts.from, err = value(len("-f"))
		case strings.HasPrefix(arg, "-F"), strings.HasPrefix(arg, "-B"), strings.HasPrefix(arg, "-N"),
			strings.HasPrefix(arg, "-R"), strings.HasPrefix(arg, "-V"):
			_, err = value(len("-F"))
		case arg == "-bm", arg == "-v", strings.HasPrefix(arg, "-o"):
			// ignored: delivery mode, verbosity and sendmail.cf options don't apply
		case arg == "" || arg[0] != '-':
			opts.recipients = append(opts.recipients, arg)
		default:
			err = fmt.Errorf("%w %s", errUnsupportedOption, arg)
		}

		if err != nil {
			return opts, err
		}
	}

	return opts, nil
}

func runSendmail(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	getenv func(string) string,
	newSender newSenderFunc,
) int {
	opts, err := parseSendmailArgs(args, getenv)

	switch {
	case err != nil:
		warn(stderr, err)
		_, _ = fmt.Fprint(stderr, sendmailUsage)

		return exUsage
	case opts.help:
		_, _ = fmt.Fprint(stderr, sendmailUsage)

		return 0
	case opts.version:
		_, _ = fmt.Fprintln(stdout, version)

		return 0
	}

	msg, err := readMessage(stdin, opts.ignoreDots)
	if err != nil {
		warn(stderr, err)

		return exDataErr
	}

	recipients, err := envelopeRecipients(msg, &opts)
	if err != nil {
		warn(stderr, err)

		if errors.Is(err, errInvalidRecipient) {
			return exUsage
		}

		return exDataErr
	}

	if opts.from == "" {
		opts.from = headerSender(msg)
	}

	msg = prepareMessage(msg) // only now: -t needs the Bcc header

	return send(ctx, &opts, recipients, msg, stderr, newSender)
}

// send hands the message over to SES and returns the exit code.
func send(
	ctx context.Context,
	opts *sendmailOptions,
	recipients []string,
	msg []byte,
	stderr io.Writer,
	newSender newSenderFunc,
) int {
	snd, err := newSender(ctx, opts.configurationSet)
	if err != nil {
		warn(stderr, err)

		return exConfig
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	_, err = snd.Send(ctx, opts.from, recipients, msg)
	if err != nil {
		warn(stderr, err)

		if errors.Is(err, errPermanent) {
			return exUnavailable
		}

		return exTempFail
	}

	return 0
}

// readMessage reads stdin up to EOF or, unless ignoreDots, up to a line with a single dot, without
// waiting for EOF after it. Line endings come back as LF.
func readMessage(stdin io.Reader, ignoreDots bool) ([]byte, error) {
	// Room for the message plus the dot line: nothing after the dot counts towards the limit.
	r := bufio.NewReader(io.LimitReader(stdin, maxMessageBytes+int64(len(".\r\n"))))

	var msg []byte

	for {
		line, err := r.ReadBytes('\n')
		if s := string(line); !ignoreDots && (s == "." || s == ".\n" || s == ".\r\n") {
			break
		}

		msg = append(msg, line...)

		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("reading message: %w", err)
		}
	}

	if len(msg) > maxMessageBytes {
		return nil, errMessageTooLarge
	}

	msg = toLF(msg)

	if len(bytes.TrimSpace(msg)) == 0 {
		return nil, fmt.Errorf("%w: empty", errInvalidMessage)
	}

	return msg, nil
}

// headerSender returns the address in the From header, or "" if there is none: like sendmail,
// the envelope sender defaults to it, and SES gets it explicitly instead of parsing the message.
func headerSender(msg []byte) string {
	parsed, err := mail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		return ""
	}

	from, err := parsed.Header.AddressList("From")
	if err != nil || len(from) == 0 {
		return "" // SES will refuse the message, naming the problem
	}

	return from[0].Address
}

// envelopeRecipients returns the deduplicated recipients from the arguments and, with -t,
// from every To, Cc and Bcc header.
func envelopeRecipients(msg []byte, opts *sendmailOptions) ([]string, error) {
	var (
		recipients []string
		seen       = map[string]bool{}
	)

	add := func(list []*mail.Address) {
		for _, addr := range list {
			// Domains are case-insensitive, local parts may not be (RFC 5321, 2.4).
			at := strings.LastIndexByte(addr.Address, '@')

			key := addr.Address[:at+1] + strings.ToLower(addr.Address[at+1:])
			if !seen[key] {
				seen[key] = true

				recipients = append(recipients, addr.Address)
			}
		}
	}

	for _, arg := range opts.recipients {
		list, err := mail.ParseAddressList(arg)
		if err != nil {
			return nil, fmt.Errorf("%w %q: %w", errInvalidRecipient, arg, err)
		}

		add(list)
	}

	if opts.fromHeaders {
		list, err := headerRecipients(msg)
		if err != nil {
			return nil, err
		}

		add(list)
	}

	if len(recipients) == 0 {
		return nil, errNoRecipients
	}

	return recipients, nil
}

// headerRecipients returns the addresses in every To, Cc and Bcc header.
func headerRecipients(msg []byte) ([]*mail.Address, error) {
	parsed, err := mail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidMessage, err)
	}

	var all []*mail.Address

	for _, key := range []string{"To", "Cc", "Bcc"} {
		for _, value := range parsed.Header[key] { // every occurrence: Header.AddressList reads only the first
			if strings.TrimSpace(value) == "" {
				continue
			}

			list, err := mail.ParseAddressList(value)
			if err != nil {
				return nil, fmt.Errorf("%w: %s header: %w", errInvalidMessage, key, err)
			}

			all = append(all, list...)
		}
	}

	return all, nil
}
