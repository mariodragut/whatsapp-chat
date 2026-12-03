// Package web serves the dashboard, the WhatsApp simulator UI and their JSON APIs.
package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/stock"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport/sim"
	"github.com/mariodragut/whatsapp-chat/internal/users"
)

//go:embed static
var staticFS embed.FS

const (
	realm       = `Basic realm="whatsapp-demo"`
	eventsShown = 30
	maxAgeHours = 24 * 365
)

// InboundHandler is the part of the workflow engine the web layer needs.
type InboundHandler interface {
	HandleInbound(ctx context.Context, in domain.Inbound)
}

// Deps are the collaborators of the web layer. Hub, Webhook, Stock and
// Outbox may be nil (simulator off, Meta off, external stock, tests).
type Deps struct {
	Store   *store.Store
	Dir     *users.Directory
	Stock   *stock.Dummy
	Outbox  *outbox.Outbox
	Hub     *sim.Hub     // nil if the simulator is disabled
	Webhook http.Handler // nil if Meta is off
	Engine  InboundHandler
	// SimAllUsers marks every user as reachable in the simulator (MODE=sim,
	// where whatsapp-channel users are routed to the hub too).
	SimAllUsers          bool
	BasicUser, BasicPass string
	Now                  func() time.Time
}

// New returns the root handler with all routes mounted.
func New(d Deps) http.Handler {
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &server{d: d}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err) // embedded at build time; cannot fail
	}
	s.static = static

	// Routes behind basic auth.
	prot := http.NewServeMux()
	prot.HandleFunc("GET /dashboard", s.page("index.html"))
	prot.HandleFunc("GET /api/state", s.state)
	prot.HandleFunc("POST /api/age", s.age)
	if d.Hub != nil {
		prot.HandleFunc("GET /sim", s.page("sim.html"))
		var in func(context.Context, domain.Inbound)
		if d.Engine != nil {
			in = d.Engine.HandleInbound
		} else {
			in = func(context.Context, domain.Inbound) {}
		}
		hub := http.StripPrefix("/sim/api", d.Hub.Handler(in))
		prot.Handle("/sim/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/sim/api/events":
				// The SSE stream outlives the server-wide WriteTimeout.
				_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
			case r.URL.Path == "/sim/api/send" && r.Method == http.MethodPost && !d.SimAllUsers:
				if !s.simulable(w, r) {
					return
				}
			}
			hub.ServeHTTP(w, r)
		}))
	}

	// Open routes. The landing page and static assets reveal no data; every
	// other path falls through to the authenticated handler.
	root := http.NewServeMux()
	root.HandleFunc("GET /{$}", s.page("landing.html"))
	root.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	if d.Webhook != nil {
		root.Handle("/webhook", d.Webhook)
	}
	if d.Stock != nil {
		root.Handle("/dummy/stock/", http.StripPrefix("/dummy/stock", d.Stock.Handler()))
	}
	root.Handle("/", s.auth(sameOrigin(prot)))
	return root
}

// sameOrigin blocks cross-site writes. Browsers replay cached Basic
// credentials on cross-site form POSTs, so every state-changing request must
// be JSON (which a plain HTML form cannot send without a CORS preflight) and
// must not come from another origin.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" {
			http.Error(w, "forbidden: Content-Type must be application/json", http.StatusForbidden)
			return
		}
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "forbidden: cross-site request", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "forbidden: origin mismatch", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type server struct {
	d      Deps
	static fs.FS
}

// maxSimBody caps a simulator /send body (the hub applies the same limit).
const maxSimBody = 64 << 10

// simulable reports whether a simulator /send may proceed. Outside MODE=sim a
// directory user on the whatsapp channel is a real phone: typing as them in
// the simulator would forge their messages (e.g. an accountant's approval),
// so it is refused with 403. Unknown numbers stay allowed (the engine answers
// them as unauthorized). The body is buffered and restored for the hub.
func (s *server) simulable(w http.ResponseWriter, r *http.Request) bool {
	if s.d.Dir == nil {
		return true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSimBody))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req struct {
		From string `json:"from"`
	}
	if json.Unmarshal(body, &req) != nil {
		return true // the hub answers bad JSON with 400
	}
	if u, ok := s.d.Dir.Get(users.Normalize(req.From)); ok && u.Channel != domain.ChannelSim {
		http.Error(w, "this number is a real WhatsApp user; it cannot be simulated", http.StatusForbidden)
		return false
	}
	return true
}

