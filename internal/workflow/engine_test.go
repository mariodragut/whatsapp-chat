package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/assistant"
	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

const (
	smPhone   = "40711111111"
	acc1Phone = "40722222222"
	acc2Phone = "40733333333"
	unkPhone  = "40799999999"
)

// recorder is a transport.Sender that records every outbound message.
type recorder struct {
	mu   sync.Mutex
	msgs []domain.Outbound
}

func (r *recorder) Send(_ context.Context, m domain.Outbound) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *recorder) to(phone string) []domain.Outbound {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.Outbound
	for _, m := range r.msgs {
		if m.To == phone {
			out = append(out, m)
		}
	}
	return out
}

func (r *recorder) texts(phone string) []string {
	var out []string
	for _, m := range r.to(phone) {
		out = append(out, m.Text)
	}
	return out
}

type reservation struct {
	item string
	qty  int
	id   int64
}

type fakeStock struct {
	mu       sync.Mutex
	levels   map[string]int
	checkErr error
	reserves []reservation
}

func (f *fakeStock) Check(_ context.Context, item string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkErr != nil {
		return 0, f.checkErr
	}
	return f.levels[item], nil
}

func (f *fakeStock) Reserve(_ context.Context, item string, qty int, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.levels[item] -= qty
	f.reserves = append(f.reserves, reservation{item, qty, id})
	return nil
}

type errAssistant struct{}

func (errAssistant) Handle(context.Context, assistant.Turn) (assistant.Result, error) {
	return assistant.Result{}, errors.New("boom")
}

type env struct {
	t     *testing.T
	ctx   context.Context
	st    *store.Store
	dir   *users.Directory
	ob    *outbox.Outbox
	rec   *recorder
	raw   *recorder
	stock *fakeStock
	eng   *Engine
	now   time.Time
	seq   int
}

const usersYAML = `users:
- {phone: '+40 711 111 111', name: Ion Popescu, role: site_manager, site: Pipera, channel: sim}
- {phone: '40722222222', name: Maria Ionescu, role: accountant, channel: sim}
- {phone: '40733333333', name: Elena Dobre, role: accountant, channel: whatsapp}
`

