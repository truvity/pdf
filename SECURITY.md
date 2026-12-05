# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in the renderer, the HTTP API or the
Lambda packaging, please report it responsibly.

**Do NOT open a public GitHub issue for security vulnerabilities.**

Instead, please email security@truvity.com with:

- Description of the vulnerability
- Steps to reproduce
- Impact assessment
- Suggested fix (if any)

We will acknowledge receipt within 48 hours and provide a timeline for resolution.

## What is in scope

- A way for rendered HTML (script, CSS, fonts, redirects, WebSockets) to
  reach the network or read anything outside its own bundle.
- A way for an API caller to read, replace or delete another caller's
  objects, or to make the service touch anything but its own bucket: the
  service makes no other outbound request.
- A pre-signed URL that accepts bytes other than the ones whose size and
  SHA-256 it was issued for, or that outlives its lifetime.
- Request content (HTML, hashes, PDF bytes) or pre-signed-URL query strings
  reaching a log line or an error message.
- A bundle (zip) that escapes its virtual origin or exhausts memory or disk
  past the configured caps.
