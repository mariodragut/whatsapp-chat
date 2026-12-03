# WhatsApp Procurement Demo Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One Go service in which a WhatsApp procurement bot (request → stock check → accountant approval → ETA) runs through a web simulator or real WhatsApp via the Meta Cloud API, with anti-impersonation and 24h-window handling.

**Architecture:** Transport adapters (`meta`, `sim`) feed `domain.Inbound` into a workflow engine. The engine uses an `Assistant` (rule-based parser), a `stock.Service` (HTTP client → built-in dummy), and an `Outbox`. The Outbox routes each message by the user's channel and enforces the 24h window: send, template, or queue + nudge. SQLite persists state. An embedded web UI serves the dashboard and simulator.

**Tech Stack:** Go 1.26, stdlib `net/http`/`embed`/`html/template`, `modernc.org/sqlite`, `gopkg.in/yaml.v3`. Docker; nginx + Cloudflare on the VPS.

**Spec:** `docs/superpowers/specs/2026-12-03-whatsapp-procurement-demo-design.md`

## Global Constraints

- Module path: `github.com/mariodragut/whatsapp-chat`. Go 1.26. Allowed deps: `modernc.org/sqlite`, `gopkg.in/yaml.v3`. Nothing else.
- No unofficial WhatsApp libraries. No secrets in the repo: `.env` and `users.yaml` are gitignored; `*.example` files are committed.
- All docs, code, comments, web UI (dashboard + simulator chrome) and commit messages are in English. Only the bot's chat messages to users are Romanian (with diacritics).
- Business logic is identical for `sim` and `meta`. Only transport adapters know about either.
- Basic auth protects every route except `GET/POST /webhook` (signature-protected) and `/healthz`. `/dummy/stock/*` accepts loopback callers only.
- Meta webhook POST: verify `X-Hub-Signature-256` with HMAC-SHA256 over the raw body using `META_APP_SECRET`, compare in constant time, and return 401 on mismatch or missing header.
- Window = 24h since the user's last inbound message (`WINDOW_HOURS`, default 24).
- Button ids/payloads are exactly `approve:<requestID>` and `reject:<requestID>`.
- ETA defaults: `ETA_STOCK_DAYS=2`, `ETA_PURCHASE_DAYS=5`. Container listens on 8080, published as `127.0.0.1:3014:8080`.
- Hard rules: never `git push`; never commit/merge/branch onto `main` (base = `dev`); all implementation inside a git worktree.

## Review Focus

1. Meta retries the same webhook (same message id): exactly one request must be created and one set of replies sent.
2. The accountant taps Aprob twice, or a second accountant taps after the first: the second tap gets "deja decis de X", with no second ETA message.
3. A whitelisted site manager sends a forged button reply `approve:<id>` as text or button: it is refused.
4. Approval arrives more than 24h after the request, so the requester's window is closed: the ETA message is queued or templated, never lost silently.
5. The parser meets "30 casti", "treizeci de căști", "căşti" (cedilla ş), "vreau casti" (no qty), and unknown items: it asks a follow-up instead of guessing.

Each line has a pinning test in the owning task (marked **[RF n]**).

---

## File Structure

```
cmd/server/main.go                 wiring: config → store → deps → http server
internal/config/config.go          env parsing (Config struct)
internal/domain/domain.go          shared types (User, Inbound, Outbound, Request…)
internal/users/users.go            users.yaml loader + Directory lookup
internal/store/store.go            SQLite: requests, last_inbound, processed, queue, conv_state, events
internal/assistant/assistant.go    Assistant interface + types
internal/assistant/rules.go        rule-based Romanian implementation + catalog
internal/stock/stock.go            Service interface + HTTP client
internal/stock/dummy.go            dummy stock HTTP handler (loopback only)
internal/transport/transport.go    Sender interface, InboundHandler type
internal/transport/meta/client.go  Graph API sender + APIError
internal/transport/meta/webhook.go verify GET, signed POST, payload parsing
internal/transport/sim/hub.go      sim sender (SSE broadcast + history) + inbound handler
internal/outbox/outbox.go          channel router + window manager + queue/flush
internal/workflow/engine.go        the procurement flow
internal/web/web.go                routes, basic auth, dashboard JSON, sim-age endpoint
internal/web/static/{index.html,sim.html,app.js,style.css}
Dockerfile, docker-compose.yml, .env.example, users.example.yaml, stock.example.yaml, .gitignore
README.md, docs/whatsapp-24h-window.md, docs/security.md
```

