// Package sim is the in-process chat simulator transport: it records every
// message, streams them to browsers over SSE and accepts typed input over HTTP.
package sim

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

const (
	maxHistory  = 500
	maxSendBody = 64 << 10 // bytes
)

// Entry is one line of the simulated conversation.
type Entry struct {
	Seq   int64           `json:"seq"`
	At    time.Time       `json:"at"`
	Phone string          `json:"phone"`
	Dir   string          `json:"dir"` // "in" | "out"
	Msg   domain.Outbound `json:"msg"`
	In    *domain.Inbound `json:"in"`
}

// Hub stores history and fans entries out to SSE subscribers.
type Hub struct {
	mu      sync.Mutex
	seq     int64
	prefix  string
	history []Entry
	subs    map[chan Entry]struct{}
}

// NewHub returns an empty hub.
func NewHub() *Hub {
	var b [6]byte
	_, _ = rand.Read(b[:]) // per-process prefix keeps IDs unique across restarts
	return &Hub{prefix: fmt.Sprintf("sim-%x", b), subs: map[chan Entry]struct{}{}}
}

func (h *Hub) record(e Entry) Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	e.Seq = h.seq
	e.At = time.Now()
	if e.In != nil {
		in := *e.In
		in.ID = fmt.Sprintf("%s-%d", h.prefix, e.Seq)
		e.In = &in
	}
	h.history = append(h.history, e)
	if len(h.history) > maxHistory {
		h.history = append([]Entry(nil), h.history[len(h.history)-maxHistory:]...)
	}
	for ch := range h.subs {
		select {
		case ch <- e:
		default: // slow subscriber: drop rather than block
		}
	}
	return e
}

func (h *Hub) snapshot() []Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Entry{}, h.history...)
}

func (h *Hub) subscribe() chan Entry {
	ch := make(chan Entry, 64)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *Hub) unsubscribe(ch chan Entry) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// Send implements transport.Sender.
func (h *Hub) Send(_ context.Context, m domain.Outbound) error {
	if m.Kind == domain.OutTemplate && m.Template != nil {
		t := m.Template
		m.Text = fmt.Sprintf("📋 [template %s] %s", t.Name, strings.Join(t.Params, " | "))
		m.Kind = domain.OutText
		m.Buttons = nil
		for _, p := range t.ButtonPayloads {
			title := p
			switch {
			case strings.HasPrefix(p, "approve:"):
				title = "Aprob"
			case strings.HasPrefix(p, "reject:"):
				title = "Resping"
			}
			m.Buttons = append(m.Buttons, domain.Button{ID: p, Title: title})
		}
		if len(m.Buttons) > 0 {
			m.Kind = domain.OutButtons
		}
		m.Template = nil
	}
	h.record(Entry{Phone: m.To, Dir: "out", Msg: m})
	return nil
}

type sendReq struct {
	From     string `json:"from"`
	Text     string `json:"text"`
	ButtonID string `json:"button_id"`
}

// Handler serves /send, /events and /history; in receives simulated inbound messages.
func (h *Hub) Handler(in transport.InboundHandler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		var req sendReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSendBody)).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		from := users.Normalize(req.From)
		if from == "" || (req.Text == "" && req.ButtonID == "") {
			http.Error(w, "from and text or button_id required", http.StatusBadRequest)
			return
		}
		msg := domain.Inbound{From: from, Text: req.Text, Kind: domain.InText, Channel: domain.ChannelSim, At: time.Now()}
		if req.ButtonID != "" {
			msg.Kind, msg.ButtonID, msg.Text = domain.InButton, req.ButtonID, ""
		}
		shown := msg.Text
		if shown == "" {
			shown = msg.ButtonID
		}
		e := h.record(Entry{Phone: from, Dir: "in", Msg: domain.Outbound{To: from, Kind: domain.OutText, Text: shown}, In: &msg})
		// The engine's work (stock calls, sends) must not be cut short when
		// the browser drops the request.
		in(context.WithoutCancel(r.Context()), *e.In)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /history", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.snapshot())
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		ch := h.subscribe()
		defer h.unsubscribe(ch)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no") // nginx must not buffer SSE
		w.WriteHeader(http.StatusOK)
		fl.Flush()
		heartbeat := time.NewTicker(25 * time.Second)
		defer heartbeat.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-heartbeat.C:
				fmt.Fprint(w, ": ping\n\n")
				fl.Flush()
			case e := <-ch:
				b, _ := json.Marshal(e)
				fmt.Fprintf(w, "data: %s\n\n", b)
				fl.Flush()
			}
		}
	})
	return mux
}
