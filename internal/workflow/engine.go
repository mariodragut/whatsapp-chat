// Package workflow is the procurement flow: it turns inbound chat messages into
// stock checks, reservations, approval requests and status updates. It knows
// nothing about the transport; replies go through the Outbox.
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/assistant"
	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/stock"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

// Bot copy (Romanian) that does not depend on request data.
const (
	msgUnauthorized   = "Numărul dvs. nu este autorizat să folosească acest asistent."
	msgForbidden      = "Doar contabilitatea poate aproba achiziții."
	msgStockDown      = "Nu pot verifica stocul acum, încercați din nou în câteva minute."
	msgGenericError   = "Vă rugăm să încercați din nou."
	msgUnknownButton  = "Nu am înțeles acțiunea."
	msgNoRequests     = "Nu aveți încă nicio cerere."
	accountantHelp    = "Bună! Cererile de achiziție vă sunt trimise automat aici. Le aprobați sau respingeți doar cu butoanele „Aprob” / „Resping” din mesajul cererii."
	statusHeader      = "Ultimele cereri:"
	statusLimit       = 5
	eventUnauthorized = "unauthorized"
)

// Config holds the dummy ETA values, in days.
type Config struct{ EtaStockDays, EtaPurchaseDays int }

// Engine runs the procurement flow. HandleInbound is serialized by a mutex.
type Engine struct {
	// RawSend delivers a message to a number that is not in the directory
	// (only the "unauthorized" reply). Nil skips that reply.
	RawSend func(ctx context.Context, ch domain.Channel, m domain.Outbound) error

	st      *store.Store
	dir     *users.Directory
	as      assistant.Assistant
	sk      stock.Service
	ob      *outbox.Outbox
	cfg     Config
	catalog []assistant.CatalogItem
	now     func() time.Time

	mu       sync.Mutex
	rejected map[string]bool // unknown phones already told they are not authorized
}

// New wires an Engine.
func New(st *store.Store, dir *users.Directory, as assistant.Assistant, sk stock.Service, ob *outbox.Outbox, cfg Config, catalog []assistant.CatalogItem) *Engine {
	return &Engine{st: st, dir: dir, as: as, sk: sk, ob: ob, cfg: cfg, catalog: catalog, now: time.Now, rejected: map[string]bool{}}
}

// ---- Romanian grammar -------------------------------------------------------

// qtyItem renders "<n> <item>": the singular for one ("1 cască"), otherwise the
// plural with the Romanian "de" where needed ("15 căști", "30 de căști", "101 căști").
func qtyItem(n int, it assistant.CatalogItem) string {
	if n == 1 {
		return "1 " + it.Singular
	}
	if r := n % 100; r == 0 || r >= 20 {
		return fmt.Sprintf("%d de %s", n, it.Display)
	}
	return fmt.Sprintf("%d %s", n, it.Display)
}

// theQty is the sentence-initial "Cele 30 de căști" / "Cei 30 de saci de ciment",
// or just "1 cască" for one.
func theQty(n int, it assistant.CatalogItem) string {
	switch {
	case n == 1:
		return qtyItem(n, it)
	case it.Masculine:
		return "Cei " + qtyItem(n, it)
	}
	return "Cele " + qtyItem(n, it)
}

// allQty is "toate cele 30 de căști" / "toți cei 30 de saci de ciment", or "1 cască".
func allQty(n int, it assistant.CatalogItem) string {
	switch {
	case n == 1:
		return qtyItem(n, it)
	case it.Masculine:
		return "toți cei " + qtyItem(n, it)
	}
	return "toate cele " + qtyItem(n, it)
}

// theInStock is the sentence-initial "Cele 15 de pe stoc" / "Cei 15 de pe stoc",
// or "Cea de pe stoc" / "Cel de pe stoc" for one.
func theInStock(n int, it assistant.CatalogItem) string {
	switch {
	case n == 1 && it.Masculine:
		return "Cel de pe stoc"
	case n == 1:
		return "Cea de pe stoc"
	case it.Masculine:
		return fmt.Sprintf("Cei %d de pe stoc", n)
	}
	return fmt.Sprintf("Cele %d de pe stoc", n)
}