Dependency order: T1 → (T2, T3, T4, T5, T6 in parallel) → T7 → T8 → T9 → T10. T11 (docs) can run in parallel any time after T1.

---

### Task 1: Scaffold, config, domain types, users directory

**Files:** Create `go.mod`, `.gitignore`, `internal/config/config.go`, `internal/domain/domain.go`, `internal/users/users.go`, `users.example.yaml`, `.env.example`; Test `internal/users/users_test.go`, `internal/config/config_test.go`

**Interfaces — Produces:**
```go
package domain
type Role string    // RoleSiteManager = "site_manager", RoleAccountant = "accountant"
type Channel string // ChannelWhatsApp = "whatsapp", ChannelSim = "sim"
type User struct { Phone, Name string; Role Role; Site string; Channel Channel }
type InboundKind string // InText = "text", InButton = "button"
type Inbound struct { ID, From string; Kind InboundKind; Text, ButtonID string; At time.Time; Channel Channel }
type Button struct { ID, Title string }
type OutKind string // OutText = "text", OutButtons = "buttons", OutTemplate = "template"
type Template struct { Name, Lang string; Params []string; ButtonPayloads []string }
type Outbound struct { To string; Kind OutKind; Text string; Buttons []Button; Template *Template }
type RequestState string // StateReserved="reserved", StateAwaiting="awaiting_approval", StateApproved="approved", StateRejected="rejected"
type Request struct { ID int64; Requester, Item, Site string; Qty, InStock, ToBuy int; State RequestState; DecidedBy string; CreatedAt, UpdatedAt time.Time }

package users
type Directory struct{ /* by normalized phone */ }
func Load(path string, defaultChannel domain.Channel) (*Directory, error)
func (d *Directory) Get(phone string) (domain.User, bool)
func (d *Directory) Accountants() []domain.User
func (d *Directory) All() []domain.User
func Normalize(phone string) string // strip spaces, '+', leading "00"; "+40 712 345 678" → "40712345678" (Meta's wa_id format)

package config
type Config struct { Mode string; Port int; BasicUser, BasicPass string; SimEnabled bool;
  MetaToken, MetaPhoneID, MetaAppSecret, MetaVerifyToken, MetaAPIVersion string;
  TplPing, TplApproval, TplUpdate, TplLang string; UsersFile, StockFile, StockURL, DBPath string;
  EtaStockDays, EtaPurchaseDays, WindowHours int }
func Load(getenv func(string) string) (Config, error)
```
Defaults: Mode `sim`, Port 8080, SimEnabled true, MetaAPIVersion `v23.0`, TplPing `hello_world`, TplLang `ro` (ping uses `en_US`), StockURL `http://127.0.0.1:8080/dummy/stock`, DBPath `data/demo.db`, UsersFile `users.yaml`, StockFile `stock.yaml`. Errors: `Mode` in {meta, both} without token/phoneID/appSecret/verifyToken; `BasicPass` empty while SimEnabled.

- [ ] Step 1: `go mod init github.com/mariodragut/whatsapp-chat`; `.gitignore` covers `.env`, `users.yaml`, `stock.yaml`, `data/`, binaries.
- [ ] Step 2: Write failing tests. `TestNormalize` covers `"+40 712 345 678"`, `"0040712345678"` and `"40712345678"`, all → `"40712345678"`. `TestLoadUsers` reads a temp yaml with 2 site managers (one `channel: sim`) and 2 accountants: `Get` works with any format, `Accountants()` has len 2, and the missing channel defaults to the argument. `TestLoadUsersRejects` covers an unknown role, a duplicate phone and a site_manager without site, each an error. `TestConfigMetaRequiresSecrets`: `MODE=meta` with an empty `META_APP_SECRET` is an error.
- [ ] Step 3: Run `go test ./internal/users/ ./internal/config/` → FAIL.
- [ ] Step 4: Implement. `users.example.yaml` gets a header comment explaining fields, then 3 example users using `+40700000001..3`.
- [ ] Step 5: Run the tests again → PASS. Commit `feat(core): scaffold, config, domain types, users directory`.

