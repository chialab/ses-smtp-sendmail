# ses-smtp-sendmail

[![CI](https://github.com/chialab/ses-smtp-sendmail/actions/workflows/ci.yml/badge.svg)](https://github.com/chialab/ses-smtp-sendmail/actions/workflows/ci.yml)
[![codecov](https://codecov.io/gh/chialab/ses-smtp-sendmail/graph/badge.svg)](https://codecov.io/gh/chialab/ses-smtp-sendmail)
[![Release](https://img.shields.io/github/v/release/chialab/ses-smtp-sendmail?sort=semver)](https://github.com/chialab/ses-smtp-sendmail/releases/latest)
[![Go version](https://img.shields.io/github/go-mod/go-version/chialab/ses-smtp-sendmail)](go.mod)
[![License: MIT](https://img.shields.io/github/license/chialab/ses-smtp-sendmail)](LICENSE)

**Send mail through Amazon SES, with IAM roles instead of SMTP credentials.**

`ses-smtp-sendmail` hands every message it gets over to the Amazon SES API, in one of two ways:

- 📮 **SMTP relay**: listens on a port and forwards what it receives, with optional STARTTLS and bcrypt-hashed users. Point any application at it.
- ✉️ **sendmail replacement**: reads a message on stdin, like `sendmail -t -i` does, for PHP's `mail()`, cron and friends.

Either way:

- 🔑 **No long-lived SMTP passwords**: AWS credentials come from the SDK default chain, including short-lived ECS task roles, EKS IAM roles for service accounts and EC2 instance profiles.
- 🪶 **Tiny**: a single static binary, also in a `FROM scratch` image, with embedded root CAs.
- 🛡️ **Restricted by IAM**: which senders and recipients are allowed is up to the IAM policy, not to yet another config file.

## Installation

### Docker

The image is built `FROM scratch` and ships just the binary, for `linux/amd64`, `linux/arm64` and `linux/arm/v7`.
It runs the SMTP relay on port 2525 by default, as user `65534` ("nobody"):

```sh
docker run -p 127.0.0.1:2525:2525 -e AWS_REGION=eu-south-1 -e SES_SMTP_ALLOW_UNAUTHENTICATED=true ghcr.io/chialab/ses-smtp-sendmail
```

To use the sendmail mode in your own image, copy the binary as `sendmail`: Docker picks the right architecture automatically.

```dockerfile
COPY --from=ghcr.io/chialab/ses-smtp-sendmail:latest /usr/bin/ses-smtp-sendmail /usr/sbin/sendmail
```

### Linux packages

`.deb`, `.rpm` and `.apk` packages for `amd64`, `arm64` and `armv7` are attached to each release, and install the binary in `/usr/bin`.
They don't install a `/usr/sbin/sendmail` link, so they never clash with an existing MTA.
For example, on amd64:

```sh
# Debian, Ubuntu
curl -fsSLO https://github.com/chialab/ses-smtp-sendmail/releases/latest/download/ses-smtp-sendmail_linux_amd64.deb
sudo dpkg -i ses-smtp-sendmail_linux_amd64.deb

# Fedora, RHEL
sudo rpm -i https://github.com/chialab/ses-smtp-sendmail/releases/latest/download/ses-smtp-sendmail_linux_amd64.rpm

# Alpine (packages aren't signed, see "Verifying artifacts" below)
curl -fsSLO https://github.com/chialab/ses-smtp-sendmail/releases/latest/download/ses-smtp-sendmail_linux_amd64.apk
apk add --allow-untrusted ses-smtp-sendmail_linux_amd64.apk
```

### Pre-built binaries

Download the archive for your platform from the [latest release](https://github.com/chialab/ses-smtp-sendmail/releases/latest): a `.tar.gz` (`.zip` on Windows) with the binary, the license and this README.
For example, on Linux amd64:

```sh
curl -fsSL https://github.com/chialab/ses-smtp-sendmail/releases/latest/download/ses-smtp-sendmail_linux_amd64.tar.gz \
  | tar -xz -C /usr/local/bin ses-smtp-sendmail
```

Checksums are published alongside each release in `checksums.txt`.

### Verifying artifacts

Archives, packages and images come with [build provenance attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations), proving they were built by this repository's release workflow:

```sh
gh attestation verify ses-smtp-sendmail_linux_amd64.tar.gz --repo chialab/ses-smtp-sendmail
gh attestation verify oci://ghcr.io/chialab/ses-smtp-sendmail:latest --repo chialab/ses-smtp-sendmail
```

### From source

```sh
go install github.com/chialab/ses-smtp-sendmail@latest
```

## Usage

```sh
ses-smtp-sendmail smtp [options]                    # SMTP relay
ses-smtp-sendmail sendmail [options] [recipient...] # sendmail
sendmail [options] [recipient...]                   # sendmail, when the binary is named or linked "sendmail"
ses-smtp-sendmail --version
```

Every message is sent as is, as a raw MIME message, through the SES v2 `SendEmail` API.
The `Bcc` header is always removed: Bcc recipients only travel in the envelope, as with any MTA.

### SMTP relay

| Option | Environment variable | Description |
|---|---|---|
| `--listen ADDR` | `SES_SMTP_LISTEN` | Address to listen on (default `:2525`). |
| `--hostname NAME` | `SES_SMTP_HOSTNAME` | Name in the greeting (default: system hostname). |
| `--htpasswd FILE` | `SES_SMTP_HTPASSWD` | Users allowed to send, with bcrypt hashes only. |
| `--tls-cert FILE` | `SES_SMTP_TLS_CERT` | PEM certificate (chain) for STARTTLS. |
| `--tls-key FILE` | `SES_SMTP_TLS_KEY` | PEM private key for STARTTLS. |
| `--allow-unauthenticated` | `SES_SMTP_ALLOW_UNAUTHENTICATED` | Accept mail from anyone who can connect. |
| `--allow-insecure-auth` | `SES_SMTP_ALLOW_INSECURE_AUTH` | Accept passwords without TLS. |
| `--configuration-set NAME` | `SES_SMTP_CONFIGURATION_SET` | [SES configuration set](https://docs.aws.amazon.com/ses/latest/dg/using-configuration-sets.html) for every message. |
| `--log-level LEVEL` | `SES_SMTP_LOG_LEVEL` | `debug`, `info` (default), `warn` or `error`. |

Flags win over environment variables. To avoid running an open relay by mistake, the relay refuses to start:

- without `--htpasswd`, unless `--allow-unauthenticated` is given: do that only on a private network, e.g. a sidecar reachable only by your application;
- with `--htpasswd` but no TLS certificate, unless `--allow-insecure-auth` is given: passwords would travel in clear text.

The users file has one `user:hash` line per user, and only bcrypt hashes are accepted. Create it with Apache's `htpasswd`:

```sh
htpasswd -cB users.htpasswd myapp      # asks for the password
htpasswd -nbB myapp 'P4ssw0rd!'       # or prints the line, to add it yourself
```

Clients authenticate with `AUTH PLAIN` or `AUTH LOGIN`, after `STARTTLS`.
The certificate is read at startup and never generated: restart the relay to load a renewed one.

SES replies map to SMTP replies, so clients know whether to retry:

| SES result | SMTP reply |
|---|---|
| Sent | `250` |
| Rejected (unverified identity, invalid message, suspended account, ...) | `554`: don't retry |
| Throttled, sending paused, SES or network outage | `451`: retry later |

Messages are not queued: the client gets the outcome of the SES call before the transaction ends.
Logs go to stderr, one line per message (sender, number of recipients, size, SES message ID), never with bodies or passwords.
The relay stops on `SIGINT` or `SIGTERM`, after finishing the messages in flight (up to 25 seconds).

A Docker Compose sidecar, with STARTTLS and authentication:

```yaml
services:
  mail:
    image: ghcr.io/chialab/ses-smtp-sendmail
    environment:
      AWS_REGION: eu-south-1
      SES_SMTP_HTPASSWD: /run/secrets/smtp-users
      SES_SMTP_TLS_CERT: /run/secrets/smtp-cert
      SES_SMTP_TLS_KEY: /run/secrets/smtp-key
    secrets: [smtp-users, smtp-cert, smtp-key]
```

The image runs as user `65534`: make sure the secret files are readable by it.

### sendmail

The message is read from stdin. Recipients come from the arguments and, with `-t`, from the `To`, `Cc` and `Bcc` headers.

| Option | Description |
|---|---|
| `-t` | Also send to the `To`, `Cc` and `Bcc` recipients of the message. |
| `-f ADDR`, `-r ADDR` | Envelope sender (default: the address in the `From` header). |
| `-i`, `-oi` | Don't end the message at a line with a single dot. |
| `--configuration-set NAME` | SES configuration set for the message (or `SES_SMTP_CONFIGURATION_SET`). |
| `--version` | Print version and exit. |
| `--help` | Print help and exit. |

For compatibility with existing callers, `-F NAME`, `-B TYPE`, `-N DSN`, `-R RET`, `-V ENVID`, `-bm`, `-o...` and `-v` are accepted and ignored; any other option is an error.
Recipients must be full addresses: local users like `root` aren't rewritten.

#### PHP

PHP's `mail()` runs `sendmail -t -i` by default, so a binary copied as `/usr/sbin/sendmail` works as is.
With the Linux packages, which don't install that link, set it in `php.ini`:

```ini
sendmail_path = "/usr/bin/ses-smtp-sendmail sendmail -t -i"
```

PHP-FPM clears the environment of its workers (`clear_env = yes`), so `AWS_REGION` and friends don't reach sendmail: pass them in the pool configuration, e.g. `env[AWS_REGION] = $AWS_REGION`, or use `clear_env = no`.
Credentials from an ECS task role or an EC2 instance profile need no variables, only the region.

#### cron

cron mails the output of each job by running `/usr/sbin/sendmail`, so copy or link the binary there.
Recipients and sender must be full addresses, and the sender a [verified SES identity](https://docs.aws.amazon.com/ses/latest/dg/creating-identities.html):

```crontab
MAILTO=ops@example.com
MAILFROM=cron@example.com
0 3 * * * /usr/local/bin/backup
```

`MAILFROM` is supported by cronie (Fedora, RHEL, Alpine's `cronie` package) and other implementations: check `man 5 crontab`. Without it, cron writes `From: root` and SES rejects the message.
Depending on the implementation, sendmail may get the cron daemon's environment instead of the crontab's: make sure `AWS_REGION` is set for the daemon.

The exit codes follow `sysexits.h`, as callers of sendmail expect:

| Situation | Exit code |
|---|---|
| Sent | 0 |
| Invalid options or recipients | 64 |
| Invalid message, or no recipients | 65 |
| Rejected by SES: don't retry | 69 |
| Temporary failure: retry later | 75 |
| AWS configuration missing (e.g. no region) | 78 |

The SMTP relay exits with 1 if it can't start or stops with an error, and 2 for invalid options.

### Credentials and region

There are no options for credentials or region on purpose: they are resolved by the [AWS SDK for Go](https://docs.aws.amazon.com/sdkref/latest/guide/standardized-credentials.html) as for the AWS CLI.
The most common environment variables are:

- `AWS_REGION` (or `AWS_DEFAULT_REGION`)
- `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and optionally `AWS_SESSION_TOKEN`
- `AWS_PROFILE`, with the shared `~/.aws/config` and `~/.aws/credentials` files
- `AWS_ROLE_ARN` and `AWS_WEB_IDENTITY_TOKEN_FILE`, e.g. with EKS IAM roles for service accounts

Without any of these, the ECS task role or the EC2 instance profile are used.

### IAM policy

The identity needs `ses:SendEmail` on the identities it sends from, plus the configuration set if you use one.
Restrict senders and recipients with [condition keys](https://docs.aws.amazon.com/ses/latest/dg/control-user-access.html) instead of yet another allowlist:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "ses:SendEmail",
      "Resource": "*",
      "Condition": {
        "StringEquals": { "ses:FromAddress": "noreply@example.com" },
        "ForAllValues:StringLike": { "ses:Recipients": ["*@example.com"] }
      }
    }
  ]
}
```

### Not supported

On purpose or for now: `--profile`/`--region` flags (use the environment), implicit TLS (SMTPS, port 465), reloading certificates without a restart, queueing and retrying messages, rewriting local recipients like `root`.

## Security

Anyone who can reach the SMTP relay and authenticate can send mail as any identity your AWS credentials allow: keep it on a private network, require authentication with TLS, and restrict senders and recipients in the IAM policy.

To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Contributing

Contributions are welcome! See [CONTRIBUTING.md](CONTRIBUTING.md) to get started.

## License

[MIT](LICENSE) © Chialab