// bought is the participle agreeing with the count: cumpărate/cumpărați/cumpărată/cumpărat.
func bought(n int, it assistant.CatalogItem) string {
	switch {
	case n == 1 && it.Masculine:
		return "cumpărat"
	case n == 1:
		return "cumpărată"
	case it.Masculine:
		return "cumpărați"
	}
	return "cumpărate"
}

// willArrive is "vor"/"va" ajunge.
func willArrive(n int) string {
	if n == 1 {
		return "va"
	}
	return "vor"
}

// days renders a duration in days: "1 zi", "2 zile", "20 de zile".
func days(n int) string {
	switch r := n % 100; {
	case n == 1:
		return "1 zi"
	case n >= 20 && (r == 0 || r >= 20):
		return fmt.Sprintf("%d de zile", n)
	}
	return fmt.Sprintf("%d zile", n)
}

// onStock is the accountant's "(15 sunt pe stoc)" / "(1 este pe stoc)" / "(nimic pe stoc)".
func onStock(n int) string {
	switch n {
	case 0:
		return "(nimic pe stoc)"
	case 1:
		return "(1 este pe stoc)"
	}
	return fmt.Sprintf("(%d sunt pe stoc)", n)
}

// ---- helpers ----------------------------------------------------------------

func (e *Engine) logEvent(ctx context.Context, kind, detail string) {
	if err := e.st.LogEvent(ctx, kind, detail); err != nil {
		log.Printf("workflow: log event %s: %v", kind, err)
	}
}

func (e *Engine) send(ctx context.Context, to, text string, kind outbox.MsgKind, tplParams []string) (outbox.Delivery, error) {
	m := domain.Outbound{To: to, Kind: domain.OutText, Text: text}
	d, err := e.ob.Send(ctx, m, kind, tplParams, nil)
	if err != nil {
		log.Printf("workflow: send to %s: %v", to, err)
		e.logEvent(ctx, "send_error", fmt.Sprintf("%s: %v", to, err))
	}
	return d, err
}

func (e *Engine) reply(ctx context.Context, u domain.User, text string) {
	e.send(ctx, u.Phone, text, outbox.KindChat, nil)
}

// update sends a status update; its template (if configured) gets the text as {{1}}.
func (e *Engine) update(ctx context.Context, to, text string) (outbox.Delivery, error) {
	return e.send(ctx, to, text, outbox.KindUpdate, []string{text})
}

// item returns the catalog entry for key; an unknown key renders as itself.
func (e *Engine) item(key string) assistant.CatalogItem {
	for _, c := range e.catalog {
		if c.Key == key {
			if c.Singular == "" {
				c.Singular = c.Display
			}
			return c
		}
	}
	return assistant.CatalogItem{Key: key, Display: key, Singular: key}
}

func (e *Engine) nameOf(phone string) string {
	if u, ok := e.dir.Get(phone); ok && u.Name != "" {
		return u.Name
	}
	return phone
}

// HandleInbound processes one inbound message from any channel.
func (e *Engine) HandleInbound(ctx context.Context, in domain.Inbound) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if in.ID != "" {
		first, err := e.st.MarkProcessed(ctx, in.ID)
		if err != nil {
			log.Printf("workflow: mark processed %s: %v", in.ID, err)
			e.logEvent(ctx, "error", fmt.Sprintf("mark processed %s: %v", in.ID, err))
			return
		}
		if !first {
			e.logEvent(ctx, "duplicate", in.ID)
			return
		}
	}

	phone := users.Normalize(in.From)
	u, ok := e.dir.Get(phone)
	if !ok {
		e.unauthorized(ctx, phone, in.Channel)
		return
	}

	at := in.At
	if at.IsZero() {
		at = e.now()
	}
	if err := e.ob.OnInbound(ctx, phone, at); err != nil {
		log.Printf("workflow: on inbound %s: %v", phone, err)
		e.logEvent(ctx, "error", fmt.Sprintf("on inbound %s: %v", phone, err))
	}

	switch in.Kind {
	case domain.InButton:
		e.handleButton(ctx, u, in.ButtonID)
	case domain.InText:
		if u.Role == domain.RoleAccountant {
			e.reply(ctx, u, accountantHelp)
			return
		}
		e.handleText(ctx, u, in.Text)
	default:
		e.logEvent(ctx, "ignored", fmt.Sprintf("%s kind %q", phone, in.Kind))
	}
}

