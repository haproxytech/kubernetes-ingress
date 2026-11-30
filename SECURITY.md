# Security Policy

This policy covers the HAProxy Kubernetes Ingress Controller and its container image.
HAProxy itself is a separate project; report issues in HAProxy core to [security@haproxy.org](mailto:security@haproxy.org).

## Supported Versions

A version gets security fixes until its EOL month has passed.
EOL dates are listed in [lifecycle](documentation/lifecycle.md).

## Reporting a Vulnerability

Do **not** open a public issue for security vulnerabilities.
Report them by email to [security@haproxy.com](mailto:security@haproxy.com).
Bugs that are not security issues belong in public issues.

Include in your report:

- a description of the issue and its impact
- the affected controller version
- steps to reproduce, ideally a minimal proof of concept

Redact secrets, tokens, and customer data; use placeholders.

## AI Disclosure

If an AI harness or agent was used to find the issue, say so in your report.
Include the harness or agent name, the model, and the effort setting.