### Task 2: SQLite store

**Files:** Create `internal/store/store.go`; Test `internal/store/store_test.go`

**Interfaces — Consumes:** `domain.*`. **Produces:**
```go
type Store struct{ /* *sql.DB */ }
func Open(path string) (*Store, error)       // creates dir + schema; ":memory:" ok for tests
func (s *Store) Close() error
func (s *Store) CreateRequest(ctx context.Context, r *domain.Request) error   // sets r.ID, timestamps
func (s *Store) GetRequest(ctx context.Context, id int64) (domain.Request, error) // ErrNotFound
func (s *Store) UpdateRequest(ctx context.Context, r domain.Request) error
func (s *Store) DecideRequest(ctx context.Context, id int64, to domain.RequestState, by string) (domain.Request, bool, error) // atomic: only from StateAwaiting; bool=false if already decided (returns current row)
func (s *Store) ListRequests(ctx context.Context, requester string) ([]domain.Request, error) // "" = all, newest first
func (s *Store) SetLastInbound(ctx context.Context, phone string, at time.Time) error
func (s *Store) LastInbound(ctx context.Context, phone string) (time.Time, bool, error)
func (s *Store) MarkProcessed(ctx context.Context, msgID string) (bool, error) // true = first time
func (s *Store) Enqueue(ctx context.Context, m domain.Outbound) error
func (s *Store) TakeQueue(ctx context.Context, phone string) ([]domain.Outbound, error) // returns + deletes, FIFO
type QueuedMsg struct { ID int64; To string; Msg domain.Outbound; CreatedAt time.Time }
func (s *Store) ListQueue(ctx context.Context) ([]QueuedMsg, error)
func (s *Store) SaveConv(ctx context.Context, phone, stateJSON string) error
func (s *Store) LoadConv(ctx context.Context, phone string) (string, error) // "" if none
type Event struct { At time.Time; Kind, Detail string }
func (s *Store) LogEvent(ctx context.Context, kind, detail string) error
func (s *Store) RecentEvents(ctx context.Context, n int) ([]Event, error)
```
Driver `modernc.org/sqlite`, `SetMaxOpenConns(1)`, Outbound stored as JSON.

- [ ] Step 1: Write failing tests. Create/Get/Update a request roundtrip. `TestDecideOnce`: first `DecideRequest(approved, "Ana")` → ok=true; second `DecideRequest(rejected, "Dan")` → ok=false and the returned row still shows `approved` by `Ana` **[RF 2]**. `TestMarkProcessed`: first true, second false **[RF 1]**. Queue FIFO, with TakeQueue empty after the take. LastInbound missing → false.
- [ ] Step 2: Run `go test ./internal/store/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(store): sqlite persistence`.

### Task 3: Assistant (rule-based Romanian)

**Files:** Create `internal/assistant/assistant.go`, `internal/assistant/rules.go`; Test `internal/assistant/rules_test.go`

