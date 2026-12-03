package sim

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	if got.Kind != domain.InText || got.Text != "hello" || got.From != "40722111222" || got.Channel != domain.ChannelSim || got.ID != h.prefix+"-1" {
		t.Fatalf("bad inbound %+v", got)
	}
	resp, err = http.Post(srv.URL+"/send", "application/json", strings.NewReader(`{"from":"40722111222","button_id":"approve:3"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("button status %d", resp.StatusCode)
	}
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
	if xa := resp.Header.Get("X-Accel-Buffering"); xa != "no" {
		t.Fatalf("X-Accel-Buffering %q, want no", xa)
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

func TestSendBadRequests(t *testing.T) {
	h := NewHub()
	called := false
	srv := httptest.NewServer(h.Handler(func(context.Context, domain.Inbound) { called = true }))
	defer srv.Close()
	for _, body := range []string{`not json`, `{"from":"","text":"x"}`, `{"from":"40722111222"}`} {
		resp, err := http.Post(srv.URL+"/send", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%q: status %d", body, resp.StatusCode)
		}
	}
	if called || len(h.snapshot()) != 0 {
		t.Fatal("bad requests must not reach the handler or history")
	}
}

func TestConcurrentSendUniqueIDs(t *testing.T) {
	h := NewHub()
	var mu sync.Mutex
	ids := map[string]bool{}
	srv := httptest.NewServer(h.Handler(func(_ context.Context, in domain.Inbound) {
		mu.Lock()
		ids[in.ID] = true
		mu.Unlock()
	}))
	defer srv.Close()
	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			resp, err := http.Post(srv.URL+"/send", "application/json", strings.NewReader(`{"from":"40722111222","text":"x"}`))
			if err == nil {
				resp.Body.Close()
			}
		}()
		go func() {
			defer wg.Done()
			_ = h.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutText, Text: "y"})
		}()
	}
	wg.Wait()
	if len(ids) != n {
		t.Fatalf("got %d unique ids, want %d", len(ids), n)
	}
	for _, e := range h.snapshot() {
		if e.Dir == "in" && e.In.ID != fmt.Sprintf("%s-%d", h.prefix, e.Seq) {
			t.Fatalf("id %s does not match seq %d", e.In.ID, e.Seq)
		}
	}
}

func TestIDsDifferAcrossHubs(t *testing.T) {
	a, b := NewHub(), NewHub()
	if a.prefix == b.prefix || !strings.HasPrefix(a.prefix, "sim-") {
		t.Fatalf("prefixes %q %q", a.prefix, b.prefix)
	}
	var ia, ib domain.Inbound
	ha := a.Handler(func(_ context.Context, in domain.Inbound) { ia = in })
	hb := b.Handler(func(_ context.Context, in domain.Inbound) { ib = in })
	for _, h := range []http.Handler{ha, hb} {
		req := httptest.NewRequest("POST", "/send", strings.NewReader(`{"from":"40722111222","text":"x"}`))
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	if ia.ID == "" || ia.ID == ib.ID {
		t.Fatalf("ids %q %q", ia.ID, ib.ID)
	}
}

func TestSendBodyLimit(t *testing.T) {
	h := NewHub()
	called := false
	srv := httptest.NewServer(h.Handler(func(context.Context, domain.Inbound) { called = true }))
	defer srv.Close()
	big := `{"from":"40722111222","text":"` + strings.Repeat("x", 70<<10) + `"}`
	resp, err := http.Post(srv.URL+"/send", "application/json", strings.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || called {
		t.Fatalf("oversized body: status %d, called %v", resp.StatusCode, called)
	}
}

func TestSendContextOutlivesRequest(t *testing.T) {
	h := NewHub()
	var ctxErr error
	srv := httptest.NewServer(h.Handler(func(ctx context.Context, _ domain.Inbound) {
		ctxErr = ctx.Err()
		if ctx.Done() != nil {
			ctxErr = fmt.Errorf("handler context is cancellable")
		}
	}))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/send", "application/json", strings.NewReader(`{"from":"40722111222","text":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ctxErr != nil {
		t.Fatal(ctxErr)
	}
}
