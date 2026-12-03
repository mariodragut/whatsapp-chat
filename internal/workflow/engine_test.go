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

func catalogItem(t *testing.T, key string) assistant.CatalogItem {
	t.Helper()
	for _, c := range assistant.DefaultCatalog() {
		if c.Key == key {
			return c
		}
	}
	t.Fatalf("no catalog item %q", key)
	return assistant.CatalogItem{}
}

func TestQtyItem(t *testing.T) {
	casti := catalogItem(t, "casti")
	cases := map[int]string{
		1: "1 cască", 2: "2 căști", 15: "15 căști", 19: "19 căști", 20: "20 de căști", 30: "30 de căști",
		100: "100 de căști", 101: "101 căști", 119: "119 căști", 120: "120 de căști", 200: "200 de căști",
	}
	for n, want := range cases {
		if got := qtyItem(n, casti); got != want {
			t.Errorf("qtyItem(%d) = %q, want %q", n, got, want)
		}
	}
	if got := qtyItem(1, catalogItem(t, "manusi")); got != "1 pereche de mănuși" {
		t.Errorf("manusi 1 = %q", got)
	}
	if got := qtyItem(40, catalogItem(t, "ciment")); got != "40 de saci de ciment" {
		t.Errorf("ciment 40 = %q", got)
	}
}

func TestAgreement(t *testing.T) {
	f, m := catalogItem(t, "casti"), catalogItem(t, "ciment")
	cases := []struct{ got, want string }{
		{theQty(30, f), "Cele 30 de căști"},
		{theQty(30, m), "Cei 30 de saci de ciment"},
		{theQty(1, f), "1 cască"},
		{allQty(30, f), "toate cele 30 de căști"},
		{allQty(3, m), "toți cei 3 saci de ciment"},
		{allQty(1, m), "1 sac de ciment"},
		{theInStock(15, f), "Cele 15 de pe stoc"},
		{theInStock(15, m), "Cei 15 de pe stoc"},
		{theInStock(1, f), "Cea de pe stoc"},
		{theInStock(1, m), "Cel de pe stoc"},
		{bought(15, f), "cumpărate"},
		{bought(15, m), "cumpărați"},
		{bought(1, f), "cumpărată"},
		{bought(1, m), "cumpărat"},
		{willArrive(1), "va"},
		{willArrive(2), "vor"},
		{onStock(0), "(nimic pe stoc)"},
		{onStock(1), "(1 este pe stoc)"},
		{onStock(15), "(15 sunt pe stoc)"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: got %q, want %q", i, c.got, c.want)
		}
	}
}

func TestParseButton(t *testing.T) {
	cases := []struct {
		in    string
		state domain.RequestState
		id    int64
		ok    bool
	}{
		{"approve:1", domain.StateApproved, 1, true},
		{"reject:42", domain.StateRejected, 42, true},
		{"approve:abc", "", 0, false},
		{"approve:", "", 0, false},
		{"approve:1:2", "", 0, false},
		{"approve:0", "", 0, false},
		{"reject:-1", "", 0, false},
		{"approve", "", 0, false},
		{"delete:1", "", 0, false},
		{"", "", 0, false},
	}
	for _, c := range cases {
		s, id, ok := parseButton(c.in)
		if s != c.state || id != c.id || ok != c.ok {
			t.Errorf("parseButton(%q) = %q, %d, %v; want %q, %d, %v", c.in, s, id, ok, c.state, c.id, c.ok)
		}
	}
}