func writeUsers(t *testing.T, y string) *users.Directory {
	t.Helper()
	p := filepath.Join(t.TempDir(), "users.yaml")
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(p, domain.ChannelSim)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newEnv(t *testing.T, as assistant.Assistant) *env {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{
		t: t, ctx: context.Background(), st: st,
		dir:   writeUsers(t, usersYAML),
		rec:   &recorder{},
		raw:   &recorder{},
		stock: &fakeStock{levels: map[string]int{"casti": 15}},
		now:   time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	senders := map[domain.Channel]transport.Sender{domain.ChannelSim: e.rec, domain.ChannelWhatsApp: e.rec}
	e.ob = outbox.New(st, e.dir, senders, outbox.Config{Window: 24 * time.Hour, TplPing: "hello_world"}, func() time.Time { return e.now })
	cat := assistant.DefaultCatalog()
	if as == nil {
		as = assistant.NewRules(cat)
	}
	e.eng = New(st, e.dir, as, e.stock, e.ob, Config{EtaStockDays: 2, EtaPurchaseDays: 5}, cat)
	e.eng.RawSend = func(ctx context.Context, _ domain.Channel, m domain.Outbound) error { return e.raw.Send(ctx, m) }
	return e
}

// warm opens the accountants' 24h windows, as if they had written recently.
func (e *env) warm() {
	for _, p := range []string{acc1Phone, acc2Phone} {
		if err := e.ob.OnInbound(e.ctx, p, e.now); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) nextID() string {
	e.seq++
	return fmt.Sprintf("m-%d", e.seq)
}

func (e *env) text(from, txt string) {
	e.eng.HandleInbound(e.ctx, domain.Inbound{ID: e.nextID(), From: from, Kind: domain.InText, Text: txt, At: e.now, Channel: domain.ChannelSim})
}

func (e *env) button(from, id string) {
	e.eng.HandleInbound(e.ctx, domain.Inbound{ID: e.nextID(), From: from, Kind: domain.InButton, ButtonID: id, At: e.now, Channel: domain.ChannelSim})
}

func (e *env) request(id int64) domain.Request {
	e.t.Helper()
	r, err := e.st.GetRequest(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) events(kind string) int {
	e.t.Helper()
	evs, err := e.st.RecentEvents(e.ctx, 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func eqStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n---\n") != strings.Join(want, "\n---\n") {
		t.Fatalf("%s:\n got: %q\nwant: %q", what, got, want)
	}
}

const ask30 = "vreau 30 de căști pe șantierul Pipera"

func TestQtyItem(t *testing.T) {
	cases := map[int]string{
		1: "1 căști", 15: "15 căști", 19: "19 căști", 20: "20 de căști", 30: "30 de căști",
		100: "100 de căști", 101: "101 căști", 119: "119 căști", 120: "120 de căști", 200: "200 de căști",
	}
	for n, want := range cases {
		if got := qtyItem(n, "căști"); got != want {
			t.Errorf("qtyItem(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestPartialStock(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)

	r := e.request(1)
	if r.State != domain.StateAwaiting || r.Qty != 30 || r.InStock != 15 || r.ToBuy != 15 || r.Site != "Pipera" || r.Item != "casti" || r.Requester != smPhone {
		t.Fatalf("request = %+v", r)
	}
	if len(e.stock.reserves) != 1 || e.stock.reserves[0] != (reservation{"casti", 15, 1}) {
		t.Fatalf("reserves = %+v", e.stock.reserves)
	}
	eqStrings(t, "requester", e.rec.texts(smPhone), []string{
		"Avem pe stoc 15 căști. Pentru restul de 15 așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)",
	})
	for _, p := range []string{acc1Phone, acc2Phone} {
		ms := e.rec.to(p)
		if len(ms) != 1 {
			t.Fatalf("accountant %s got %d messages", p, len(ms))
		}
		m := ms[0]
		if m.Kind != domain.OutButtons {
			t.Fatalf("kind = %s", m.Kind)
		}
		if want := "🛒 Cerere #1 de la Ion Popescu (șantier Pipera): trebuie cumpărate 15 căști (15 sunt pe stoc). Sunteți de acord?"; m.Text != want {
			t.Fatalf("text = %q", m.Text)
		}
		wantB := []domain.Button{{ID: "approve:1", Title: "Aprob"}, {ID: "reject:1", Title: "Resping"}}
		if fmt.Sprint(m.Buttons) != fmt.Sprint(wantB) {
			t.Fatalf("buttons = %+v", m.Buttons)
		}
	}
}

func TestFullStock(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["casti"] = 50
	e.text(smPhone, ask30)

	r := e.request(1)
	if r.State != domain.StateReserved || r.InStock != 30 || r.ToBuy != 0 {
		t.Fatalf("request = %+v", r)
	}
	if len(e.stock.reserves) != 1 || e.stock.reserves[0] != (reservation{"casti", 30, 1}) {
		t.Fatalf("reserves = %+v", e.stock.reserves)
	}
	eqStrings(t, "requester", e.rec.texts(smPhone), []string{
		"✅ Avem pe stoc toate cele 30 de căști. Vor ajunge pe șantierul Pipera în aproximativ 2 zile. (cererea #1)",
	})
	if n := len(e.rec.to(acc1Phone)) + len(e.rec.to(acc2Phone)); n != 0 {
		t.Fatalf("accountants got %d messages", n)
	}
}

func TestZeroStock(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["casti"] = 0
	e.text(smPhone, ask30)

	r := e.request(1)
	if r.State != domain.StateAwaiting || r.InStock != 0 || r.ToBuy != 30 {
		t.Fatalf("request = %+v", r)
	}
	if len(e.stock.reserves) != 0 {
		t.Fatalf("reserves = %+v", e.stock.reserves)
	}
	eqStrings(t, "requester", e.rec.texts(smPhone), []string{
		"Nu avem pe stoc căști. Pentru toate cele 30 de căști așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)",
	})
	eqStrings(t, "acc1", e.rec.texts(acc1Phone), []string{
		"🛒 Cerere #1 de la Ion Popescu (șantier Pipera): trebuie cumpărate 30 de căști (nimic pe stoc). Sunteți de acord?",
	})
}

func TestApprove(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)
	e.button(acc1Phone, "approve:1")

	r := e.request(1)
	if r.State != domain.StateApproved || r.DecidedBy != acc1Phone {
		t.Fatalf("request = %+v", r)
	}
	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester last", sm[len(sm)-1:], []string{
		"✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile.",
	})
	a2 := e.rec.texts(acc2Phone)
	eqStrings(t, "acc2 last", a2[len(a2)-1:], []string{"Cererea #1 a fost aprobată de Maria Ionescu."})
	a1 := e.rec.texts(acc1Phone)
	eqStrings(t, "acc1 last", a1[len(a1)-1:], []string{"Ați aprobat cererea #1. Ion Popescu a fost anunțat."})
}

func TestRejectPartial(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)
	e.button(acc2Phone, "reject:1")

	r := e.request(1)
	if r.State != domain.StateRejected || r.DecidedBy != acc2Phone {
		t.Fatalf("request = %+v", r)
	}
	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester last", sm[len(sm)-1:], []string{
		"❌ Achiziția pentru 15 căști a fost respinsă de contabilitate. Cele 15 de pe stoc vor ajunge în aproximativ 2 zile.",
	})
	a1 := e.rec.texts(acc1Phone)
	eqStrings(t, "acc1 last", a1[len(a1)-1:], []string{"Cererea #1 a fost respinsă de Elena Dobre."})
	a2 := e.rec.texts(acc2Phone)
	eqStrings(t, "acc2 last", a2[len(a2)-1:], []string{"Ați respins cererea #1. Ion Popescu a fost anunțat."})
}

func TestRejectZeroStock(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["casti"] = 0
	e.text(smPhone, ask30)
	e.button(acc1Phone, "reject:1")

	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester last", sm[len(sm)-1:], []string{
		"❌ Achiziția pentru 30 de căști a fost respinsă de contabilitate.",
	})
}

