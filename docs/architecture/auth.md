# Authentication, permissions and secrets

Code: `internal/auth`, `internal/secrets`, `internal/settings`.

## Authentication and permissions

- Passwords: argon2id (m=64 MiB, t=3, p=2). Optional TOTP (RFC 6238). Sessions
  of 256 bits stored as SHA-256, cookie `__Host-farranest_session` (`HttpOnly;
  Secure; SameSite=Strict; Path=/`). CSRF token per session in
  `X-Farranest-CSRF`, required on every non-GET/HEAD request with a session.
  `FARRANEST_COOKIE_SECURE=false` exists for plain-HTTP testing; the bootstrap
  warns when cookies cannot work.
- Login throttling per user and IP with exponential lockout.
- Optional OIDC (code + PKCE; `settings.auth.oidc.knownOnly` refuses identities
  without an account, and is true only on installs that had no saved settings
  when it appeared) and trusted-header sign-in from a reverse proxy
  (`settings.auth.proxy`: header, trusted IP and an optional sealed secret the
  proxy sends in `X-Farranest-Proxy-Secret`). `FARRANEST_TRUSTED_PROXIES`
  (IPs or CIDRs) says whose `X-Forwarded-For` is believed for the client IP
  used by throttling and the audit.
- **Scopes**: `read`, `logs`, `restart`, `update`, `destructive`, `admin`. A
  web session and an API key are evaluated the same way: each route declares
  its scopes and the guard compares them with the actor's. Users have their own
  scopes; roles are only templates (`admin` = all six, `viewer` = `read`).
  `restart` and `destructive` never go together by default: granting both
  needs `allowRestartWithDestructive: true` (else 400
  `restart_destructive_together`).
- **API keys**: `Authorization: Bearer farranest_<prefix>_<secret>`; only the
  SHA-256 is stored and the token is shown once. Keys use no cookies and no
  CSRF, may expire, and record `lastUsedAt`.
- **Person-only routes** (`Route.PersonOnly`): the account, users and API
  keys, settings writes, discovery providers, update policies, autopilot
  policy, AI connections, the chat, the Kuma import, machine enrollment and
  approval, undo from the audit. A key cannot reach them whatever its scopes.
  Approval decisions authenticate inside (a person's session, or an ntfy
  button token).
- Audit entries carry `actorKind` (`user`, `apikey`, `system`) and `actor`.
  Undo from the audit is person-only; 409 `not_undoable` or `superseded`. Undoing
  a skipped version is refused if another one was skipped since. The
  chat counts as the person: `undo_change` is `PersonOnly` in `mcp.Tools`, so keys
  and agents neither see it nor can call it. `GET /audit` filters by `id`, `target`
  (one thing, or a kind: `monitor`), `action` (one, or a family), `q`, `since` and `until`.

## Secrets and browser headers

- **Secrets at rest** (ntfy tokens, webhook secrets, shoutrrr URLs, AI keys,
  the OIDC and proxy secrets, registry and forge credentials, the Proxmox VE token secret, HTTP monitors' passwords,
  tokens and secret headers) are sealed with AES-256-GCM
  (`internal/secrets`) with a key derived by argon2id from
  `FARRANEST_SECRET_KEY` (or `_FILE`), 32 bytes recommended, and the field
  name as additional data. At start, `resealSecrets` checks the key against
  the hub's agent identity (a wrong key stops the hub), reseals `v1:` values
  and those of `FARRANEST_SECRET_KEY_PREVIOUS`, and moves credentials found in
  HTTP monitor addresses to sealed basic auth. The API never returns them, only `hasX: true`. restic passwords never
  leave their machine. Compose secrets shown to the AI are masked by value and
  by name.
- **Browser**: strict CSP (`default-src 'self'`, no inline scripts or styles,
  `frame-ancestors 'none'`, `object-src 'none'`), `nosniff`, `X-Frame-Options:
  DENY`, `Referrer-Policy: no-referrer`, `__Host-` session cookie,
  `SameSite=Strict`, CSRF header.