**Interfaces — Produces:**
```go
type State struct { Item string; Qty int; Site string }           // partial request, JSON-serialisable
type Turn struct { User domain.User; Text string; State State }
type Kind string // KindRequest = "request", KindStatus = "status", KindReply = "reply"
type Result struct { Kind Kind; Item string; Qty int; Site string; Reply string; State State }
type Assistant interface { Handle(ctx context.Context, t Turn) (Result, error) }
type CatalogItem struct { Key, Display string; Synonyms []string }
func DefaultCatalog() []CatalogItem   // casti (Display "căști"), manusi, veste (veste reflectorizante), ciment (saci ciment), bocanci, ochelari (ochelari de protecție)
func NewRules(catalog []CatalogItem) *Rules
func Fold(s string) string // lowercase + strip diacritics incl. ș/ş ț/ţ ă â î
func DisplayName(catalog []CatalogItem, key string) string
```
Behavior: fold the text, then merge the found fields into `t.State`. If all of item, qty>0 and site are present → `KindRequest`, with State reset. Otherwise → `KindReply` asking for the first missing field (qty, then item, then site), with State carrying what was found. Site comes from "santier(ul) <word(s) to end/punctuation>", falling back to `t.User.Site`. Number words 1–20, 30, 40, 50, 100 ("treizeci"). "status", "cererile mele" → `KindStatus`. "anulez"/"renunt" → reset state, `KindReply` "Am anulat cererea în curs." Greeting or unparseable with empty state → a help text listing the catalog.

- [ ] Step 1: Write failing table tests **[RF 5]**:
  - "vreau 30 de căști pe șantierul Pipera" → Request{casti, 30, "Pipera"}
  - "30 casti" (user.Site "Militari") → Request{casti, 30, "Militari"}
  - "treizeci de căşti pe santierul X" → Request{casti, 30, "X"}
  - "vreau casti" → Reply, State{Item:"casti"}, Reply contains "câte"
  - the next turn "25" with that State → Request{casti, 25, user.Site}
  - "vreau 10 tractoare" → Reply that lists the catalog, State.Qty=10
  - "cererile mele" → Status
- [ ] Step 2: Run `go test ./internal/assistant/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(assistant): rule-based romanian parser`.

### Task 4: Stock service + dummy

**Files:** Create `internal/stock/stock.go`, `internal/stock/dummy.go`, `stock.example.yaml`; Test `internal/stock/stock_test.go`

**Interfaces — Produces:**
```go
type Service interface {
  Check(ctx context.Context, item string) (int, error)
  Reserve(ctx context.Context, item string, qty int, requestID int64) error
}
func NewHTTP(baseURL string, c *http.Client) Service
type Dummy struct{ /* mutex + map */ }
func NewDummy(levels map[string]int) *Dummy
func LoadDummy(path string) (*Dummy, error) // yaml map key→qty; missing file → defaults casti:15, manusi:100, veste:8, ciment:0, bocanci:12, ochelari:40
func (d *Dummy) Handler() http.Handler // GET {base}/stock?item=k → {"item":k,"available":n}; POST {base}/reserve {"item","qty","request_id"} → 200 | 409 {"error":"insufficient"}; non-loopback RemoteAddr → 403
func (d *Dummy) Levels() map[string]int
```
- [ ] Step 1: Write failing tests (httptest with RemoteAddr set). Check casti → 15. Reserve 10 → Check 5. Reserve 99 → error. RemoteAddr `"203.0.113.5:1234"` → 403. Unknown item → 0, no error.
- [ ] Step 2: Run `go test ./internal/stock/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(stock): service interface + dummy server`.

### Task 5: Transport interface + Meta adapter

**Files:** Create `internal/transport/transport.go`, `internal/transport/meta/client.go`, `internal/transport/meta/webhook.go`; Test `internal/transport/meta/webhook_test.go`, `client_test.go`

