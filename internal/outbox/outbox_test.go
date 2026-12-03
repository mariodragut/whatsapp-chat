package outbox

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/meta"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

type fakeSender struct {
	calls []domain.Outbound
	err   error
}

func (f *fakeSender) Send(_ context.Context, m domain.Outbound) error {
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, m)
	return nil
}

type env struct {
	o   *Outbox
	st  *store.Store
	wa  *fakeSender
	sim *fakeSender
	now time.Time
	ctx context.Context
}

const waPhone = "40700000001"
const simPhone = "40700000002"

func setup(t *testing.T, cfg Config) *env {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	p := filepath.Join(t.TempDir(), "users.yaml")
	y := "users:\n- {phone: '+40700000001', name: A, role: accountant, channel: whatsapp}\n- {phone: '40700000002', name: B, role: accountant, channel: sim}\n"
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(p, domain.ChannelWhatsApp)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, wa: &fakeSender{}, sim: &fakeSender{}, now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), ctx: context.Background()}
	cfg.Window = 24 * time.Hour
	e.o = New(st, dir, map[domain.Channel]transport.Sender{domain.ChannelWhatsApp: e.wa, domain.ChannelSim: e.sim}, cfg, func() time.Time { return e.now })
	return e
}

func txt(to, s string) domain.Outbound { return domain.Outbound{To: to, Kind: domain.OutText, Text: s} }

func TestOpenWindowSent(t *testing.T) {
	e := setup(t, Config{})
	e.st.SetLastInbound(e.ctx, waPhone, e.now.Add(-time.Hour))
	d, err := e.o.Send(e.ctx, txt("+"+waPhone, "hi"), KindChat, nil, nil)
	if err != nil || d != Sent {
		t.Fatalf("got %v %v", d, err)
	}
	if len(e.wa.calls) != 1 || e.wa.calls[0].Text != "hi" {
		t.Fatalf("calls %+v", e.wa.calls)
	}
}

func TestClosedTemplated(t *testing.T) {
	e := setup(t, Config{TplApproval: "approval_tpl", TplLang: "ro"})
	e.st.SetLastInbound(e.ctx, waPhone, e.now.Add(-25*time.Hour))
	d, err := e.o.Send(e.ctx, txt(waPhone, "x"), KindApproval, []string{"a", "b"}, []string{"approve:1", "reject:1"})
	if err != nil || d != Templated {
		t.Fatalf("got %v %v", d, err)
	}
	m := e.wa.calls[0]
	if m.Kind != domain.OutTemplate || m.Template.Name != "approval_tpl" || m.Template.Lang != "ro" ||
		len(m.Template.Params) != 2 || m.Template.ButtonPayloads[1] != "reject:1" {
		t.Fatalf("bad template %+v", m)
	}
}

func TestClosedQueuedAndPingOnce(t *testing.T) {
	e := setup(t, Config{TplPing: "ping_tpl"})
	e.st.SetLastInbound(e.ctx, waPhone, e.now.Add(-25*time.Hour))
	for i := 0; i < 2; i++ {
		d, err := e.o.Send(e.ctx, txt(waPhone, "m"), KindUpdate, nil, nil)
		if err != nil || d != Queued {
			t.Fatalf("got %v %v", d, err)
		}
	}
	if len(e.wa.calls) != 1 || e.wa.calls[0].Template.Name != "ping_tpl" || e.wa.calls[0].Template.Lang != "en_US" {
		t.Fatalf("pings %+v", e.wa.calls)
	}
	q, _ := e.st.ListQueue(e.ctx)
	if len(q) != 2 {
		t.Fatalf("queue %d", len(q))
	}
	e.now = e.now.Add(61 * time.Minute)
	e.o.Send(e.ctx, txt(waPhone, "m"), KindUpdate, nil, nil)
	if len(e.wa.calls) != 2 {
		t.Fatalf("expected second ping after 1h, got %d", len(e.wa.calls))
	}
}

func TestNoLastInboundIsClosed(t *testing.T) {
	e := setup(t, Config{})
	if e.o.WindowOpen(e.ctx, waPhone) {
		t.Fatal("open")
	}
	d, _ := e.o.Send(e.ctx, txt(waPhone, "m"), KindChat, nil, nil)
	if d != Queued || len(e.wa.calls) != 0 {
		t.Fatalf("%v %v", d, e.wa.calls)
	}
}

func TestOnInboundFlushesFIFO(t *testing.T) {
	e := setup(t, Config{TplPing: "p"})
	e.o.Send(e.ctx, txt(waPhone, "one"), KindChat, nil, nil)
	e.o.Send(e.ctx, txt(waPhone, "two"), KindChat, nil, nil)
	e.wa.calls = nil
	if err := e.o.OnInbound(e.ctx, "+"+waPhone, e.now); err != nil {
		t.Fatal(err)
	}
	if len(e.wa.calls) != 2 || e.wa.calls[0].Text != "one" || e.wa.calls[1].Text != "two" {
		t.Fatalf("%+v", e.wa.calls)
	}
	if q, _ := e.st.ListQueue(e.ctx); len(q) != 0 {
		t.Fatal("queue not empty")
	}
}

func TestWindowClosedErrorQueues(t *testing.T) {
	e := setup(t, Config{TplPing: "p"})
	e.st.SetLastInbound(e.ctx, waPhone, e.now.Add(-time.Hour))
	e.wa.err = &meta.APIError{Code: 131047}
	d, err := e.o.Send(e.ctx, txt(waPhone, "m"), KindChat, nil, nil)
	if err != nil || d != Queued {
		t.Fatalf("%v %v", d, err)
	}
	if q, _ := e.st.ListQueue(e.ctx); len(q) != 1 {
		t.Fatal("not queued")
	}
}

func TestOtherErrorNotQueued(t *testing.T) {
	e := setup(t, Config{})
	e.st.SetLastInbound(e.ctx, waPhone, e.now)
	e.wa.err = &meta.APIError{Code: 500}
	if _, err := e.o.Send(e.ctx, txt(waPhone, "m"), KindChat, nil, nil); err == nil {
		t.Fatal("want error")
	}
	if q, _ := e.st.ListQueue(e.ctx); len(q) != 0 {
		t.Fatal("queued")
	}
}

func TestSimUsesSimSender(t *testing.T) {
	e := setup(t, Config{})
	e.st.SetLastInbound(e.ctx, simPhone, e.now)
	d, err := e.o.Send(e.ctx, txt(simPhone, "m"), KindChat, nil, nil)
	if err != nil || d != Sent || len(e.sim.calls) != 1 || len(e.wa.calls) != 0 {
		t.Fatalf("%v %v", d, err)
	}
}

func TestUnknownUser(t *testing.T) {
	e := setup(t, Config{})
	if _, err := e.o.Send(e.ctx, txt("999", "m"), KindChat, nil, nil); err == nil {
		t.Fatal("want error")
	}
}
