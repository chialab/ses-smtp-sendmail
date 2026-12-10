// Command ses-smtp-sendmail sends mail through Amazon SES,
// either as an SMTP relay or as a drop-in replacement for sendmail.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	// Embedded root CAs, used only when the system has none (e.g. scratch images).
	_ "golang.org/x/crypto/x509roots/fallback"
)

const (
	exitFailure = 1
	exitUsage   = 2
)

var version = "dev"

var (
	errUnexpectedArgs = errors.New("unexpected arguments")
	errUnknownCommand = errors.New("unknown command")
)

const usage = `Usage: ses-smtp-sendmail <command> [options]

Send mail through Amazon SES, as an SMTP relay or as a sendmail replacement.
Credentials and region are read from the environment, as the AWS CLI does.

Commands:
  smtp       run an SMTP relay
  sendmail   read a message from stdin, like sendmail (the default when run as "sendmail")

Options:
      --version  print version and exit
  -h, --help     print this help and exit

Run "ses-smtp-sendmail <command> --help" for the options of each command.
`

func main() {
	version = moduleVersion(version)

	os.Exit(run(context.Background(), os.Args, os.Stdin, os.Stdout, os.Stderr, os.Getenv, newSESSender))
}

// moduleVersion returns v as set at link time (GoReleaser), else the module version recorded
// by "go install module@version", else v.
func moduleVersion(v string) string {
	info, ok := debug.ReadBuildInfo()
	if v != "dev" || !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return v
	}

	return info.Main.Version
}

// warn reports to stderr; there is nowhere left to report a failed write.
func warn(stderr io.Writer, err error) {
	_, _ = fmt.Fprintf(stderr, "ses-smtp-sendmail: %v\n", err)
}

// run dispatches on the program name (args[0]) and the command (args[1]).
func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout, stderr io.Writer,
	getenv func(string) string,
	newSender newSenderFunc,
) int {
	name := strings.TrimSuffix(filepath.Base(args[0]), ".exe")
	if name == "sendmail" {
		return runSendmail(ctx, args[1:], stdin, stdout, stderr, getenv, newSender)
	}

	command := ""
	if len(args) > 1 {
		command = args[1]
	}

	switch command {
	case "smtp":
		return runSMTP(ctx, args[2:], stderr, getenv, newSender)
	case "sendmail":
		return runSendmail(ctx, args[2:], stdin, stdout, stderr, getenv, newSender)
	case "--version", "-version":
		_, _ = fmt.Fprintln(stdout, version)

		return 0
	case "-h", "-help", "--help":
		_, _ = fmt.Fprint(stderr, usage)

		return 0
	case "":
		_, _ = fmt.Fprint(stderr, usage)

		return exitUsage
	default:
		warn(stderr, fmt.Errorf("%w %q", errUnknownCommand, command))
		_, _ = fmt.Fprint(stderr, usage)

		return exitUsage
	}
}