func (e *Engine) unauthorized(ctx context.Context, phone string, ch domain.Channel) {
	e.logEvent(ctx, eventUnauthorized, fmt.Sprintf("%s via %s", phone, ch))
	if e.RawSend == nil || e.rejected[phone] {
		return
	}
	m := domain.Outbound{To: phone, Kind: domain.OutText, Text: msgUnauthorized}
	if err := e.RawSend(ctx, ch, m); err != nil {
		log.Printf("workflow: unauthorized reply to %s: %v", phone, err)
		e.logEvent(ctx, "send_error", fmt.Sprintf("%s: %v", phone, err))
		return
	}
	e.rejected[phone] = true
}

// ---- approvals -------------------------------------------------------------

func parseButton(id string) (domain.RequestState, int64, bool) {
	action, num, ok := strings.Cut(id, ":")
	if !ok {
		return "", 0, false
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	switch action {
	case "approve":
		return domain.StateApproved, n, true
	case "reject":
		return domain.StateRejected, n, true
	}
	return "", 0, false
}

func decidedWord(s domain.RequestState) string {
	if s == domain.StateApproved {
		return "aprobată"
	}
	return "respinsă"
}

func (e *Engine) handleButton(ctx context.Context, u domain.User, buttonID string) {
	if u.Role != domain.RoleAccountant {
		e.logEvent(ctx, "forbidden_approval", fmt.Sprintf("%s (%s) tapped %q", u.Phone, u.Role, buttonID))
		e.reply(ctx, u, msgForbidden)
		return
	}
	to, id, ok := parseButton(buttonID)
	if !ok {
		e.logEvent(ctx, "bad_button", fmt.Sprintf("%s tapped %q", u.Phone, buttonID))
		e.reply(ctx, u, msgUnknownButton)
		return
	}

	r, decided, err := e.st.DecideRequest(ctx, id, to, u.Phone)
	if errors.Is(err, store.ErrNotFound) {
		e.reply(ctx, u, fmt.Sprintf("Cererea #%d nu există.", id))
		return
	}
	if err != nil {
		log.Printf("workflow: decide #%d: %v", id, err)
		e.logEvent(ctx, "error", fmt.Sprintf("decide #%d: %v", id, err))
		e.reply(ctx, u, msgGenericError)
		return
	}
	if !decided {
		switch r.State {
		case domain.StateApproved, domain.StateRejected:
			e.reply(ctx, u, fmt.Sprintf("Cererea #%d a fost deja %s de %s.", id, decidedWord(r.State), e.nameOf(r.DecidedBy)))
		default:
			e.reply(ctx, u, fmt.Sprintf("Cererea #%d nu așteaptă aprobare.", id))
		}
		return
	}
	e.logEvent(ctx, string(to), fmt.Sprintf("#%d by %s", id, u.Phone))

	item := e.item(r.Item)
	var toRequester string
	if to == domain.StateApproved {
		eta := e.cfg.EtaStockDays
		if r.ToBuy > 0 && e.cfg.EtaPurchaseDays > eta {
			eta = e.cfg.EtaPurchaseDays
		}
		toRequester = fmt.Sprintf("✅ Achiziția a fost aprobată. %s %s ajunge pe șantierul %s în aproximativ %s.",
			theQty(r.Qty, item), willArrive(r.Qty), r.Site, days(eta))
	} else {
		toRequester = fmt.Sprintf("❌ Achiziția pentru %s a fost respinsă de contabilitate.", qtyItem(r.ToBuy, item))
		if r.InStock > 0 {
			toRequester += fmt.Sprintf(" %s %s ajunge în aproximativ %s.", theInStock(r.InStock, item), willArrive(r.InStock), days(e.cfg.EtaStockDays))
		}
	}

	d, err := e.update(ctx, r.Requester, toRequester)
	notice := fmt.Sprintf("Cererea #%d a fost %s de %s.", id, decidedWord(to), u.Name)
	for _, a := range e.dir.Accountants() {
		if a.Phone != u.Phone {
			e.update(ctx, a.Phone, notice)
		}
	}
	name := e.nameOf(r.Requester)
	confirm := fmt.Sprintf("Decizia a fost transmisă către %s.", name)
	switch {
	case err != nil:
		confirm = fmt.Sprintf("Decizia a fost înregistrată, dar nu am putut-o transmite către %s.", name)
	case d == outbox.Queued:
		confirm = fmt.Sprintf("Decizia va fi transmisă când %s revine în conversație.", name)
	}
	e.reply(ctx, u, confirm)
}

// ---- site manager chat -----------------------------------------------------

func (e *Engine) loadState(ctx context.Context, phone string) assistant.State {
	var st assistant.State
	raw, err := e.st.LoadConv(ctx, phone)
	if err != nil {
		log.Printf("workflow: load conv %s: %v", phone, err)
		return st
	}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			log.Printf("workflow: bad conv state for %s: %v", phone, err)
			return assistant.State{}
		}
	}
	return st
}