**Interfaces — Produces:**
```go
package transport
type Sender interface { Send(ctx context.Context, m domain.Outbound) error }
type InboundHandler func(ctx context.Context, in domain.Inbound)

package meta
type Client struct{}
func NewClient(baseURL, apiVersion, phoneNumberID, token string, hc *http.Client) *Client // baseURL default "https://graph.facebook.com"
func (c *Client) Send(ctx context.Context, m domain.Outbound) error
type APIError struct { Code int; Message string }  // Error(); code 131047 = outside window, 131030 = recipient not in allowed list
func IsWindowClosed(err error) bool
func VerifySignature(body []byte, header, appSecret string) bool // header "sha256=<hex>"
func NewWebhook(appSecret, verifyToken string, h transport.InboundHandler, logf func(string, ...any)) http.Handler
```
Send mapping: text → `{"messaging_product":"whatsapp","to":…,"type":"text","text":{"body":…}}`. Buttons → `type:"interactive"`, `interactive.type:"button"`, max 3 buttons, titles ≤ 20 chars. Template → `components` body params, plus one `button` component per payload (`sub_type:"quick_reply"`, `index`, `parameters:[{"type":"payload","payload":…}]`).
Webhook: GET answers `hub.challenge` when `hub.verify_token` matches, else 403. POST reads the raw body (limit 1 MiB), checks the signature (401 on failure), returns 200 immediately, then calls `h` per message with `context.Background()`. The handler runs in a goroutine; the engine serializes. Mapping: `text.body` → InText. `interactive.button_reply.id` → InButton. `button.payload` → InButton, with ButtonID = payload. ID = `messages[].id`, From = `messages[].from`, Channel = whatsapp.

- [ ] Step 1: Write failing tests:
  - `TestVerifySignature`: valid / wrong secret / missing prefix / empty.
  - `TestWebhookRejectsUnsigned`: POST without header → 401, handler not called.
  - `TestWebhookParses`: fixtures for text, interactive button_reply and template `button` → 3 Inbound with the right Kind/ButtonID **[RF 3 — transport side: button only from real button types]**.
  - `TestWebhookVerifyGET`.
  - `TestClientSendShapes`: httptest server asserts the JSON for each OutKind, the `Authorization: Bearer` header and the path `/v23.0/<phoneID>/messages`.
  - `TestClientWindowError`: server returns `{"error":{"code":131047,"message":"…"}}` → `IsWindowClosed` is true.
- [ ] Step 2: Run `go test ./internal/transport/...` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(meta): cloud api client + signed webhook`.

### Task 6: Simulator transport

**Files:** Create `internal/transport/sim/hub.go`; Test `internal/transport/sim/hub_test.go`

**Interfaces — Consumes:** `transport.Sender`, `transport.InboundHandler`. **Produces:**
```go
type Hub struct{}
type Entry struct { Seq int64; At time.Time; Phone string; Dir string /* "in" | "out" */; Msg domain.Outbound; In *domain.Inbound }
func NewHub() *Hub
func (h *Hub) Send(ctx context.Context, m domain.Outbound) error // append to history + broadcast; templates rendered as text "📋 [template <name>] params…" with payloads as buttons
func (h *Hub) Handler(in transport.InboundHandler) http.Handler
//   POST /send {"from","text","button_id"} → builds Inbound{ID:"sim-<seq>", Channel: sim}, records Dir "in", calls in(ctx, …) synchronously, 204
//   GET  /events → SSE "data: <Entry JSON>\n\n" per entry
//   GET  /history → JSON []Entry
```
The sim does not check identity; the engine does that. Mounted under `/sim/api/` behind basic auth (T9).

- [ ] Step 1: Write failing tests: POST /send text calls the handler with the right Inbound. Send() appears in /history with Dir "out". The SSE subscriber receives the entry (read the first event with a timeout).
- [ ] Step 2: Run `go test ./internal/transport/sim/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(sim): simulator transport with SSE`.

### Task 7: Outbox (routing + 24h window)

**Files:** Create `internal/outbox/outbox.go`; Test `internal/outbox/outbox_test.go`

**Interfaces — Consumes:** `store.Store`, `users.Directory`, `transport.Sender`, `meta.IsWindowClosed`. **Produces:**
```go
type MsgKind string // KindChat = "chat", KindApproval = "approval", KindUpdate = "update"
type Delivery string // Sent = "sent", Templated = "template", Queued = "queued"
type Config struct { Window time.Duration; TplPing, TplApproval, TplUpdate, TplLang string }
type Outbox struct{}
func New(st *store.Store, dir *users.Directory, senders map[domain.Channel]transport.Sender, cfg Config, now func() time.Time) *Outbox
func (o *Outbox) Send(ctx context.Context, m domain.Outbound, kind MsgKind, tplParams []string, tplPayloads []string) (Delivery, error)
func (o *Outbox) OnInbound(ctx context.Context, phone string, at time.Time) error // SetLastInbound, then flush TakeQueue through Send (each re-checked)
func (o *Outbox) WindowOpen(ctx context.Context, phone string) bool
```
Algorithm for `Send`:
1. Pick the sender by the user's Channel. Unknown user/channel → error.
2. If the window is open, send as is. If the sender returns an `IsWindowClosed` error, treat it as closed (step 3).
3. If closed and a template is configured for this kind (Approval → TplApproval, Update → TplUpdate), send `Outbound{Kind: OutTemplate, Template{Name, TplLang, tplParams, tplPayloads}}` → Templated.
4. Otherwise `Enqueue(m)` and, if no ping was sent to this phone in the last hour (in-memory), send template TplPing (lang `en_US`, no params). `LogEvent("queued", …)` → Queued.
Templates are never sent to sim users as real templates. The sim renders them (T6), so the window logic is identical for sim users.

- [ ] Step 1: Write failing tests with a fake sender recording calls and an injectable clock:
  - Open window → Sent.
  - 25h since last inbound, TplApproval set → Templated, with name and params passed.
  - Closed, TplUpdate empty → Queued + one ping. A second queued message within 1h → no second ping.
  - `OnInbound` flushes the queue in FIFO order and the messages are Sent **[RF 4]**.
  - Sender returns `&meta.APIError{Code:131047}` while the window looks open → queued.
  - A user with `channel: sim` uses the sim sender.
- [ ] Step 2: Run `go test ./internal/outbox/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run again → PASS. Commit `feat(outbox): channel routing + 24h window handling`.

