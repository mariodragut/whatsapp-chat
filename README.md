# WhatsApp Procurement Bot (demo)

A Go service that proves an end-to-end procurement flow over WhatsApp. A site manager
asks for items in plain Romanian, the bot checks stock, the accountant approves the
purchase with buttons when stock is short, and the site manager gets an ETA.

The "AI" is a rule-based Romanian parser and the inventory is a dummy HTTP endpoint.
Both sit behind interfaces so they can be replaced with real systems (see
[Moving to production](#moving-to-production--replacing-the-dummies)).

- Runs without Meta credentials through a built-in web simulator (`MODE=sim`).
- Runs on real WhatsApp through the official Meta Cloud API (`MODE=meta`), or both side by side (`MODE=both`).
- Business logic is identical for both transports. Only the adapters differ.
- Further reading: [docs/whatsapp-24h-window.md](docs/whatsapp-24h-window.md) (the 24-hour window trap) and [docs/security.md](docs/security.md).

## The flow

1. Site manager: "vreau 30 de căști pe șantierul Pipera".
2. Bot checks stock (15 available) and replies: "Avem pe stoc 15 căști. Pentru încă 15 căști așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)"
3. Each accountant gets an interactive message with buttons **Aprob / Resping**: "🛒 Cerere #1 de la Ion Popescu (șantier Pipera): trebuie cumpărate 15 căști (15 sunt pe stoc). Sunteți de acord?"
4. The accountant taps **Aprob** and gets "Decizia a fost transmisă către Ion Popescu."
5. The site manager gets "✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile."
6. The other accountants are told who decided ("Cererea #1 a fost aprobată de Ana Georgescu."). The first tap wins; a later tap gets "Cererea #1 a fost deja aprobată de Ana Georgescu."

Fully in stock: no approval, direct confirmation with ETA. Zero stock: the whole quantity goes to approval.
Reject: the requester is told the in-stock part is coming and the rest was rejected.

## Run locally

Requires Go 1.26.

```sh
cp .env.example .env            # set BASIC_AUTH_PASS at least
cp users.example.yaml users.yaml
cp stock.example.yaml stock.yaml
set -a; . ./.env; set +a        # or export the variables your own way
go run ./cmd/server
```

Open `http://localhost:8080/dashboard` (dashboard) and `http://localhost:8080/sim` (simulator);
both ask for the basic auth credentials. With `MODE=sim`, users configured for the
`whatsapp` channel are routed to the simulator too, so no Meta setup is needed.

### Docker

```sh
mkdir -p data && sudo chown 65532:65532 data
cp stock.example.yaml stock.yaml && cp users.example.yaml users.yaml && chmod 644 users.yaml stock.yaml
cp .env.example .env && chmod 600 .env    # set BASIC_AUTH_PASS
docker compose up -d --build
```

The container listens on 8080 and is published as `127.0.0.1:3014:8080`. SQLite lives in
`./data` (mounted volume). See [Deploy to the VPS](#deploy-to-the-vps) for why the
`data` ownership and the file copies must come before `docker compose up`.

## Configuration

All settings are environment variables (see `.env.example`).

| Variable | Default | Purpose |
|---|---|---|
| `MODE` | `sim` | `sim`, `meta` or `both`. `meta`/`both` require the four `META_*` secrets below |
| `PORT` | `8080` | HTTP listen port inside the container |
| `BASIC_AUTH_USER` | `admin` | Basic auth user for dashboard and simulator |
| `BASIC_AUTH_PASS` | none | Basic auth password. Required while `SIM_ENABLED=true` |
| `SIM_ENABLED` | `true` | Enables `/sim` and its API. Set `false` on any public deployment that does not need it |
| `META_ACCESS_TOKEN` | none | Cloud API token (use the permanent system-user token) |
| `META_PHONE_NUMBER_ID` | none | Phone number ID from WhatsApp > API Setup |
| `META_APP_SECRET` | none | App Secret, used to verify `X-Hub-Signature-256` on the webhook |
| `META_VERIFY_TOKEN` | none | Any string you choose. Meta echoes it during webhook verification |
| `META_API_VERSION` | `v23.0` | Graph API version in the request path |
| `TPL_PING` | `hello_world` | Template used as a nudge outside the 24h window (sent in `en_US`) |
| `TPL_APPROVAL` | none | Approved template name for approval requests. Empty means queue + ping |
| `TPL_UPDATE` | none | Approved template name for status updates. Empty means queue + ping |
| `TPL_LANG` | `ro` | Language code of the approval and update templates |
| `USERS_FILE` | `users.yaml` | Users directory (gitignored) |
| `STOCK_FILE` | `stock.yaml` | Seed levels for the dummy stock endpoint |
| `STOCK_URL` | `http://127.0.0.1:8080/dummy/stock` | Base URL of the stock service |
| `DB_PATH` | `data/demo.db` | SQLite file |
| `ETA_STOCK_DAYS` | `2` | ETA for the in-stock part |
| `ETA_PURCHASE_DAYS` | `5` | ETA for the purchased part. The approval message quotes the max of the two |
| `WINDOW_HOURS` | `24` | Window length since the user's last inbound message |

`.env.example` ships `TPL_APPROVAL` and `TPL_UPDATE` blank, so out-of-window messages use
the queue + `hello_world` nudge path. Once Meta has approved the templates described in
the 24h doc, set them (suggested names: `approval_request`, `request_update`).

`users.yaml` maps each phone number to a name, a role (`site_manager` with a default
`site`, or `accountant`) and an optional `channel` (`whatsapp` or `sim`). In `MODE=both`
this lets, for example, the accountant use a real phone while a second site manager is simulated.

## Meta account setup (test number)

1. Go to developers.facebook.com and register as a developer.
2. My Apps > Create App. Use case: "Connect with customers through WhatsApp".
3. Create or select a Business portfolio when asked.
4. In the app, open WhatsApp > API Setup. Note:
   - the test phone number and its **Phone number ID** (`META_PHONE_NUMBER_ID`);
   - the **WhatsApp Business Account ID**;
   - the temporary token (valid 24h, good for a first test only).
5. Under "To", add up to **5 recipient numbers**. Each is verified with a code sent over WhatsApp.
6. Send the pre-approved `hello_world` template from the console to confirm the path works.
7. App settings > Basic > show **App Secret** (`META_APP_SECRET`).
8. Business Settings > Users > System Users: create a system user, assign the app and
   generate a permanent token with `whatsapp_business_messaging` and
   `whatsapp_business_management` (`META_ACCESS_TOKEN`).
9. WhatsApp > Configuration > Webhook: callback URL `https://whatsapp-demo.mario-theodor.ro/webhook`,
   verify token = the value of `META_VERIFY_TOKEN`. Verify and save.
10. Subscribe to the `messages` field.
11. Set `MODE=meta` (or `both`) and restart. Message the test number from a listed phone.

Test-number limits: only the 5 listed recipients work (anyone else fails with error
131030), and only `hello_world` is pre-approved. Custom templates need to be created and
approved in WhatsApp Manager; see [docs/whatsapp-24h-window.md](docs/whatsapp-24h-window.md).

## Deploy to the VPS

The VPS runs nginx behind Cloudflare; apps run as Docker containers bound to `127.0.0.1`.

1. Copy the repo to `/var/www/whatsapp-demo` on the VPS (the VPS convention for apps).
2. Prepare the host files, before the first `docker compose up`:

   ```sh
   cd /var/www/whatsapp-demo
   mkdir -p data && chown 65532:65532 data && cp stock.example.yaml stock.yaml && cp users.example.yaml users.yaml && chmod 644 users.yaml stock.yaml && cp .env.example .env && chmod 600 .env
   ```

   Why: the image is distroless and runs as uid `65532`, not root, so it can only write
   the SQLite file if it owns `data/`, and it can only read the bind-mounted
   `users.yaml`/`stock.yaml` if they are world-readable. If a bind-mount source such as
   `users.yaml` does not exist, Docker silently creates a root-owned **directory** with
   that name and the server fails to start. `.env` holds secrets and is read by Docker
   Compose on the host, not by the container, so it stays `600`.
3. Edit `.env` (start with `MODE=sim` and a random `BASIC_AUTH_PASS`) and `users.yaml`
   (real names and numbers). Neither is committed.
4. `docker compose up -d --build`.
5. Publish it with the site manager:
   `sm add whatsapp-demo 3014 --container whatsapp-demo --title "WhatsApp demo"`.
6. Check `curl https://whatsapp-demo.mario-theodor.ro/healthz` returns 200.
7. After Meta is configured, switch `MODE=both`, then `docker compose up -d` again.

If Meta's webhook verification or deliveries fail while `/healthz` works, check Cloudflare:
Bot Fight Mode or a WAF managed challenge on `/webhook` blocks Meta's servers, which cannot
solve challenges. Exempt the path `/webhook`: a WAF custom rule with the **Skip** action
(URI path equals `/webhook`) covers WAF and rate-limit challenges, and Super Bot Fight Mode
can be skipped the same way. The free-plan Bot Fight Mode cannot be skipped per path
(verify in the Cloudflare dashboard); if it blocks Meta, turn it off for the zone. The HMAC
signature remains the real control.

## Demo script

Open `/sim` (one pane per simulated user) and the dashboard `/dashboard` in a second tab.

0. **Open the windows.** On a fresh database nobody's 24h window is open, simulated users
   included, so the first approval request would be queued instead of shown. Before
   anything else, each pane (and each real phone in `MODE=both`) sends `salut`. The site
   manager gets the help text, the accountant gets "Bună! Cererile de achiziție vă sunt
   trimise automat aici. …". The dashboard now shows every window as open.
   Alternatively, skip this step and present the queue as the deliberate first act: the
   request lands in the dashboard **queue**, the accountant gets the `hello_world` nudge,
   and their first message delivers the queued approval.
1. **Request.** As the site manager type: `vreau 30 de căști pe șantierul Pipera`.
2. **Stock reply.** "Avem pe stoc 15 căști. Pentru încă 15 căști așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)"
3. **Approval request.** The accountant pane shows the message with **Aprob / Resping**. The dashboard shows the request as `awaiting_approval`.
4. **Approve.** Tap **Aprob** in the accountant pane.
5. **ETA.** The site manager pane shows "✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile."
6. **Second tap.** With two accountants, the other one tapping gets "Cererea #1 a fost deja aprobată de …".

Other cases: "vreau 20 de mănuși" (fully in stock: "✅ Avem pe stoc toate cele 20 de perechi
de mănuși. …"; the 15 helmets are reserved by then, so a second helmet request has zero stock),
"vreau ciment" (the bot asks "De câți saci de ciment aveți nevoie?"), a site manager typing
`approve:1` as text or tapping a forged button (refused with "Doar contabilitatea poate
aproba achiziții." and a `forbidden_approval` event; the text never reaches the parser),
an unknown number (one polite refusal), "cererile mele" (status list).

### Showing the 24h trap

1. Send a request that needs approval (steps 1-3 above) but do not approve yet.
2. In the accountant pane press **"⏩ +25h"**. This moves their last inbound message back 25 hours. The dashboard shows their window as closed.
3. Trigger another request. The approval message cannot be sent as a free-form message: with `TPL_APPROVAL` set it goes out as a template, otherwise it appears in the dashboard **queue** and the `hello_world` nudge is sent.
4. Have the accountant write anything. The window reopens and the queued message is delivered.
5. Repeat for the site manager: press **"⏩ +25h"** on their pane, approve, and watch the ETA message get queued until they write again.

The `hello_world` nudge is rate-limited to once per hour per number (in memory, reset on
restart). Within the same hour, a second run of the trap for the same number queues the
message but sends no new nudge, so plan one run per number, or use the other site manager.

On real WhatsApp, Meta usually reports a closed window (`131047`) asynchronously in the
webhook's `statuses[].errors`, not in the send response. The demo relies on its own 24h
clock to decide; asynchronous failures appear on the dashboard as `delivery_failed` events.

## Moving to production / replacing the dummies

- **Real LLM.** Implement `assistant.Assistant` (`Handle(ctx, Turn) (Result, error)`). It owns the conversation turn and returns a complete request, a status command or a reply. The workflow does not change.
- **Real inventory.** Implement `stock.Service` (`Check`, `Reserve`) against your ERP and pass it to `workflow.New` in `cmd/server/main.go`. Remove the dummy routes from the public surface.
- **Real number.** Register a production number and complete Meta business verification (and display-name approval). This lifts the 5-recipient limit.
- **Approved templates.** Get the approval and update utility templates approved before relying on out-of-window delivery.
- **Permanent token.** Use a system-user token, not the 24h temporary one, and rotate it on a schedule.
- **Fallback channel.** Do not make WhatsApp the only path for approvals. See the ranked workarounds in the 24h doc.
- Review [docs/security.md](docs/security.md), especially the residual risks and mitigations.

## Layout

```
cmd/server/            wiring
internal/config        env parsing
internal/users         users.yaml directory
internal/store         SQLite persistence
internal/assistant     Assistant interface + Romanian rules
internal/stock         Service interface, HTTP client, dummy endpoint
internal/transport     Sender interface; meta/ (Graph API + webhook), sim/ (SSE hub)
internal/outbox        channel routing + 24h window manager + queue
internal/workflow      the procurement flow
internal/web           dashboard, simulator, basic auth
```
