# WhatsApp Procurement Bot — Demo Design

Date: 2026-12-03 · Status: draft for approval · Deadline: working demo by 2026-12-04

## Intent

An AI chat that today lives on a website must move to WhatsApp. Staff send the bot
requests in plain Romanian ("vreau 30 de căști pe șantierul X"); a backend validates
them against stock, asks the accountant for purchase approval when stock is short, and
reports back to the requester. This repo is a **dummy end-to-end demo** that proves the
flow, the WhatsApp integration, and the anti-impersonation story. Tomorrow the user
takes the repo and wires it to real systems (real AI, real inventory), so seams for
those replacements matter more than polish.

## Goals

1. Full flow works end-to-end:
   - Site manager: "vreau 30 de căști pe șantierul X"
   - Bot → stock service (dummy): 15 in stock
   - Bot → site manager: "Avem pe stoc 15 căști. Pentru restul de 15 așteptăm aprobarea de achiziție."
   - Bot → accountant: interactive message "Trebuie cumpărate 15 căști pentru șantierul X (cerere #12, Ion). Ești de acord?" with buttons **Aprob / Resping**
   - Accountant taps Aprob → bot → site manager: "Cele 30 de căști vor ajunge la dvs. în decurs de ~N zile."
   - Resping → site manager is told the 15 in stock are coming, the rest was rejected.
   - Fully in stock → no approval, direct confirmation + ETA. Zero stock → whole quantity goes to approval.
2. Runs **without Meta credentials** via a built-in web simulator (three phone panes:
   site manager, accountant, and a second site manager or unknown number), so the demo
   cannot be blocked by Meta account setup or template approval.
3. Runs **on real WhatsApp** (Meta Cloud API, test number) when credentials are set.
4. No impersonation: only whitelisted numbers act, only the accountant can approve.
5. The 24-hour customer-service-window trap is documented thoroughly (Romanian),
   with workarounds, and the demo implements the main workaround.
6. Deployable on contabo-vps as a Docker container behind the existing nginx +
   Cloudflare setup at `whatsapp-demo.mario-theodor.ro`.

## Non-goals

- Real LLM. The "AI" is a rule-based Romanian parser behind an interface.
- Real inventory/ERP or real purchasing. Stock service is a dummy HTTP endpoint.
- Meta business verification, display-name approval, production phone number.
- Multi-tenant, i18n, polished UI.

## Anti-goals (fails even if it works)

- Simulator endpoints reachable publicly without auth: anyone could "send as" the
  accountant and approve purchases. The simulator must be behind basic auth and
  switchable off (`SIM_ENABLED=false`).
- Any unofficial WhatsApp client library (whatsmeow etc.). ToS violation, ban risk.
- Secrets committed to the repo.
- Business logic coupled to the transport (must be identical for simulator and Meta).

## Constraints

- Go (local toolchain 1.26). Prefer stdlib (`net/http`, `html/template`, `embed`);
  allowed deps: a pure-Go SQLite driver (`modernc.org/sqlite`), a YAML parser if used.
- Meta test number: max 5 verified recipients, only `hello_world` template pre-approved.
  Messages to non-listed numbers fail with error 131030.
- Free-form/interactive messages only inside 24h of the user's last inbound message;
  outside it, only approved templates. Since 2026-10-01 messages in the window are
  billed too (1,000 service messages/month free per number) — re-check Meta's live
  pricing page; sources conflict.
- VPS: nginx terminates TLS (Cloudflare origin cert, proxied DNS); apps are Docker
  containers bound to `127.0.0.1:<port>`; `sm add` publishes a subdomain (DNS + nginx +
  hub). Port 3014 is free.

## Approaches

- **A. Meta Cloud API direct + web simulator — chosen.** One Go service, transport
  adapters (`meta`, `sim`) behind one interface. Demo never blocked by Meta setup;
  same code path on real WhatsApp.
- B. Twilio WhatsApp Sandbox — faster setup, but an extra vendor, sandbox join expires,
  and a later migration to Meta anyway. Rejected.
- C. whatsmeow (unofficial, links a normal number as WhatsApp Web) — no 24h window at
  all, but violates WhatsApp ToS and risks a ban. Rejected; documented as "why not".

## Design

### Components

- **Transport interface** — `Send(ctx, to, OutboundMessage) error` where OutboundMessage
  is text, interactive buttons (id + title, max 3), or template (name, lang, params).
  - `meta` adapter: Graph API `POST /{phone-number-id}/messages`; webhook
    `GET /webhook` (hub.mode/verify_token/challenge) and `POST /webhook` with
    **mandatory `X-Hub-Signature-256` HMAC-SHA256 check over the raw body using the
    App Secret**, constant-time compare; reject on mismatch. Parses `messages[]` of
    type `text` and `interactive.button_reply`; ignores `statuses[]` except logging.
    Responds 200 fast; processing must be idempotent on message id (Meta retries).
  - `sim` adapter: inbound via `POST /sim/send` (from-number + text or button id);
    outbound pushed to the browser via SSE. Behind basic auth.
- **Identity** — `users.yaml` (path via env) maps E.164 number → name, role
  (`site_manager` with default site, or `accountant`). Each user has a `channel` field
  (`whatsapp` | `sim`, default `whatsapp` when Meta is configured) — the outbound router
  uses it, so in `MODE=both` e.g. the accountant can be on a real phone while a second
  site manager is simulated. Window/queue state is per number. Unknown numbers get one
  polite refusal and are logged; nothing else happens. If several accountants exist,
  all receive the approval request; the first tap wins, the others are told who decided
  (builder call). Button replies carrying an approval
  are accepted only from a number with role `accountant`.