### Task 8: Workflow engine + end-to-end test

**Files:** Create `internal/workflow/engine.go`; Test `internal/workflow/engine_test.go`, `internal/workflow/e2e_test.go`

**Interfaces — Consumes:** all of T1–T7. **Produces:**
```go
type Config struct { EtaStockDays, EtaPurchaseDays int }
type Engine struct{}
func New(st *store.Store, dir *users.Directory, as assistant.Assistant, sk stock.Service, ob *outbox.Outbox, cfg Config, catalog []assistant.CatalogItem) *Engine
func (e *Engine) HandleInbound(ctx context.Context, in domain.Inbound) // serialized by a mutex
```
Flow of `HandleInbound`:
1. `MarkProcessed(in.ID)`; a duplicate → return **[RF 1]**.
2. Normalize the phone. An unknown user gets one reply "Numărul dvs. nu este autorizat să folosească acest asistent." (at most once per phone per process), plus `LogEvent("unauthorized")`, then return. Unknown users are not in the Directory, so send this one directly via `senders[in.Channel]`; Outbox handles only known users. Expose a `RawSend func(ctx, domain.Channel, domain.Outbound) error` field set by main.
3. `ob.OnInbound(phone, in.At)`.
4. `InButton`:
   - Parse `approve:<id>` / `reject:<id>`. The user must have RoleAccountant, else reply "Doar contabilitatea poate aproba achiziții." and log `forbidden_approval` **[RF 3]**.
   - Run `DecideRequest`. If already decided, reply "Cererea #<id> a fost deja <aprobată/respinsă> de <Name>." **[RF 2]**.
   - On approve: tell the requester via `ob.Send(KindUpdate)`: "✅ Achiziția a fost aprobată. Cele <Qty> <item> vor ajunge pe șantierul <Site> în aproximativ <max(EtaStock, EtaPurchase)> zile." Tell the other accountants: "Cererea #<id> a fost aprobată de <Name>." Confirm to the approver.
   - On reject: the requester gets "❌ Achiziția pentru <ToBuy> <item> a fost respinsă de contabilitate. Cele <InStock> de pe stoc vor ajunge în aproximativ <EtaStock> zile." (or, when InStock = 0, only the rejection).