func TestDuplicateInbound(t *testing.T) { // RF 1
	e := newEnv(t, nil)
	e.warm()
	in := domain.Inbound{ID: "wamid.dup", From: smPhone, Kind: domain.InText, Text: ask30, At: e.now, Channel: domain.ChannelWhatsApp}
	e.eng.HandleInbound(e.ctx, in)
	e.eng.HandleInbound(e.ctx, in)

	rs, err := e.st.ListRequests(e.ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 {
		t.Fatalf("requests = %d, want 1", len(rs))
	}
	if n := len(e.rec.to(smPhone)); n != 1 {
		t.Fatalf("requester got %d messages, want 1", n)
	}
	if n := len(e.rec.to(acc1Phone)); n != 1 {
		t.Fatalf("acc1 got %d messages, want 1", n)
	}
}

func TestSiteManagerCannotApprove(t *testing.T) { // RF 3
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)
	e.button(smPhone, "approve:1")

	if r := e.request(1); r.State != domain.StateAwaiting {
		t.Fatalf("state = %s, want awaiting", r.State)
	}
	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester last", sm[len(sm)-1:], []string{"Doar contabilitatea poate aproba achiziții."})
	if e.events("forbidden_approval") != 1 {
		t.Fatal("forbidden_approval event not logged")
	}
}

func TestSecondApprovalIsIdempotent(t *testing.T) { // RF 2
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)
	e.button(acc1Phone, "approve:1")
	e.button(acc2Phone, "approve:1")
	e.button(acc2Phone, "reject:1")

	if r := e.request(1); r.State != domain.StateApproved || r.DecidedBy != acc1Phone {
		t.Fatalf("request = %+v", r)
	}
	a2 := e.rec.texts(acc2Phone)
	eqStrings(t, "acc2 last two", a2[len(a2)-2:], []string{
		"Cererea #1 a fost deja aprobată de Maria Ionescu.",
		"Cererea #1 a fost deja aprobată de Maria Ionescu.",
	})
	if n := len(e.rec.to(smPhone)); n != 2 {
		t.Fatalf("requester got %d messages, want 2 (request reply + one approval)", n)
	}
}

func TestUnknownButtonTargets(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["casti"] = 50
	e.text(smPhone, ask30) // #1 reserved, never awaited approval
	e.button(acc1Phone, "approve:1")
	e.button(acc1Phone, "approve:99")
	e.button(acc1Phone, "bogus")

	eqStrings(t, "acc1", e.rec.texts(acc1Phone), []string{
		"Cererea #1 nu așteaptă aprobare.",
		"Cererea #99 nu există.",
		"Nu am înțeles acțiunea.",
	})
	if r := e.request(1); r.State != domain.StateReserved {
		t.Fatalf("state = %s", r.State)
	}
}

func TestUnauthorizedNumber(t *testing.T) {
	e := newEnv(t, nil)
	e.text(unkPhone, "vreau 30 de căști")
	e.text("+"+unkPhone, "alo?")

	ms := e.raw.to(unkPhone)
	if len(ms) != 1 || ms[0].Text != "Numărul dvs. nu este autorizat să folosească acest asistent." || ms[0].Kind != domain.OutText {
		t.Fatalf("raw = %+v", ms)
	}
	if len(e.rec.msgs) != 0 {
		t.Fatalf("outbox sent %+v", e.rec.msgs)
	}
	if e.events("unauthorized") != 2 {
		t.Fatalf("unauthorized events = %d, want 2", e.events("unauthorized"))
	}
	if rs, _ := e.st.ListRequests(e.ctx, ""); len(rs) != 0 {
		t.Fatalf("requests = %+v", rs)
	}
}