- **Intent parser** (interface `Parser`) — rule-based Romanian: quantity (digits, plus
  common number words up to ~20), item from a small catalog with synonyms and
  diacritic-insensitive matching (căști/casti/cască, mănuși, veste reflectorizante,
  saci ciment…), site from "șantier(ul) X" or the user's default site. Missing pieces
  → ask a follow-up question; conversation state remembers the partial request.
  Also: "status" / "cererile mele" lists the user's requests.
  *Seam (builder call):* the replaceable unit is an `Assistant` interface that owns the
  conversation turn — input (user, text, conversation state), output either a complete
  structured request (item, qty, site), a command (status), or reply text (follow-up
  question). The rule-based parser and its follow-up/partial-state logic live behind it,
  so a real LLM that runs the conversation itself can replace it without touching the
  workflow.
- **Stock service** — HTTP client to `STOCK_URL`; default points at a dummy endpoint in
  the same binary (`GET /dummy/stock?item=…`, `POST /dummy/stock/reserve`) seeded from
  a JSON/YAML file (e.g. căști: 15). Code depends on a Go `StockService` interface
  (`Check(item)`, `Reserve(item, qty, requestID)`); the HTTP client is one
  implementation, so a real inventory with a different API gets its own adapter.
- **Workflow** — request states: `received → reserved` (fully in stock) or
  `→ awaiting_approval → approved | rejected → closed`. ETA dummy: in-stock part
  `ETA_STOCK_DAYS` (2), purchased part `ETA_PURCHASE_DAYS` (5); approved message quotes
  the max. Approval is idempotent (second tap: "deja aprobat").
- **Messaging window manager** — records last inbound timestamp per number. On send:
  - window open → send as is;
  - window closed → if a template is configured for this message kind
    (`TPL_APPROVAL`, `TPL_UPDATE`), send the template; otherwise **queue** the message,
    send the `hello_world` template (or the configured "ping" template) as a nudge, and
    flush the queue when that user next writes anything (which opens the window).
  - Queue and window state visible in the dashboard.
  This is the demo's implemented workaround; others are documented only.
- **Storage** — SQLite file (users' last-inbound, requests, outbound queue, processed
  message ids). Volume-mounted in Docker.
- **Web UI** (embedded, plain HTML/JS, basic auth) —
  `/` dashboard: requests with state, stock levels, outbound queue, per-user window
  status, last webhook events. `/sim`: three phone-like chat panes, buttons rendered
  clickable. Also a "simulate 25h passing" control for a user, to demo the window trap.

### Templates

Approval template (category utility, ro): body with variables {{1}} requester,
{{2}} qty, {{3}} item, {{4}} site, {{5}} request id; quick-reply buttons Aprob / Resping
whose payload is `approve:<id>` / `reject:<id>`. Update template: {{1}} message text
summary. They will be created in WhatsApp Manager during the browser setup session;
if they are not approved (or not usable from the test number) in time, the queue +
`hello_world` nudge path covers the demo.

### Config (env, `.env.example` committed)

`MODE` (`sim`|`meta`|`both`), `PORT`, `BASIC_AUTH_USER/PASS`, `SIM_ENABLED`,
`META_ACCESS_TOKEN`, `META_PHONE_NUMBER_ID`, `META_APP_SECRET`, `META_VERIFY_TOKEN`,
`META_API_VERSION`, `TPL_PING`, `TPL_APPROVAL`, `TPL_UPDATE`, `USERS_FILE`,
`STOCK_URL`, `DB_PATH`, `ETA_STOCK_DAYS`, `ETA_PURCHASE_DAYS`.
`both` = real WhatsApp plus simulator side by side (same logic, same DB).

### Documentation (Romanian, in repo)

- `README.md` — what it is, run locally (`go run`, Docker), Meta account setup step by
  step (developer account → app → WhatsApp → test number → add recipients → app secret
  → permanent system-user token → webhook URL + verify token + subscribe `messages`),
  deploy to VPS with `sm add`, demo script.
- `docs/whatsapp-fereastra-24h.md` — the trap in depth: what the window is, who it
  affects in this flow (accountant **and** requester when approval takes >24h),
  templates (categories, approval, buttons in templates, variables), pricing state as of
  2026-12 with sources and a "verify before relying" note, test-number limits, and
  workarounds ranked: approved utility templates (the real fix); queue + nudge (what the
  demo does); fallback channel (email/SMS/web approval link signed with a token);
  keeping windows warm (fragile); Click-to-WhatsApp entry windows (not applicable);
  unofficial clients (no). Plus what changes for production.
- `docs/securitate.md` — anti-impersonation: signature verification, whitelist/roles,
  approval only from accountant, idempotency, simulator lockdown, residual risks
  (stolen/unlocked phone, SIM swap, shared phones) and mitigations (PIN for amounts over
  a threshold, approval expiry, audit log).

### Deploy

Multi-stage Dockerfile (static binary, distroless/alpine), `docker-compose.yml` binding
`127.0.0.1:3014:8080`, volume for SQLite, `.env` on server only. Publish with
`sm add` for `whatsapp-demo.mario-theodor.ro`. Deploy to the VPS happens only after the
user confirms.

### Tests

Unit tests: parser (Romanian phrasings, diacritics, missing fields), webhook signature
(valid/invalid/missing), workflow transitions incl. full/partial/zero stock and
reject, approval from non-accountant refused, idempotent duplicate webhook, window
manager (open/closed/queue/flush). One end-to-end test driving the `sim` transport
through the whole flow.

## Left to the builder

Package layout, Graph API version default, exact Romanian copy of bot messages, CSS,
catalog contents, how SSE is wired, logging format.