5. `InText` with a site manager: load the conv state, call the assistant, save the state.
   - KindReply → send the Reply.
   - KindStatus → list the last 5 requests, one line each.
   - KindRequest → `Check`.
     - Available ≥ qty → `Reserve(qty)`, state reserved, reply "✅ Avem pe stoc toate cele <qty> <item>. Vor ajunge pe șantierul <Site> în aproximativ <EtaStock> zile. (cererea #<id>)".
     - Otherwise reserve the available part (when > 0), set state awaiting, and reply "Avem pe stoc <avail> <item>. Pentru restul de <toBuy> așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #<id>)". Then send each accountant an Outbound of kind buttons: "🛒 Cerere #<id> de la <Name> (șantier <Site>): trebuie cumpărate <toBuy> <item> (<avail> sunt pe stoc). Sunteți de acord?" with buttons {`approve:<id>`,"Aprob"}, {`reject:<id>`,"Resping"}. Use KindApproval, tplParams [Name, toBuy, item, Site, id] and tplPayloads [`approve:<id>`, `reject:<id>`].
   - Stock errors → reply "Nu pot verifica stocul acum, încercați din nou în câteva minute." and log.
6. `InText` from an accountant: a short help text. Approvals happen only via the buttons.

- [ ] Step 1: Write failing tests with fake stock/assistant where useful and a real store in memory:
  - Partial stock: 15 available, ask 30 → awaiting, the requester message contains "15", each accountant gets buttons.
  - Full stock → reserved, no accountant message.
  - Zero stock → ToBuy = qty.
  - Approve → requester ETA message with "5 zile".
  - Reject with partial stock → rejection message plus the in-stock ETA.
  - Duplicate inbound ID → no second request **[RF 1]**.
  - Site manager sends InButton `approve:1` → refused, request still awaiting **[RF 3]**.
  - A second accountant taps → "deja aprobată de" **[RF 2]**.
  - Unknown number → the unauthorized reply once.
  - Approval 25h later with TplUpdate empty → the requester's ETA is queued, then delivered when the requester writes **[RF 4]**.
- [ ] Step 2: `e2e_test.go` wires the real Rules, Dummy stock via httptest (loopback) and the sim Hub. It drives "vreau 30 de căști pe șantierul Pipera" → accountant `approve:<id>` and asserts the hub history contains the 4 expected outbound messages in order.
- [ ] Step 3: Run `go test ./internal/workflow/` → FAIL.
- [ ] Step 4: Implement.
- [ ] Step 5: Run `go test ./...` → PASS. Commit `feat(workflow): procurement flow engine`.

### Task 9: Web UI + main wiring

**Files:** Create `internal/web/web.go`, `internal/web/static/{index.html,sim.html,app.js,style.css}`, `cmd/server/main.go`; Test `internal/web/web_test.go`

**Interfaces — Consumes:** everything. **Produces:**
```go
type Deps struct { Store *store.Store; Dir *users.Directory; Stock *stock.Dummy; Outbox *outbox.Outbox; Hub *sim.Hub /*nil if sim disabled*/; Webhook http.Handler /*nil if meta off*/; Engine *workflow.Engine; BasicUser, BasicPass string; Now func() time.Time }
func New(d Deps) http.Handler
```
Routes:
- `/healthz` (open); `/webhook` (open, the meta handler)
- `/dummy/stock/` (the Dummy handler, loopback-only by itself)
- basic auth on everything else:
  - `/` → index.html (dashboard)
  - `/sim` → sim.html (404 if Hub nil)
  - `/sim/api/` → the hub handler, with InboundHandler = `Engine.HandleInbound`
  - `GET /api/state` → JSON `{requests, stock, queue, users:[{phone,name,role,channel,lastInbound,windowOpen}], events}`
  - `POST /api/age {"phone","hours"}` → `SetLastInbound(now - hours)`, the "simulate 25h" control

