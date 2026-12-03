# Security: anti-impersonation

The core risk of a bot that triggers purchases is someone acting as the accountant. This
document lists each threat, the control, and the code that implements it.

## Threat map

| Threat | Control | Code |
|---|---|---|
| Forged webhook POST ("accountant approved") sent by anyone on the internet | Mandatory `X-Hub-Signature-256` check: HMAC-SHA256 over the raw body with `META_APP_SECRET`, constant-time compare. Missing or wrong header returns 401 and the handler is never called | `internal/transport/meta/webhook.go` (`VerifySignature`, `NewWebhook`) |
| Webhook endpoint hijack at subscription time | GET verification answers the challenge only if `hub.verify_token` matches `META_VERIFY_TOKEN`, else 403 | `internal/transport/meta/webhook.go` |
| Unknown number messages the bot | Not in the directory: one polite refusal per phone per process, event `unauthorized` logged, nothing else happens | `internal/workflow/engine.go`, `internal/users/users.go` |
| Whitelisted site manager forges a button reply | Buttons are accepted only as `InButton` from real button types; the user must have role `accountant`, else "Doar contabilitatea poate aproba achiziții." and event `forbidden_approval` | `internal/workflow/engine.go`, parsing in `internal/transport/meta/webhook.go` |
| Whitelisted site manager types `approve:<id>` / `reject:<id>` as text | Text that parses as a button payload is refused before it reaches the assistant: same reply "Doar contabilitatea poate aproba achiziții." and event `forbidden_approval` | `internal/workflow/engine.go` (`handleText`) |
| Accountant typing "aprob" as plain text | Text from accountants only returns help. Approval happens only via button payloads | `internal/workflow/engine.go` |
| Double approval / conflicting decisions / Meta retries | Atomic decision only from `awaiting_approval` (`DecideRequest`); duplicate message ids ignored (`MarkProcessed`); second tapper is told who decided | `internal/store/store.go`, `internal/workflow/engine.go` |
| Public simulator lets anyone "send as" the accountant | Basic auth on every route except `/webhook`, `/healthz`, the data-free landing page `/` and `/static/` assets; `SIM_ENABLED=false` removes the simulator; config refuses to start with an empty `BASIC_AUTH_PASS` while the simulator is on | `internal/web/web.go`, `internal/config/config.go` |
| Simulator used to impersonate a real WhatsApp user (e.g. the accountant on a real phone in `MODE=both`) | Outside `MODE=sim`, `/sim/api/send` from a directory user whose channel is `whatsapp` returns 403 ("this number is a real WhatsApp user; it cannot be simulated"). Unknown numbers stay allowed (they only get the unauthorized reply). In `MODE=sim` every user is simulated by design | `internal/web/web.go` (`simulable`) |
| Cross-site request forgery: another site makes the browser POST with cached basic-auth credentials (approve via `/sim/api/send`, close windows via `/api/age`) | Every non-GET request behind auth must be `Content-Type: application/json` (a plain HTML form cannot send it without a CORS preflight), must not carry `Sec-Fetch-Site: cross-site`, and its `Origin`, when present, must match the `Host`. Otherwise 403 | `internal/web/web.go` (`sameOrigin`) |
| Clickjacking: dashboard or simulator framed by another site to trick a click on Aprob or +25h | HTML pages send `X-Frame-Options: DENY` and `Content-Security-Policy: frame-ancestors 'none'` | `internal/web/web.go` (`page`) |
| Late or replayed webhook shrinking a user's window | The stored last-inbound time never moves backwards; only the dashboard's +25h action (behind auth and the CSRF guard) can set an older time | `internal/store/store.go` (`SetLastInbound`, `ForceLastInbound`) |
| Dummy stock endpoint abused to change stock | `/dummy/stock/*` accepts loopback callers only (403 otherwise) | `internal/stock/dummy.go` |
| Secrets in the repo | `.env`, `users.yaml`, `stock.yaml`, `data/` are gitignored; only `*.example` files are committed | `.gitignore` |
| Missing Meta secrets in a live mode | `MODE=meta` or `both` fails at startup without token, phone id, app secret and verify token | `internal/config/config.go` |
| Unofficial client / ToS ban | Only the official Cloud API is used. No whatsmeow-style libraries | `internal/transport/meta/client.go`, `go.mod` |

Business logic is shared between simulator and Meta, so the role and idempotency checks
apply to both. The identity check always uses the number WhatsApp reports (`messages[].from`),
which a user cannot choose.

## Why the signature check matters

The webhook URL is public. Without the signature, anyone who learns it can POST a payload
claiming to be the accountant's number with `button.payload = approve:12`. The HMAC proves
the payload came from Meta. Only Meta and you know `META_APP_SECRET`. Keep it out of logs
and chat, and rotate it if it leaks (App settings > Basic).

Verification must run over the raw bytes, before JSON parsing. Do not re-serialize.

## Residual risks

These are not solved by the code. The identity is "whoever controls that WhatsApp account".

| Risk | Notes |
|---|---|
| Stolen or unlocked phone | The thief can tap Aprob. WhatsApp itself has no extra gate |
| SIM swap / WhatsApp account takeover | The attacker receives the registration code and becomes the accountant |
| Shared phones or shared accounts | Approvals cannot be attributed to a person |
| Compromised `BASIC_AUTH_PASS` | Allows use of the simulator, which sends as any simulated or unknown number (and as every user in `MODE=sim`). Keep the simulator off in production |
| Silent delivery failure | Meta usually reports `131047` (window closed) asynchronously in the webhook's `statuses[].errors`, after the send call succeeded. The demo decides with its own 24h clock, logs failed statuses as `delivery_failed` dashboard events, and uses the synchronous `IsWindowClosed` check only as a fallback. A failed approval or ETA is not retried; see [whatsapp-24h-window.md](whatsapp-24h-window.md) |
| Leaked access token or app secret | Allows sending as the bot, or forging webhooks respectively |
| Social engineering of the accountant | The bot is correct but the approval is tricked. Show amounts and requester clearly |

## Mitigations to add for production

1. **PIN above a threshold.** For requests over an amount limit, require the accountant to reply with a PIN or a one-time code instead of a single tap. Store only a hash. Rate-limit attempts.
2. **Approval expiry.** Reject taps on requests older than N hours or days. The button payload carries only the id, so check age server-side (`CreatedAt`).
3. **Audit log.** Persist who approved what, from which number, when, and the message id. The demo records `DecidedBy` and events (`store.LogEvent`); production should make this append-only and exportable.
4. **Out-of-band approval for large amounts.** A signed, expiring link (see the fallback channel in [whatsapp-24h-window.md](whatsapp-24h-window.md)) behind real login or SSO.
5. **Two-person rule** for very large purchases: require two distinct accountants.
6. **Secrets handling.** Store tokens in the platform secret store, use a system-user token with the minimum scopes, rotate on staff changes.
7. **Network.** Terminate TLS at nginx, keep the container on `127.0.0.1`, and consider restricting `/webhook` to Meta's published IP ranges as defense in depth (the signature remains the real control).
8. **Rate limiting** on the webhook and on unknown-number replies, to limit abuse and cost (replies in the window are billed, see the 24h doc).

## Verification

The controls above are pinned by tests: signature valid/invalid/missing, unsigned POST
returns 401, forged approval from a site manager (button or typed text) is refused,
duplicate message ids create no second request, second accountant gets "deja aprobată",
unknown numbers get one refusal, the simulator refuses real WhatsApp users, cross-site
POSTs get 403, pages deny framing, and the last-inbound time never moves backwards.
Run `go test ./...`.