func (e *Engine) saveState(ctx context.Context, phone string, st assistant.State) {
	b, err := json.Marshal(st)
	if err == nil {
		err = e.st.SaveConv(ctx, phone, string(b))
	}
	if err != nil {
		log.Printf("workflow: save conv %s: %v", phone, err)
	}
}

func (e *Engine) handleText(ctx context.Context, u domain.User, text string) {
	// A button payload typed as text ("approve:1") is a forged approval:
	// refuse it the same way as a tapped button, never hand it to the assistant.
	if _, _, ok := parseButton(strings.TrimSpace(text)); ok {
		e.logEvent(ctx, "forbidden_approval", fmt.Sprintf("%s (%s) typed %q", u.Phone, u.Role, text))
		e.reply(ctx, u, msgForbidden)
		return
	}
	res, err := e.as.Handle(ctx, assistant.Turn{User: u, Text: text, State: e.loadState(ctx, u.Phone)})
	if err != nil {
		log.Printf("workflow: assistant for %s: %v", u.Phone, err)
		e.logEvent(ctx, "assistant_error", fmt.Sprintf("%s: %v", u.Phone, err))
		e.reply(ctx, u, msgGenericError)
		return
	}
	e.saveState(ctx, u.Phone, res.State)

	switch res.Kind {
	case assistant.KindReply:
		e.reply(ctx, u, res.Reply)
	case assistant.KindStatus:
		e.status(ctx, u)
	case assistant.KindRequest:
		e.request(ctx, u, res)
	default:
		e.logEvent(ctx, "assistant_error", fmt.Sprintf("%s: unknown result kind %q", u.Phone, res.Kind))
		e.reply(ctx, u, msgGenericError)
	}
}

func stateWord(s domain.RequestState) string {
	switch s {
	case domain.StateReserved:
		return "rezervată"
	case domain.StateAwaiting:
		return "așteaptă aprobare"
	case domain.StateApproved:
		return "aprobată"
	case domain.StateRejected:
		return "respinsă"
	}
	return string(s)
}

func (e *Engine) status(ctx context.Context, u domain.User) {
	rs, err := e.st.ListRequests(ctx, u.Phone)
	if err != nil {
		log.Printf("workflow: list requests %s: %v", u.Phone, err)
		e.reply(ctx, u, msgGenericError)
		return
	}
	if len(rs) == 0 {
		e.reply(ctx, u, msgNoRequests)
		return
	}
	if len(rs) > statusLimit {
		rs = rs[:statusLimit]
	}
	lines := []string{statusHeader}
	for _, r := range rs {
		lines = append(lines, fmt.Sprintf("#%d · %s · %s · %s", r.ID, qtyItem(r.Qty, e.item(r.Item)), r.Site, stateWord(r.State)))
	}
	e.reply(ctx, u, strings.Join(lines, "\n"))
}