Dashboard: auto-refresh every 2s from `/api/state`, with tables for requests, stock, queue, users/window and events.
Sim page: one chat pane per user with `channel: sim` (plus an "unknown number" pane with a free phone field). Messages arrive via SSE. Button messages render clickable buttons that POST `button_id`. Each pane has an "⏩ +25h" button.
main: load config/users/stock. Build senders: sim → Hub; meta → Client. In `MODE=sim` without Meta, whatsapp-channel users are mapped to the Hub too, so the demo works with zero Meta config. Build outbox → engine → web, then `http.ListenAndServe`, with graceful shutdown on SIGTERM.

- [ ] Step 1: Write failing tests: `/` without auth → 401, with auth → 200. `/webhook` without auth → reaches the handler (not 401). `/api/state` JSON has the `requests` key. `/api/age` moves lastInbound back by 25h.
- [ ] Step 2: Run `go test ./internal/web/` → FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: Run the tests again → PASS.
- [ ] Step 5: Manual smoke: `go run ./cmd/server` with users.example.yaml and BASIC_PASS set, open `/sim`, run the full flow. The dashboard shows the request approved.
- [ ] Step 6: Commit `feat(web): dashboard, simulator UI, server wiring`.

### Task 10: Docker + deploy files

**Files:** Create `Dockerfile`, `docker-compose.yml`, `stock.example.yaml` (if not done in T4), `.dockerignore`

- Dockerfile: `golang:1.26-alpine` build with `CGO_ENABLED=0`, then `gcr.io/distroless/static` runtime, nonroot, `EXPOSE 8080`, workdir `/app`.
- compose: service `whatsapp-demo`, container_name `whatsapp-demo`, `ports: ["127.0.0.1:3014:8080"]`, `env_file: .env`, volumes `./data:/app/data`, `./users.yaml:/app/users.yaml:ro`, `./stock.yaml:/app/stock.yaml:ro`, `restart: unless-stopped`.

- [ ] Step 1: Run `docker build -t whatsapp-demo .` → success (or, if Docker is unavailable locally, run `CGO_ENABLED=0 go build ./cmd/server` and leave the image build to the VPS).
- [ ] Step 2: Commit `chore(deploy): dockerfile + compose`.

### Task 11: Documentation (English)

**Files:** Create `README.md`, `docs/whatsapp-24h-window.md`, `docs/security.md`

Content is exactly as the spec's "Documentation" section lists. Plus:
- README demo script: step-by-step the 6 messages of the flow, and how to show the 24h trap with "⏩ +25h".
- 24h doc: a pricing section with these sources, marked "verify on Meta's live pricing page before production":
  - https://developers.facebook.com/documentation/business-messaging/whatsapp/pricing
  - https://support.wati.io/en/articles/16954666-whatsapp-business-platform-api-pricing-changes-service-messages-and-click-to-message-ads
  - https://sendpulse.com/blog/whatsapp-service-message-pricing
  - https://support.twilio.com/hc/en-us/articles/53100480177819-Notice-Changes-to-WhatsApp-s-Pricing-October-2026
  - https://developers.facebook.com/docs/whatsapp/cloud-api/get-started/
- 24h doc: also a section on the template definitions (approval + update, exact body text with `{{n}}` variables matching T8's params order, quick-reply payloads `approve:{{id}}`). Note that template button payloads are set at send time via the button component.
- Security doc: map each threat to the code that handles it (file names).

- [ ] Step 1: Write the docs. Every env var in `.env.example` appears in the README table.
- [ ] Step 2: Commit `docs: readme, 24h window, security`.

---

## After the tasks (Overseer)

1. Run `go vet ./... && go test ./...` in the worktree, then send the diff for review and merge to `dev`.
2. Deploy (user-approved):
   - copy the repo to the VPS, e.g. `/opt/whatsapp-demo`, write `.env` (MODE=sim at first, random BASIC_PASS) and `users.yaml`;
   - run `docker compose up -d --build`, then `sm add` for `whatsapp-demo` → port 3014;
   - check that `curl https://whatsapp-demo.mario-theodor.ro/healthz` returns 200.
3. Claude-in-Chrome Meta session: app, test number, recipients, app secret, token, webhook (`/webhook` + verify token, subscribe `messages`), templates. Then switch to `MODE=both` and run a live test.
