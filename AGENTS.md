# Agent instructions

`ses-smtp-sendmail` is a single-binary Go CLI that hands mail over to Amazon SES (API v2, raw MIME), in two modes: an SMTP relay (`smtp`, the Docker image default) and a drop-in `sendmail` replacement.
User-facing docs live in [README.md](README.md); contribution rules in [CONTRIBUTING.md](CONTRIBUTING.md).

## Layout

- `main.go`: dispatch on the program name (`sendmail`) and the command (`smtp`, `sendmail`); `run` takes args, stdio, `getenv` and the sender factory, so it is testable without AWS.
- `ses.go`: the `sender` interface and its SESv2 implementation (`SendEmail` with raw content, envelope recipients as `Destination`), plus `classify`, which wraps errors with `errTemporary` or `errPermanent`.
- `smtp.go`: flags/env parsing and validation, the go-smtp backend and session (auth, 530/451/554 replies), graceful shutdown.
- `sendmail.go`: sendmail option parsing, message reading (dot handling, size limit), recipients from args and `-t`, sysexits.
- `htpasswd.go`: bcrypt-only htpasswd parsing and verification, and the `AUTH LOGIN` SASL server go-sasl lacks.
- `message.go`: CRLF normalization and `Bcc` header removal, shared by both modes.
- `*_test.go`: table-driven unit tests, all `t.Parallel()`, with a fake `sender`, never calling AWS. `integration_test.go` (build tag `integration`) runs against AWS Emulator and refuses any account but `000000000000`; it observes what SES got through a configuration set publishing Send events to SNS and SQS.
- `testdata/aws-emulator/Dockerfile`: AWS Emulator image for the integration tests, built from the latest package on purpose (never pinned).
- `.goreleaser.yaml` + `Dockerfile`: release of tar.gz/zip archives (linux/darwin/windows, amd64/arm64, linux/arm/v7), Linux packages (deb/rpm/apk, attached to the release only) and the multi-arch `FROM scratch` image on GHCR, running as `65534:65534` with `smtp` as default command.
- `.github/workflows/`: `ci.yml` (test matrix with `-race` and Codecov, integration tests against AWS Emulator, golangci-lint, govulncheck, zizmor) and `release.yml` (GoReleaser on `v*` tags, with attestations). CodeQL runs through the repository's default setup, not a workflow.

## Commands

Run all of these before declaring a change done:

```sh
go test -race ./...
golangci-lint fmt && golangci-lint run
go tool govulncheck ./...
go mod tidy -diff
zizmor --persona=pedantic .         # when touching .github/
goreleaser check                    # when touching .goreleaser.yaml
```

golangci-lint may be missing locally (e.g. in the dev container): CI runs it, so say so instead of installing it ad hoc.
Unit tests bind local ports (SMTP server on `127.0.0.1:0`).

Integration tests need Docker and AWS Emulator running on `127.0.0.1:9297` (see CONTRIBUTING.md for the commands); run them when touching `ses.go` or the send paths:

```sh
go test -tags integration -run TestIntegration -count=1 ./...   # with the emulator's AWS_* variables
```

AWS Emulator has gaps: e.g. `SendEmail` with the sender only in the raw message's `From` header returns `NotImplemented` (501), which is why sendmail passes it explicitly. A 501 from the emulator is a coverage gap, not a bug here.

## Behavior contract

These are deliberate decisions; don't change them without being asked:

- Region, credentials and everything else AWS-related come from the AWS SDK default chain (environment, shared config files, web identity, container and instance roles), as for the AWS CLI. Don't add flags that duplicate that (no `--profile`, `--region`).
- Sender and recipient restrictions are delegated to the IAM policy (`ses:FromAddress`, `ses:Recipients` conditions): no allowlists in the binary.
- SMTP relay: without an htpasswd file it refuses to start unless `--allow-unauthenticated` is given. AUTH is accepted only after STARTTLS unless `--allow-insecure-auth` is given; an htpasswd file without TLS and without that flag is a startup error. Only bcrypt hashes (`htpasswd -B`) are accepted.
- TLS is STARTTLS only, from a certificate and key given at startup: the binary never generates certificates.
- SMTP options have a `SES_SMTP_*` variable each; precedence is flag > env > default. In sendmail mode only `--configuration-set`/`SES_SMTP_CONFIGURATION_SET` exists beyond the sendmail options. Usage texts are hand-written constants (`usage`, `smtpUsage`, `sendmailUsage`): keep them and the README in sync.
- No queue: every message is sent synchronously and the outcome is the reply. Permanent SES errors (client faults) map to SMTP 554 and exit 69; everything else (throttling, `SendingPausedException`, server faults, network, unknown) to 451 and exit 75, so mail isn't lost when in doubt.
- The `Bcc` header is always removed before sending, in both modes; Bcc recipients travel only in `Destination`.
- sendmail exit codes follow sysexits.h (64 usage, 65 data, 69 unavailable, 75 tempfail, 78 config); the top level and `smtp` use 1 for failures and 2 for usage errors. Without `-f`, the envelope sender is the `From` header's address, passed explicitly as `FromEmailAddress`.
- Logs (slog text on stderr, smtp mode only) never include message bodies or passwords; replies to clients carry only the SES error code and message.
- Release asset names (`ses-smtp-sendmail_<os>_<arch>`, no version) are a public interface: install scripts download `releases/latest/download/<name>`.
- The binary lives at `/usr/bin/ses-smtp-sendmail` in the image and in the packages: users `COPY --from` it. Packages don't ship a `/usr/sbin/sendmail` link, to avoid clashing with real MTAs.
- Root CAs are embedded (`golang.org/x/crypto/x509roots/fallback`) and used only when the system has none, so the binary works in `scratch` images.

## Conventions

- **Linting is maximal**: `.golangci.yml` enables every linter except a few documented ones. Fix findings rather than disabling linters. For a genuine false positive use `//nolint:<linter> // <reason>`: the reason is mandatory and `nolintlint` checks it.
- **No new dependencies** unless asked: the `depguard` allowlist in `.golangci.yml` only permits the stdlib, `github.com/aws/aws-sdk-go-v2` (SNS, SQS and STS only in integration tests), `github.com/aws/smithy-go`, `github.com/emersion/go-smtp`, `github.com/emersion/go-sasl`, `golang.org/x/crypto/bcrypt` and `golang.org/x/crypto/x509roots/fallback`.
- Errors are sentinel values or wrapped with `%w`, tested with `errors.Is`.
- Plain `err :=` assignments, not inline `if err := ...` or `if ... else` chains.
- GitHub Actions are referenced by **major tag, not SHA** (on purpose, see `.github/zizmor.yml`); keep least-privilege `permissions` and `persist-credentials: false`.
- Keep README and this file in sync when options or behavior change.
- User-facing text, code, comments and commits are in English.
