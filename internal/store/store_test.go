package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesDir(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "dir", "app.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestRequestRoundtrip(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	r := &domain.Request{Requester: "+40700", Item: "ciment", Site: "A", Qty: 10, InStock: 4, ToBuy: 6, State: domain.StateReserved}
	if err := s.CreateRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	if r.ID == 0 || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
		t.Fatalf("not set: %+v", r)
	}
	got, err := s.GetRequest(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Item != "ciment" || got.Qty != 10 || got.ToBuy != 6 || got.State != domain.StateReserved {
		t.Fatalf("got %+v", got)
	}
	got.State = domain.StateAwaiting
	if err := s.UpdateRequest(ctx, got); err != nil {
		t.Fatal(err)
	}
	g2, _ := s.GetRequest(ctx, r.ID)
	if g2.State != domain.StateAwaiting {
		t.Fatalf("got %+v", g2)
	}
	if _, err := s.GetRequest(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := s.UpdateRequest(ctx, domain.Request{ID: 999}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestDecideOnce(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	r := &domain.Request{Requester: "+40700", Item: "x", State: domain.StateAwaiting}
	s.CreateRequest(ctx, r)
	got, ok, err := s.DecideRequest(ctx, r.ID, domain.StateApproved, "Ana")
	if err != nil || !ok || got.State != domain.StateApproved || got.DecidedBy != "Ana" {
		t.Fatalf("first: %+v %v %v", got, ok, err)
	}
	got, ok, err = s.DecideRequest(ctx, r.ID, domain.StateRejected, "Dan")
	if err != nil || ok || got.State != domain.StateApproved || got.DecidedBy != "Ana" {
		t.Fatalf("second: %+v %v %v", got, ok, err)
	}
	if _, _, err := s.DecideRequest(ctx, 999, domain.StateApproved, "Ana"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestListRequests(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	for _, who := range []string{"a", "b", "a"} {
		s.CreateRequest(ctx, &domain.Request{Requester: who, Item: "i", State: domain.StateReserved})
	}
	all, _ := s.ListRequests(ctx, "")
	if len(all) != 3 || all[0].ID < all[1].ID {
		t.Fatalf("all: %+v", all)
	}
	a, _ := s.ListRequests(ctx, "a")
	if len(a) != 2 {
		t.Fatalf("a: %+v", a)
	}
}

func TestLastInbound(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	if _, ok, err := s.LastInbound(ctx, "+1"); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s.SetLastInbound(ctx, "+1", at)
	s.SetLastInbound(ctx, "+1", at.Add(time.Hour))
	got, ok, _ := s.LastInbound(ctx, "+1")
	if !ok || !got.Equal(at.Add(time.Hour)) {
		t.Fatalf("%v %v", got, ok)
	}
}

func TestLastInboundNeverMovesBackwards(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	// Whole second vs. fractional second: "05Z" sorts after "05.5Z" as TEXT,
	// so a lexical MAX would get this wrong.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	later := at.Add(500 * time.Millisecond)
	for _, c := range []struct {
		set  time.Time
		want time.Time
	}{
		{later, later},
		{at, later},                    // older: ignored
		{later.Add(-time.Hour), later}, // much older: ignored
		{later, later},                 // equal: no change
		{later.Add(time.Second), later.Add(time.Second)},
	} {
		if err := s.SetLastInbound(ctx, "+1", c.set); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := s.LastInbound(ctx, "+1"); !got.Equal(c.want) {
			t.Fatalf("after set %v: got %v want %v", c.set, got, c.want)
		}
	}
	// ForceLastInbound may move it back (the dashboard's "age" action).
	old := at.Add(-48 * time.Hour)
	if err := s.ForceLastInbound(ctx, "+1", old); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LastInbound(ctx, "+1"); !got.Equal(old) {
		t.Fatalf("force: got %v want %v", got, old)
	}
	// A fresh number works with both.
	if err := s.ForceLastInbound(ctx, "+2", at); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.LastInbound(ctx, "+2"); !ok || !got.Equal(at) {
		t.Fatalf("+2: got %v %v", got, ok)
	}
}

func TestMarkProcessed(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	a, _ := s.MarkProcessed(ctx, "m1")
	b, _ := s.MarkProcessed(ctx, "m1")
	if !a || b {
		t.Fatalf("%v %v", a, b)
	}
}

func TestQueueFIFO(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	s.Enqueue(ctx, domain.Outbound{To: "+1", Kind: domain.OutText, Text: "one"})
	s.Enqueue(ctx, domain.Outbound{To: "+2", Kind: domain.OutText, Text: "other"})
	s.Enqueue(ctx, domain.Outbound{To: "+1", Kind: domain.OutButtons, Text: "two",
		Buttons: []domain.Button{{ID: "approve:1", Title: "Ok"}}})
	l, _ := s.ListQueue(ctx)
	if len(l) != 3 || l[0].To != "+1" || l[0].Msg.Text != "one" {
		t.Fatalf("list %+v", l)
	}
	got, err := s.TakeQueue(ctx, "+1")
	if err != nil || len(got) != 2 || got[0].Text != "one" || got[1].Text != "two" || got[1].Buttons[0].ID != "approve:1" {
		t.Fatalf("%+v %v", got, err)
	}
	again, _ := s.TakeQueue(ctx, "+1")
	if len(again) != 0 {
		t.Fatalf("not empty %+v", again)
	}
	if l, _ := s.ListQueue(ctx); len(l) != 1 {
		t.Fatalf("other kept: %+v", l)
	}
}

func TestConv(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	if v, err := s.LoadConv(ctx, "+1"); v != "" || err != nil {
		t.Fatalf("%q %v", v, err)
	}
	s.SaveConv(ctx, "+1", `{"a":1}`)
	s.SaveConv(ctx, "+1", `{"a":2}`)
	if v, _ := s.LoadConv(ctx, "+1"); v != `{"a":2}` {
		t.Fatal(v)
	}
}

func TestEvents(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	for _, k := range []string{"a", "b", "c"} {
		s.LogEvent(ctx, k, "d")
	}
	ev, _ := s.RecentEvents(ctx, 2)
	if len(ev) != 2 || ev[0].Kind != "c" || ev[1].Kind != "b" || ev[0].At.IsZero() {
		t.Fatalf("%+v", ev)
	}
}
