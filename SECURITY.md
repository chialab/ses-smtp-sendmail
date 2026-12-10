# Security Policy

## Supported versions

Only the latest release receives security fixes.

## Reporting a vulnerability

Please **do not** open a public issue for security problems.
Instead, use GitHub's [private vulnerability reporting](https://github.com/chialab/ses-smtp-sendmail/security/advisories/new), or write to [security-notices@chialab.it](mailto:security-notices@chialab.it).

Include as much detail as you can: affected version, steps to reproduce, and impact.
We'll acknowledge your report as soon as possible and keep you posted on the fix.

## Don't run an open relay

Anyone who can reach the SMTP relay and authenticate can send mail as any identity the AWS credentials allow.
Keep the port on a private network, require authentication (`--htpasswd`) with TLS, and restrict senders and recipients in the IAM policy.
Never paste passwords, htpasswd files or AWS credentials in issues or logs.
