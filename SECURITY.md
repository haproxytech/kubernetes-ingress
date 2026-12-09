# Security Policy

This policy covers the HAProxy Kubernetes Ingress Controller and its container image.
HAProxy itself is a separate project with its own [security guidelines](https://github.com/haproxy/haproxy/blob/master/doc/security.txt).
Report issues in HAProxy core as those guidelines describe, not to the address below.

## Supported Versions

A version gets security fixes until its EOL month has passed.
EOL dates are listed in [lifecycle](documentation/lifecycle.md).
Report issues only against the latest release of a supported branch.

## Before You Report

1. Confirm that the issue exists in the latest release of a supported branch.
2. If you cannot test the latest release, check its changelog and repository history for a fix.
3. If the issue is already fixed, upgrade instead of reporting it.
4. If the issue does not need privacy, open a public issue instead.

Reports for issues already fixed in current releases may be ignored.

## Reporting a Vulnerability

Do **not** open a public issue for security vulnerabilities.
Report them by email to security@haproxy.com.
Use a valid email address and answer follow-up questions promptly.
Reports from unresponsive reporters are dropped.

Include in your report:

- a description of the issue and its impact
- the affected controller version
- who the attacker is and what they control
- what the attacker gains from a successful attack
- the conditions the attack requires, such as specific settings or versions
- steps to reproduce, ideally a minimal proof of concept
- a tested patch, if you have one

Redact secrets, tokens, and customer data; use placeholders.

## Report Format

- Send one email per report.
- Wait for a response before you send another report.
- If you have several findings, send the strongest one and mention how many others you have.
- Write in plain text or markdown, with lines wrapped at 72 to 80 columns.
- Do not use HTML or other markup.
- Paste configurations, logs, and reproducers inline instead of linking to external sites.
- Do not attach binary files such as archives or PDFs.
- Attach small text files, such as a patch, only when they are clearer kept separate.

## AI Disclosure

If an AI harness or agent was used to find the issue, say so in your report.
Include the harness or agent name, the model, and the effort setting.
Findings produced with AI must include a working reproducer.
