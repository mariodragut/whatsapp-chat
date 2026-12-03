package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func TestSendPostCallsHandler(t *testing.T) {
	h := NewHub()
	var got domain.Inbound
	srv := httptest.NewServer(h.Handler(func(_ context.Context, in domain.Inbound) { got = in }))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/send", "application/json", strings.NewReader(`{"from":"+40 722 111 222","text":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got.Kind != domain.InText || got.Text != "hello" || got.From != "40722111222" || got.Channel != domain.ChannelSim || got.ID != "sim-1" {
		t.Fatalf("bad inbound %+v", got)
	}
	resp, _ = http.Post(srv.URL+"/send", "application/json", strings.NewReader(`{"from":"40722111222","button_id":"approve:3"}`))
	resp.Body.Close()
	if got.Kind != domain.InButton || got.ButtonID != "approve:3" {
		t.Fatalf("bad button inbound %+v", got)
	}
}

func TestSendAppearsInHistory(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(h.Handler(func(context.Context, domain.Inbound) {}))
	defer srv.Close()
	_ = h.Send(context.Background(), domain.Outbound{To: "40722111222", Kind: domain.OutText, Text: "salut"})
	_ = h.Send(context.Background(), domain.Outbound{To: "40722111222", Kind: domain.OutTemplate,
		Template: &domain.Template{Name: "approval", Params: []string{"a", "b"}, ButtonPayloads: []string{"approve:1", "reject:1", "x"}}})

	resp, err := http.Get(srv.URL + "/history")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var es []Entry
	if err := json.NewDecoder(resp.Body).Decode(&es); err != nil {
		t.Fatal(err)
	}
	if len(es) != 2 || es[0].Dir != "out" || es[0].Msg.Text != "salut" || es[0].Phone != "40722111222" {
		t.Fatalf("bad history %+v", es)
	}
	m := es[1].Msg
	if m.Text != "📋 [template approval] a | b" || len(m.Buttons) != 3 ||
		m.Buttons[0] != (domain.Button{ID: "approve:1", Title: "Aprob"}) ||
		m.Buttons[1] != (domain.Button{ID: "reject:1", Title: "Resping"}) ||
		m.Buttons[2] != (domain.Button{ID: "x", Title: "x"}) {
		t.Fatalf("bad template entry %+v", m)
	}
}

func TestSSEReceivesEntry(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(h.Handler(func(context.Context, domain.Inbound) {}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type %q", ct)
	}
	// Headers are flushed after subscribing, so the subscriber exists by now.
	_ = h.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutText, Text: "ping"})
	line := make(chan string, 1)
	go func() {
		s := bufio.NewScanner(resp.Body)
		for s.Scan() {
			if strings.HasPrefix(s.Text(), "data: ") {
				line <- s.Text()
				return
			}
		}
	}()
	select {
	case l := <-line:
		var e Entry
		if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &e); err != nil || e.Msg.Text != "ping" || e.Dir != "out" {
			t.Fatalf("bad event %q %v", l, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for event")
	}
}

func TestHistoryCap(t *testing.T) {
	h := NewHub()
	for i := 0; i < 520; i++ {
		_ = h.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutText, Text: "x"})
	}
	if n := len(h.snapshot()); n != 500 {
		t.Fatalf("len %d", n)
	}
}
