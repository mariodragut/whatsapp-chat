package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/assistant"
	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/stock"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/sim"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

// stack is the real wiring: store, users, Rules, Dummy stock over HTTP, sim Hub, Outbox.
type stack struct {
	t     *testing.T
	ctx   context.Context
	eng   *Engine
	hub   *sim.Hub
	dummy *stock.Dummy
	st    *store.Store
	seq   int
}

func newStack(t *testing.T) *stack {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	p := filepath.Join(t.TempDir(), "users.yaml")
	y := `users:
- {phone: '40711111111', name: Ion Popescu, role: site_manager, site: Pipera, channel: sim}
- {phone: '40722222222', name: Maria Ionescu, role: accountant, channel: sim}
- {phone: '40733333333', name: Elena Dobre, role: accountant, channel: sim}
`
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(p, domain.ChannelSim)
	if err != nil {
		t.Fatal(err)
	}

	dummy := stock.NewDummy(map[string]int{"casti": 15, "manusi": 100})
	srv := httptest.NewServer(http.StripPrefix("/dummy/stock", dummy.Handler()))
	t.Cleanup(srv.Close)
	sk := stock.NewHTTP(srv.URL+"/dummy/stock", srv.Client())

	hub := sim.NewHub()
	ob := outbox.New(st, dir, map[domain.Channel]transport.Sender{domain.ChannelSim: hub, domain.ChannelWhatsApp: hub},
		outbox.Config{Window: 24 * time.Hour, TplPing: "hello_world"}, nil)
	cat := assistant.DefaultCatalog()
	eng := New(st, dir, assistant.NewRules(cat), sk, ob, Config{EtaStockDays: 2, EtaPurchaseDays: 5}, cat)
	eng.RawSend = func(ctx context.Context, _ domain.Channel, m domain.Outbound) error { return hub.Send(ctx, m) }
	return &stack{t: t, ctx: ctx, eng: eng, hub: hub, dummy: dummy, st: st}
}

func (s *stack) in(from string, kind domain.InboundKind, payload string) {
	s.seq++
	in := domain.Inbound{ID: fmt.Sprintf("e2e-%d", s.seq), From: from, Kind: kind, At: time.Now(), Channel: domain.ChannelSim}
	if kind == domain.InButton {
		in.ButtonID = payload
	} else {
		in.Text = payload
	}
	s.eng.HandleInbound(s.ctx, in)
}

// history reads the hub's history through its HTTP handler, as the simulator UI does.
func (s *stack) history() []sim.Entry {
	s.t.Helper()
	rr := httptest.NewRecorder()
	s.hub.Handler(func(context.Context, domain.Inbound) {}).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/history", nil))
	if rr.Code != http.StatusOK {
		s.t.Fatalf("history status %d", rr.Code)
	}
	var out []sim.Entry
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

type wantMsg struct {
	phone, text string
	buttons     []domain.Button
}

func assertHistory(t *testing.T, got []sim.Entry, want []wantMsg) {
	t.Helper()
	if len(got) != len(want) {
		for i, e := range got {
			t.Logf("history[%d] %s %s %q", i, e.Dir, e.Phone, e.Msg.Text)
		}
		t.Fatalf("history has %d entries, want %d", len(got), len(want))
	}
	for i, w := range want {
		e := got[i]
		if e.Dir != "out" || e.Phone != w.phone || e.Msg.Text != w.text {
			t.Fatalf("history[%d] = %s %s %q\n want out %s %q", i, e.Dir, e.Phone, e.Msg.Text, w.phone, w.text)
		}
		if fmt.Sprint(e.Msg.Buttons) != fmt.Sprint(w.buttons) {
			t.Fatalf("history[%d] buttons = %+v, want %+v", i, e.Msg.Buttons, w.buttons)
		}
	}
}

var approvalButtons = []domain.Button{{ID: "approve:1", Title: "Aprob"}, {ID: "reject:1", Title: "Resping"}}

const (
	e2eReply    = "Avem pe stoc 15 căști. Pentru restul de 15 așteptăm aprobarea de achiziție. Vă anunț imediat ce primim răspuns. (cererea #1)"
	e2eApproval = "🛒 Cerere #1 de la Ion Popescu (șantier Pipera): trebuie cumpărate 15 căști (15 sunt pe stoc). Sunteți de acord?"
	e2eETA      = "✅ Achiziția a fost aprobată. Cele 30 de căști vor ajunge pe șantierul Pipera în aproximativ 5 zile."
	e2eNotice   = "Cererea #1 a fost aprobată de Maria Ionescu."
	e2eConfirm  = "Ați aprobat cererea #1. Ion Popescu a fost anunțat."
	e2ePing     = "📋 [template hello_world] "
)

// Accountants wrote within the last 24h, so every message goes out directly.
func TestE2EApprovalFlow(t *testing.T) {
	s := newStack(t)
	s.in(acc1Phone, domain.InText, "bună")
	s.in(acc2Phone, domain.InText, "bună")

	s.in(smPhone, domain.InText, "vreau 30 de căști pe șantierul Pipera")
	s.in(acc1Phone, domain.InButton, "approve:1")

	assertHistory(t, s.history(), []wantMsg{
		{acc1Phone, accountantHelp, nil},
		{acc2Phone, accountantHelp, nil},
		{smPhone, e2eReply, nil},
		{acc1Phone, e2eApproval, approvalButtons},
		{acc2Phone, e2eApproval, approvalButtons},
		{smPhone, e2eETA, nil},
		{acc2Phone, e2eNotice, nil},
		{acc1Phone, e2eConfirm, nil},
	})
	if lv := s.dummy.Levels()["casti"]; lv != 0 {
		t.Fatalf("dummy casti = %d, want 0 (15 reserved)", lv)
	}
	r, err := s.st.GetRequest(s.ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != domain.StateApproved || r.DecidedBy != acc1Phone {
		t.Fatalf("request = %+v", r)
	}
}

// Accountants have never written: the approval request is queued and they get
// a hello_world nudge; writing anything flushes the buttons to them.
func TestE2EColdAccountantWindow(t *testing.T) {
	s := newStack(t)
	s.in(smPhone, domain.InText, "vreau 30 de căști pe șantierul Pipera")
	s.in(acc1Phone, domain.InText, "ok")
	s.in(acc1Phone, domain.InButton, "approve:1")

	assertHistory(t, s.history(), []wantMsg{
		{smPhone, e2eReply, nil},
		{acc1Phone, e2ePing, nil},
		{acc2Phone, e2ePing, nil},
		{acc1Phone, e2eApproval, approvalButtons}, // flushed when acc1 wrote
		{acc1Phone, accountantHelp, nil},
		{smPhone, e2eETA, nil},
		{acc1Phone, e2eConfirm, nil}, // acc2's notice is queued, no second ping within 1h
	})
	q, err := s.st.ListQueue(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(q) != 2 || q[0].To != acc2Phone || q[0].Msg.Text != e2eApproval || q[1].Msg.Text != e2eNotice {
		t.Fatalf("queue = %+v", q)
	}
}