func (s *server) auth(next http.Handler) http.Handler {
	wantU, wantP := []byte(s.d.BasicUser), []byte(s.d.BasicPass)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		uOK := subtle.ConstantTimeCompare([]byte(u), wantU) == 1
		pOK := subtle.ConstantTimeCompare([]byte(p), wantP) == 1
		// An empty configured password fails closed.
		if !ok || !uOK || !pOK || len(wantP) == 0 {
			w.Header().Set("WWW-Authenticate", realm)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		b, err := fs.ReadFile(s.static, name)
		if err != nil {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		// No framing: the pages carry approve/age buttons (clickjacking).
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		_, _ = w.Write(b)
	}
}

// View structs: the JSON shape of /api/state.

type requestView struct {
	ID            int64     `json:"id"`
	Requester     string    `json:"requester"`
	RequesterName string    `json:"requesterName"`
	Item          string    `json:"item"`
	Qty           int       `json:"qty"`
	InStock       int       `json:"inStock"`
	ToBuy         int       `json:"toBuy"`
	Site          string    `json:"site"`
	State         string    `json:"state"`
	DecidedBy     string    `json:"decidedBy"`
	DecidedByName string    `json:"decidedByName"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type stockView struct {
	Item string `json:"item"`
	Qty  int    `json:"qty"`
}

type queueView struct {
	ID        int64     `json:"id"`
	To        string    `json:"to"`
	ToName    string    `json:"toName"`
	Kind      string    `json:"kind"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
}

type userView struct {
	Phone       string     `json:"phone"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Site        string     `json:"site"`
	Channel     string     `json:"channel"`
	LastInbound *time.Time `json:"lastInbound"`
	WindowOpen  bool       `json:"windowOpen"`
	Sim         bool       `json:"sim"`
}

type eventView struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Detail string    `json:"detail"`
}

type stateView struct {
	Now        time.Time     `json:"now"`
	SimEnabled bool          `json:"simEnabled"`
	Requests   []requestView `json:"requests"`
	Stock      []stockView   `json:"stock"`
	Queue      []queueView   `json:"queue"`
	Users      []userView    `json:"users"`
	Events     []eventView   `json:"events"`
}

func (s *server) name(phone string) string {
	if s.d.Dir == nil || phone == "" {
		return ""
	}
	if u, ok := s.d.Dir.Get(phone); ok {
		return u.Name
	}
	return ""
}

func (s *server) state(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := stateView{
		Now:        s.d.Now().UTC(),
		SimEnabled: s.d.Hub != nil,
		Requests:   []requestView{},
		Stock:      []stockView{},
		Queue:      []queueView{},
		Users:      []userView{},
		Events:     []eventView{},
	}

	reqs, err := s.d.Store.ListRequests(ctx, "")
	if err != nil {
		s.fail(w, "list requests", err)
		return
	}
	for _, q := range reqs {
		v.Requests = append(v.Requests, requestView{
			ID: q.ID, Requester: q.Requester, RequesterName: s.name(q.Requester),
			Item: q.Item, Qty: q.Qty, InStock: q.InStock, ToBuy: q.ToBuy, Site: q.Site,
			State: string(q.State), DecidedBy: q.DecidedBy, DecidedByName: s.name(q.DecidedBy),
			CreatedAt: q.CreatedAt, UpdatedAt: q.UpdatedAt,
		})
	}

	if s.d.Stock != nil {
		for item, qty := range s.d.Stock.Levels() {
			v.Stock = append(v.Stock, stockView{Item: item, Qty: qty})
		}
		sort.Slice(v.Stock, func(i, j int) bool { return v.Stock[i].Item < v.Stock[j].Item })
	}

	queue, err := s.d.Store.ListQueue(ctx)
	if err != nil {
		s.fail(w, "list queue", err)
		return
	}
	for _, q := range queue {
		v.Queue = append(v.Queue, queueView{
			ID: q.ID, To: q.To, ToName: s.name(q.To), Kind: string(q.Msg.Kind),
			Text: q.Msg.Text, CreatedAt: q.CreatedAt,
		})
	}

	if s.d.Dir != nil {
		for _, u := range s.d.Dir.All() {
			uv := userView{
				Phone: u.Phone, Name: u.Name, Role: string(u.Role), Site: u.Site,
				Channel: string(u.Channel),
				Sim:     s.d.Hub != nil && (s.d.SimAllUsers || u.Channel == domain.ChannelSim),
			}
			last, ok, err := s.d.Store.LastInbound(ctx, u.Phone)
			if err != nil {
				s.fail(w, "last inbound", err)
				return
			}
			if ok {
				t := last.UTC()
				uv.LastInbound = &t
			}
			if s.d.Outbox != nil {
				uv.WindowOpen = s.d.Outbox.WindowOpen(ctx, u.Phone)
			}
			v.Users = append(v.Users, uv)
		}
	}

	evs, err := s.d.Store.RecentEvents(ctx, eventsShown)
	if err != nil {
		s.fail(w, "recent events", err)
		return
	}
	for _, e := range evs {
		v.Events = append(v.Events, eventView{At: e.At, Kind: e.Kind, Detail: e.Detail})
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

type ageReq struct {
	Phone string  `json:"phone"`
	Hours float64 `json:"hours"`
}

// age backdates the phone's last inbound message, to simulate a closed window.
func (s *server) age(w http.ResponseWriter, r *http.Request) {
	var req ageReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	phone := users.Normalize(req.Phone)
	if phone == "" || req.Hours <= 0 || req.Hours > maxAgeHours {
		http.Error(w, "phone and hours (0 < hours <= 8760) required", http.StatusBadRequest)
		return
	}
	at := s.d.Now().Add(-time.Duration(req.Hours * float64(time.Hour)))
	if err := s.d.Store.ForceLastInbound(r.Context(), phone, at); err != nil {
		s.fail(w, "set last inbound", err)
		return
	}
	if err := s.d.Store.LogEvent(r.Context(), "age", fmt.Sprintf("%s last inbound backdated %gh", phone, req.Hours)); err != nil {
		slog.Warn("web: log age event", "phone", phone, "err", err)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"phone": phone, "lastInbound": at.UTC()})
}

func (s *server) fail(w http.ResponseWriter, what string, err error) {
	slog.Error("web: "+what, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