func TestUnauthorizedWithoutRawSend(t *testing.T) {
	e := newEnv(t, nil)
	e.eng.RawSend = nil
	e.text(unkPhone, "salut")
	if e.events("unauthorized") != 1 {
		t.Fatal("unauthorized event not logged")
	}
}

func TestApprovalAfterWindowClosedIsQueued(t *testing.T) { // RF 4
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)

	e.now = e.now.Add(25 * time.Hour)
	e.button(acc1Phone, "approve:1")

	eta := "✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile."
	for _, m := range e.rec.to(smPhone) {
		if m.Text == eta {
			t.Fatal("ETA delivered while the requester's window was closed")
		}
	}
	q, err := e.st.ListQueue(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued := false
	for _, m := range q {
		if m.To == smPhone && m.Msg.Text == eta {
			queued = true
		}
	}
	if !queued {
		t.Fatalf("ETA not queued: %+v", q)
	}
	pinged := false
	for _, m := range e.rec.to(smPhone) {
		if m.Kind == domain.OutTemplate && m.Template != nil && m.Template.Name == "hello_world" {
			pinged = true
		}
	}
	if !pinged {
		t.Fatal("requester was not pinged")
	}

	e.now = e.now.Add(time.Minute)
	e.text(smPhone, "mulțumesc")
	sm := e.rec.texts(smPhone)
	found := false
	for _, s := range sm {
		if s == eta {
			found = true
		}
	}
	if !found {
		t.Fatalf("ETA not delivered after requester wrote: %q", sm)
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["casti"] = 50
	e.text(smPhone, ask30)                                   // #1 reserved, 20 left
	e.text(smPhone, "vreau 30 de căști pe șantierul Pipera") // #2 awaiting
	e.button(acc1Phone, "reject:2")
	e.text(smPhone, "status")

	sm := e.rec.texts(smPhone)
	want := "Ultimele cereri:\n#2 · 30 de căști · Pipera · respinsă\n#1 · 30 de căști · Pipera · rezervată"
	if sm[len(sm)-1] != want {
		t.Fatalf("status = %q", sm[len(sm)-1])
	}
}

func TestStatusEmptyAndCapped(t *testing.T) {
	e := newEnv(t, nil)
	e.text(smPhone, "status")
	sm := e.rec.texts(smPhone)
	if sm[0] != "Nu aveți încă nicio cerere." {
		t.Fatalf("status = %q", sm[0])
	}
	e.stock.levels["casti"] = 1000
	for i := 0; i < 7; i++ {
		e.text(smPhone, "vreau 2 căști pe șantierul Pipera")
	}
	e.text(smPhone, "status")
	sm = e.rec.texts(smPhone)
	lines := strings.Split(sm[len(sm)-1], "\n")
	if len(lines) != 6 || !strings.HasPrefix(lines[1], "#7 · 2 căști") || !strings.HasPrefix(lines[5], "#3 ") {
		t.Fatalf("status = %q", lines)
	}
}

func TestStockError(t *testing.T) {
	e := newEnv(t, nil)
	e.stock.checkErr = errors.New("down")
	e.text(smPhone, ask30)

	eqStrings(t, "requester", e.rec.texts(smPhone), []string{"Nu pot verifica stocul acum, încercați din nou în câteva minute."})
	if rs, _ := e.st.ListRequests(e.ctx, ""); len(rs) != 0 {
		t.Fatalf("requests = %+v", rs)
	}
	if e.events("stock_error") != 1 {
		t.Fatal("stock_error event not logged")
	}
}

func TestAssistantError(t *testing.T) {
	e := newEnv(t, errAssistant{})
	e.text(smPhone, "orice")
	eqStrings(t, "requester", e.rec.texts(smPhone), []string{"A apărut o eroare. Vă rog încercați din nou."})
	if e.events("assistant_error") != 1 {
		t.Fatal("assistant_error event not logged")
	}
}

func TestConversationStateIsSaved(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, "vreau căști")
	e.text(smPhone, "30")
	e.text(smPhone, "Pipera")
	if r := e.request(1); r.Qty != 30 || r.Item != "casti" {
		t.Fatalf("request = %+v", r)
	}
}

func TestAccountantTextGetsHelp(t *testing.T) {
	e := newEnv(t, nil)
	e.text(acc1Phone, "salut")
	eqStrings(t, "acc1", e.rec.texts(acc1Phone), []string{accountantHelp})
	if !strings.Contains(accountantHelp, "Aprob") || !strings.Contains(accountantHelp, "Resping") {
		t.Fatalf("help = %q", accountantHelp)
	}
}