func (e *Engine) stockFailed(ctx context.Context, u domain.User, what string, err error) {
	log.Printf("workflow: stock %s: %v", what, err)
	e.logEvent(ctx, "stock_error", fmt.Sprintf("%s: %v", what, err))
	e.reply(ctx, u, msgStockDown)
}

func (e *Engine) request(ctx context.Context, u domain.User, res assistant.Result) {
	site := res.Site
	if site == "" {
		site = u.Site
	}
	item := e.item(res.Item)

	avail, err := e.sk.Check(ctx, res.Item)
	if err != nil {
		e.stockFailed(ctx, u, "check "+res.Item, err)
		return
	}
	inStock := min(max(avail, 0), res.Qty)
	r := domain.Request{Requester: u.Phone, Item: res.Item, Site: site, Qty: res.Qty, InStock: inStock, ToBuy: res.Qty - inStock, State: domain.StateReserved}
	if r.ToBuy > 0 {
		r.State = domain.StateAwaiting
	}
	if err := e.st.CreateRequest(ctx, &r); err != nil {
		log.Printf("workflow: create request: %v", err)
		e.logEvent(ctx, "error", fmt.Sprintf("create request: %v", err))
		e.reply(ctx, u, msgGenericError)
		return
	}
	if inStock > 0 {
		if err := e.sk.Reserve(ctx, r.Item, inStock, r.ID); err != nil {
			// Keep the dashboard honest: the request did not go through.
			r.State, r.DecidedBy = domain.StateRejected, "system"
			if uerr := e.st.UpdateRequest(ctx, r); uerr != nil {
				log.Printf("workflow: mark #%d failed: %v", r.ID, uerr)
				e.logEvent(ctx, "error", fmt.Sprintf("mark #%d failed: %v", r.ID, uerr))
			}
			e.stockFailed(ctx, u, fmt.Sprintf("reserve #%d", r.ID), err)
			return
		}
	}
	e.logEvent(ctx, "request", fmt.Sprintf("#%d %s %d %s (stock %d, buy %d)", r.ID, r.Item, r.Qty, r.Site, r.InStock, r.ToBuy))

	if r.ToBuy == 0 {
		verb := "Vor"
		if r.Qty == 1 {
			verb = "Va"
		}
		e.reply(ctx, u, fmt.Sprintf("✅ Avem pe stoc %s. %s ajunge pe șantierul %s în aproximativ %s. (cererea #%d)",
			allQty(r.Qty, item), verb, r.Site, days(e.cfg.EtaStockDays), r.ID))
		return
	}

	if r.InStock > 0 {
		e.reply(ctx, u, fmt.Sprintf("Avem pe stoc %s. Pentru încă %s așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #%d)",
			qtyItem(r.InStock, item), qtyItem(r.ToBuy, item), r.ID))
	} else {
		e.reply(ctx, u, fmt.Sprintf("Nu avem %s pe stoc. Pentru %s așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #%d)",
			item.Display, allQty(r.Qty, item), r.ID))
	}

	id := strconv.FormatInt(r.ID, 10)
	approve, reject := "approve:"+id, "reject:"+id
	text := fmt.Sprintf("🛒 Cerere #%d de la %s (șantier %s): trebuie %s %s %s. Sunteți de acord?",
		r.ID, u.Name, r.Site, bought(r.ToBuy, item), qtyItem(r.ToBuy, item), onStock(r.InStock))
	params := []string{u.Name, strconv.Itoa(r.ToBuy), item.Display, r.Site, id}
	for _, a := range e.dir.Accountants() {
		m := domain.Outbound{To: a.Phone, Kind: domain.OutButtons, Text: text,
			Buttons: []domain.Button{{ID: approve, Title: "Aprob"}, {ID: reject, Title: "Resping"}}}
		if _, err := e.ob.Send(ctx, m, outbox.KindApproval, params, []string{approve, reject}); err != nil {
			log.Printf("workflow: approval to %s: %v", a.Phone, err)
			e.logEvent(ctx, "send_error", fmt.Sprintf("%s: %v", a.Phone, err))
		}
	}
}