func TestMasculineAndSingularMessages(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.stock.levels["ciment"] = 15
	e.text(smPhone, "vreau 40 de saci de ciment pe șantierul Pipera") // #1 partial, masculine
	e.button(acc1Phone, "reject:1")
	e.stock.levels["ciment"] = 0
	e.text(smPhone, "vreau 40 de saci de ciment pe șantierul Pipera") // #2 zero stock
	e.button(acc1Phone, "approve:2")
	e.stock.levels["casti"] = 1
	e.text(smPhone, "vreau 2 căști pe șantierul Pipera") // #3: 1 on stock, 1 to buy
	e.button(acc1Phone, "reject:3")
	e.text(smPhone, "vreau o cască pe șantierul Pipera") // #4: nothing left, 1 to buy
	e.button(acc1Phone, "approve:4")
	e.stock.levels["casti"] = 5
	e.text(smPhone, "vreau o cască pe șantierul Pipera") // #5: fully in stock
	e.stock.levels["ciment"] = 50
	e.text(smPhone, "vreau 40 de saci de ciment pe șantierul Pipera") // #6: fully in stock

	eqStrings(t, "requester", e.rec.texts(smPhone), []string{
		"Avem pe stoc 15 saci de ciment. Pentru încă 25 de saci de ciment așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)",
		"❌ Achiziția pentru 25 de saci de ciment a fost respinsă de contabilitate. Cei 15 de pe stoc vor ajunge în aproximativ 2 zile.",
		"Nu avem saci de ciment pe stoc. Pentru toți cei 40 de saci de ciment așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #2)",
		"✅ Achiziția a fost aprobată. Cei 40 de saci de ciment vor ajunge pe șantierul Pipera în aproximativ 5 zile.",
		"Avem pe stoc 1 cască. Pentru încă 1 cască așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #3)",
		"❌ Achiziția pentru 1 cască a fost respinsă de contabilitate. Cea de pe stoc va ajunge în aproximativ 2 zile.",
		"Nu avem căști pe stoc. Pentru 1 cască așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #4)",
		"✅ Achiziția a fost aprobată. 1 cască va ajunge pe șantierul Pipera în aproximativ 5 zile.",
		"✅ Avem pe stoc 1 cască. Va ajunge pe șantierul Pipera în aproximativ 2 zile. (cererea #5)",
		"✅ Avem pe stoc toți cei 40 de saci de ciment. Vor ajunge pe șantierul Pipera în aproximativ 2 zile. (cererea #6)",
	})
	var buttons []string
	for _, m := range e.rec.to(acc2Phone) {
		if m.Kind == domain.OutButtons {
			buttons = append(buttons, m.Text)
		}
	}
	eqStrings(t, "acc2 approvals", buttons, []string{
		"🛒 Cerere #1 de la Ion Popescu (șantier Pipera): trebuie cumpărați 25 de saci de ciment (15 sunt pe stoc). Sunteți de acord?",
		"🛒 Cerere #2 de la Ion Popescu (șantier Pipera): trebuie cumpărați 40 de saci de ciment (nimic pe stoc). Sunteți de acord?",
		"🛒 Cerere #3 de la Ion Popescu (șantier Pipera): trebuie cumpărată 1 cască (1 este pe stoc). Sunteți de acord?",
		"🛒 Cerere #4 de la Ion Popescu (șantier Pipera): trebuie cumpărată 1 cască (nimic pe stoc). Sunteți de acord?",
	})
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
		"Avem pe stoc 15 căști. Pentru încă 15 căști așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)",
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
		"Nu avem căști pe stoc. Pentru toate cele 30 de căști așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)",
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
	eqStrings(t, "acc1 last", a1[len(a1)-1:], []string{"Decizia a fost transmisă către Ion Popescu."})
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
	eqStrings(t, "acc2 last", a2[len(a2)-1:], []string{"Decizia a fost transmisă către Ion Popescu."})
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

func TestSiteManagerTypedApprovalIsForbidden(t *testing.T) {
	e := newEnv(t, nil)
	e.warm()
	e.text(smPhone, ask30)
	e.text(smPhone, "approve:1")
	e.text(smPhone, " reject:1 ")

	if r := e.request(1); r.State != domain.StateAwaiting {
		t.Fatalf("state = %s, want awaiting", r.State)
	}
	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester last", sm[len(sm)-2:], []string{
		"Doar contabilitatea poate aproba achiziții.",
		"Doar contabilitatea poate aproba achiziții.",
	})
	if n := e.events("forbidden_approval"); n != 2 {
		t.Fatalf("forbidden_approval events = %d, want 2", n)
	}

	// The forged text never reaches the assistant: an erroring assistant
	// would otherwise produce the generic error reply.
	e2 := newEnv(t, errAssistant{})
	e2.text(smPhone, "approve:7")
	eqStrings(t, "requester", e2.rec.texts(smPhone), []string{"Doar contabilitatea poate aproba achiziții."})
	if e2.events("assistant_error") != 0 || e2.events("forbidden_approval") != 1 {
		t.Fatal("forged approval was passed to the assistant")
	}
}

func TestDays(t *testing.T) {
	for n, want := range map[int]string{1: "1 zi", 2: "2 zile", 5: "5 zile", 19: "19 zile", 20: "20 de zile", 101: "101 zile"} {
		if got := days(n); got != want {
			t.Errorf("days(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestOneDayETA(t *testing.T) {
	e := newEnv(t, nil)
	e.eng.cfg = Config{EtaStockDays: 1, EtaPurchaseDays: 1}
	e.warm()
	e.stock.levels["casti"] = 50
	e.text(smPhone, ask30) // #1 fully in stock
	e.stock.levels["casti"] = 0
	e.text(smPhone, ask30) // #2 nothing in stock
	e.button(acc1Phone, "approve:2")

	sm := e.rec.texts(smPhone)
	eqStrings(t, "requester", []string{sm[0], sm[len(sm)-1]}, []string{
		"✅ Avem pe stoc toate cele 30 de căști. Vor ajunge pe șantierul Pipera în aproximativ 1 zi. (cererea #1)",
		"✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 1 zi.",
	})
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
	a1 := e.rec.texts(acc1Phone)
	eqStrings(t, "approver confirmation", a1[len(a1)-1:], []string{"Decizia va fi transmisă când Ion Popescu revine în conversație."})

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
	eqStrings(t, "requester", e.rec.texts(smPhone), []string{"Vă rugăm să încercați din nou."})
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
