package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
	"github.com/mariodragut/whatsapp-chat/internal/outbox"
	"github.com/mariodragut/whatsapp-chat/internal/stock"
	"github.com/mariodragut/whatsapp-chat/internal/store"
	"github.com/mariodragut/whatsapp-chat/internal/transport"
	"github.com/mariodragut/whatsapp-chat/internal/transport/sim"
	"github.com/mariodragut/whatsapp-chat/internal/users"
	"github.com/mariodragut/whatsapp-chat/internal/web"
)

const usersYAML = `users:
  - phone: "+40700000001"
    name: "Ion Popescu"
    role: site_manager
    site: "Santier Nord"
    channel: sim
  - phone: "+40700000002"
    name: "Maria Ionescu"
    role: site_manager
    site: "Santier Sud"
    channel: whatsapp
  - phone: "+40700000003"
    name: "Ana Georgescu"
    role: accountant
    channel: sim
`

type fakeEngine struct {
	mu  sync.Mutex
	got []domain.Inbound
}

func (f *fakeEngine) HandleInbound(_ context.Context, in domain.Inbound) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, in)
}

type env struct {
	h      http.Handler
	st     *store.Store
	now    time.Time
	engine *fakeEngine
	hook   *bool
}

func newEnv(t *testing.T, withHub bool) env {
	t.Helper()
	tmp := t.TempDir()
	up := filepath.Join(tmp, "users.yaml")
	if err := os.WriteFile(up, []byte(usersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(up, domain.ChannelSim)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(tmp, "db", "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	var hub *sim.Hub
	senders := map[domain.Channel]transport.Sender{}
	if withHub {
		hub = sim.NewHub()
		senders[domain.ChannelSim] = hub
	}
	ob := outbox.New(st, dir, senders, outbox.Config{Window: 24 * time.Hour}, clock)
	hooked := false
	eng := &fakeEngine{}
	h := web.New(web.Deps{
		Store:  st,
		Dir:    dir,
		Stock:  stock.NewDummy(map[string]int{"casti": 15, "manusi": 100}),
		Outbox: ob,
		Hub:    hub,
		Webhook: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hooked = true
			w.WriteHeader(http.StatusTeapot)
		}),
		Engine:    eng,
		BasicUser: "admin",
		BasicPass: "secret",
		Now:       clock,
	})
	return env{h: h, st: st, now: now, engine: eng, hook: &hooked}
}

func do(h http.Handler, method, path, body string, auth bool) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if auth {
		r.SetBasicAuth("admin", "secret")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAuth(t *testing.T) {
	e := newEnv(t, true)
	w := do(e.h, "GET", "/dashboard", "", false)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: got %d, want 401", w.Code)
	}
	if got := w.Header().Get("WWW-Authenticate"); got != `Basic realm="whatsapp-demo"` {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
	if w := do(e.h, "GET", "/dashboard", "", true); w.Code != http.StatusOK {
		t.Fatalf("with auth: got %d, want 200", w.Code)
	}
	// Wrong password.
	r := httptest.NewRequest("GET", "/api/state", nil)
	r.SetBasicAuth("admin", "nope")
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong pass: got %d, want 401", w.Code)
	}
	for _, p := range []string{"/sim", "/sim/api/history", "/api/state", "/foo", "/dashboard"} {
		if w := do(e.h, "GET", p, "", false); w.Code != http.StatusUnauthorized {
			t.Errorf("%s without auth: got %d, want 401", p, w.Code)
		}
	}
}

func TestLandingIsPublicAndEmpty(t *testing.T) {
	e := newEnv(t, true)
	w := do(e.h, "GET", "/", "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("/ without auth: got %d, want 200", w.Code)
	}
	body := w.Body.String()
	for _, leak := range []string{"40700000", "Ion Popescu", "Maria Ionescu", "Ana Georgescu", "Santier"} {
		if strings.Contains(body, leak) {
			t.Errorf("landing leaks %q", leak)
		}
	}
	for _, want := range []string{"WhatsApp procurement demo", `href="/dashboard"`, `href="/sim"`} {
		if !strings.Contains(body, want) {
			t.Errorf("landing missing %q", want)
		}
	}
	if w := do(e.h, "GET", "/static/style.css", "", false); w.Code != http.StatusOK {
		t.Errorf("/static/style.css without auth: got %d, want 200", w.Code)
	}
}

func TestEmptyPasswordFailsClosed(t *testing.T) {
	e := newEnv(t, false)
	h := web.New(web.Deps{Store: e.st, BasicUser: "", BasicPass: ""})
	r := httptest.NewRequest("GET", "/dashboard", nil)
	r.SetBasicAuth("", "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("empty configured pass: got %d, want 401", w.Code)
	}
}

func TestOpenRoutes(t *testing.T) {
	e := newEnv(t, true)
	if w := do(e.h, "GET", "/healthz", "", false); w.Code != http.StatusOK {
		t.Fatalf("/healthz: got %d", w.Code)
	}
	for _, m := range []string{"GET", "POST"} {
		*e.hook = false
		w := do(e.h, m, "/webhook", "", false)
		if w.Code == http.StatusUnauthorized || !*e.hook || w.Code != http.StatusTeapot {
			t.Fatalf("%s /webhook: code %d hooked %v", m, w.Code, *e.hook)
		}
	}
	// Dummy stock is open (no basic auth) and loopback-guarded by itself.
	r := httptest.NewRequest("GET", "/dummy/stock/stock?item=casti", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"available":15`) {
		t.Fatalf("dummy stock: %d %s", w.Code, w.Body.String())
	}
	r.RemoteAddr = "203.0.113.9:5555"
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("dummy stock remote: got %d, want 403", w.Code)
	}
}

func TestStateJSON(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	req := &domain.Request{Requester: "40700000001", Item: "casti", Site: "Pipera", Qty: 30, InStock: 15, ToBuy: 15, State: domain.StateAwaiting}
	if err := e.st.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetLastInbound(ctx, "40700000001", e.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.LogEvent(ctx, "sent", "40700000001 chat"); err != nil {
		t.Fatal(err)
	}
	w := do(e.h, "GET", "/api/state", "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("state: %d %s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type %q", ct)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"requests", "stock", "queue", "users", "events"} {
		v, ok := raw[k]
		if !ok {
			t.Fatalf("missing key %q in %s", k, w.Body.String())
		}
		if string(v) == "null" {
			t.Fatalf("key %q is null", k)
		}
	}
	var s struct {
		Requests []struct {
			ID        int64  `json:"id"`
			Requester string `json:"requester"`
			Item      string `json:"item"`
			Qty       int    `json:"qty"`
			InStock   int    `json:"inStock"`
			ToBuy     int    `json:"toBuy"`
			State     string `json:"state"`
		} `json:"requests"`
		Stock []struct {
			Item string `json:"item"`
			Qty  int    `json:"qty"`
		} `json:"stock"`
		Users []struct {
			Phone       string  `json:"phone"`
			Name        string  `json:"name"`
			Role        string  `json:"role"`
			Channel     string  `json:"channel"`
			LastInbound *string `json:"lastInbound"`
			WindowOpen  bool    `json:"windowOpen"`
			Sim         bool    `json:"sim"`
		} `json:"users"`
		Events []struct {
			Kind   string `json:"kind"`
			Detail string `json:"detail"`
		} `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Requests) != 1 || s.Requests[0].Qty != 30 || s.Requests[0].InStock != 15 || s.Requests[0].State != "awaiting_approval" {
		t.Fatalf("requests: %+v", s.Requests)
	}
	if len(s.Stock) != 2 || s.Stock[0].Item != "casti" || s.Stock[0].Qty != 15 {
		t.Fatalf("stock (sorted): %+v", s.Stock)
	}
	if len(s.Users) != 3 {
		t.Fatalf("users: %+v", s.Users)
	}
	ion, maria := s.Users[0], s.Users[1]
	if ion.Phone != "40700000001" || !ion.WindowOpen || ion.LastInbound == nil || !ion.Sim {
		t.Fatalf("ion: %+v", ion)
	}
	if maria.WindowOpen || maria.LastInbound != nil || maria.Sim {
		t.Fatalf("maria (whatsapp channel, no inbound): %+v", maria)
	}
	if len(s.Events) != 1 || s.Events[0].Kind != "sent" {
		t.Fatalf("events: %+v", s.Events)
	}
}

func TestStateEmptyArrays(t *testing.T) {
	e := newEnv(t, true)
	w := do(e.h, "GET", "/api/state", "", true)
	for _, k := range []string{`"requests":[]`, `"queue":[]`, `"events":[]`} {
		if !strings.Contains(w.Body.String(), k) {
			t.Fatalf("want %s in %s", k, w.Body.String())
		}
	}
}

func TestSimAllUsers(t *testing.T) {
	e := newEnv(t, true)
	// Rebuild with SimAllUsers: whatsapp-channel users become sim-capable too.
	tmp := t.TempDir()
	up := filepath.Join(tmp, "users.yaml")
	if err := os.WriteFile(up, []byte(usersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(up, domain.ChannelSim)
	if err != nil {
		t.Fatal(err)
	}
	h := web.New(web.Deps{Store: e.st, Dir: dir, Hub: sim.NewHub(), Engine: e.engine,
		BasicUser: "admin", BasicPass: "secret", SimAllUsers: true, Now: func() time.Time { return e.now }})
	w := do(h, "GET", "/api/state", "", true)
	var s struct {
		Users []struct {
			Sim bool `json:"sim"`
		} `json:"users"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatalf("decode state: %v (%s)", err, w.Body.String())
	}
	if len(s.Users) != 3 {
		t.Fatalf("users: got %d, want 3", len(s.Users))
	}
	for i, u := range s.Users {
		if !u.Sim {
			t.Fatalf("user %d not sim-capable with SimAllUsers", i)
		}
	}
}

func TestAge(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	if err := e.st.SetLastInbound(ctx, "40700000001", e.now); err != nil {
		t.Fatal(err)
	}
	w := do(e.h, "POST", "/api/age", `{"phone":"+40 700 000 001","hours":25}`, true)
	if w.Code/100 != 2 {
		t.Fatalf("age: %d %s", w.Code, w.Body.String())
	}
	last, ok, err := e.st.LastInbound(ctx, "40700000001")
	if err != nil || !ok {
		t.Fatalf("last inbound: %v %v", ok, err)
	}
	if want := e.now.Add(-25 * time.Hour); !last.Equal(want) {
		t.Fatalf("last = %v, want %v", last, want)
	}
	// The window is now reported closed.
	w = do(e.h, "GET", "/api/state", "", true)
	if !strings.Contains(w.Body.String(), `"phone":"40700000001"`) {
		t.Fatal(w.Body.String())
	}
	var s struct {
		Users []struct {
			Phone      string `json:"phone"`
			WindowOpen bool   `json:"windowOpen"`
		} `json:"users"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatalf("decode state: %v (%s)", err, w.Body.String())
	}
	if len(s.Users) == 0 || s.Users[0].Phone != "40700000001" {
		t.Fatalf("users: %+v", s.Users)
	}
	if s.Users[0].WindowOpen {
		t.Fatal("window should be closed after +25h")
	}
	// Bad input.
	for _, b := range []string{`{"phone":"","hours":25}`, `{"phone":"40700000001","hours":-1}`, `nope`} {
		if w := do(e.h, "POST", "/api/age", b, true); w.Code != http.StatusBadRequest {
			t.Errorf("age %s: got %d, want 400", b, w.Code)
		}
	}
	if w := do(e.h, "GET", "/api/age", "", true); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/age: got %d, want 405", w.Code)
	}
}

func TestSimRoutes(t *testing.T) {
	e := newEnv(t, true)
	if w := do(e.h, "GET", "/sim", "", true); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html") {
		t.Fatalf("/sim: %d", w.Code)
	}
	w := do(e.h, "POST", "/sim/api/send", `{"from":"+40700000001","text":"salut"}`, true)
	if w.Code != http.StatusNoContent {
		t.Fatalf("send: %d %s", w.Code, w.Body.String())
	}
	if len(e.engine.got) != 1 || e.engine.got[0].From != "40700000001" || e.engine.got[0].Text != "salut" {
		t.Fatalf("engine got %+v", e.engine.got)
	}
	w = do(e.h, "GET", "/sim/api/history", "", true)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dir":"in"`) {
		t.Fatalf("history: %d %s", w.Code, w.Body.String())
	}
	for _, p := range []string{"/static/app.js", "/static/style.css"} {
		if w := do(e.h, "GET", p, "", true); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

func TestSimRefusesRealWhatsAppUsers(t *testing.T) {
	e := newEnv(t, true) // SimAllUsers false: +40700000002 is a real WhatsApp user
	for _, from := range []string{"+40700000002", "0040 700 000 002"} {
		w := do(e.h, "POST", "/sim/api/send", `{"from":"`+from+`","text":"salut"}`, true)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "cannot be simulated") {
			t.Fatalf("%s: got %d %s, want 403", from, w.Code, w.Body.String())
		}
	}
	if len(e.engine.got) != 0 {
		t.Fatalf("engine reached: %+v", e.engine.got)
	}
	if w := do(e.h, "GET", "/sim/api/history", "", true); strings.Contains(w.Body.String(), "40700000002") {
		t.Fatalf("refused message recorded in history: %s", w.Body.String())
	}
	// Sim users and unknown numbers are still allowed.
	for _, from := range []string{"+40700000001", "+40799999999"} {
		if w := do(e.h, "POST", "/sim/api/send", `{"from":"`+from+`","text":"salut"}`, true); w.Code != http.StatusNoContent {
			t.Fatalf("%s: got %d %s, want 204", from, w.Code, w.Body.String())
		}
	}
	if len(e.engine.got) != 2 {
		t.Fatalf("engine got %d messages, want 2", len(e.engine.got))
	}

	// With SimAllUsers (MODE=sim) the whatsapp-channel user is simulated.
	h := web.New(web.Deps{Store: e.st, Hub: sim.NewHub(), Engine: e.engine, Dir: mustDir(t),
		BasicUser: "admin", BasicPass: "secret", SimAllUsers: true})
	if w := do(h, "POST", "/sim/api/send", `{"from":"+40700000002","text":"salut"}`, true); w.Code != http.StatusNoContent {
		t.Fatalf("SimAllUsers: got %d %s, want 204", w.Code, w.Body.String())
	}
}

func mustDir(t *testing.T) *users.Directory {
	t.Helper()
	up := filepath.Join(t.TempDir(), "users.yaml")
	if err := os.WriteFile(up, []byte(usersYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := users.Load(up, domain.ChannelSim)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPagesDenyFraming(t *testing.T) {
	e := newEnv(t, true)
	for _, p := range []string{"/", "/dashboard", "/sim"} {
		w := do(e.h, "GET", p, "", true)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s X-Frame-Options = %q", p, got)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Errorf("%s CSP = %q", p, got)
		}
	}
}

func TestSimDisabled(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range []string{"/sim", "/sim/api/history"} {
		if w := do(e.h, "GET", p, "", true); w.Code != http.StatusNotFound {
			t.Errorf("%s with nil hub: got %d, want 404", p, w.Code)
		}
	}
}

func TestUnknownPath404(t *testing.T) {
	e := newEnv(t, true)
	if w := do(e.h, "GET", "/nope", "", true); w.Code != http.StatusNotFound {
		t.Fatalf("got %d", w.Code)
	}
}

func TestWebhookNilIsBehindAuth(t *testing.T) {
	e := newEnv(t, true)
	h := web.New(web.Deps{Store: e.st, BasicUser: "admin", BasicPass: "secret"})
	for _, m := range []string{"GET", "POST"} {
		if w := do(h, m, "/webhook", "", false); w.Code != http.StatusUnauthorized {
			t.Errorf("%s /webhook with nil Webhook: got %d, want 401", m, w.Code)
		}
	}
}

// post sends an authenticated POST with the given headers.
func post(h http.Handler, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.SetBasicAuth("admin", "secret")
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestCSRF(t *testing.T) {
	e := newEnv(t, true)
	if err := e.st.SetLastInbound(context.Background(), "40700000001", e.now); err != nil {
		t.Fatal(err)
	}
	send := `{"from":"+40700000003","button_id":"approve:1"}`
	age := `{"phone":"40700000001","hours":25}`
	forbidden := []struct {
		name string
		hdr  map[string]string
	}{
		{"no content type", map[string]string{}},
		{"text/plain", map[string]string{"Content-Type": "text/plain"}},
		{"form", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}},
		{"json lookalike", map[string]string{"Content-Type": "application/jsonp"}},
		{"cross-site", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}},
		{"foreign origin", map[string]string{"Content-Type": "application/json", "Origin": "https://evil.test"}},
		{"null origin", map[string]string{"Content-Type": "application/json", "Origin": "null"}},
	}
	for _, path := range []string{"/sim/api/send", "/api/age"} {
		body := send
		if path == "/api/age" {
			body = age
		}
		for _, c := range forbidden {
			if w := post(e.h, path, body, c.hdr); w.Code != http.StatusForbidden {
				t.Errorf("%s %s: got %d, want 403", path, c.name, w.Code)
			}
		}
	}
	if len(e.engine.got) != 0 {
		t.Fatalf("engine reached by a rejected request: %+v", e.engine.got)
	}
	if last, _, _ := e.st.LastInbound(context.Background(), "40700000001"); !last.Equal(e.now) {
		t.Fatalf("age applied by a rejected request: %v", last)
	}

	ok := map[string]string{
		"Content-Type":   "application/json; charset=utf-8",
		"Origin":         "http://example.com", // httptest default Host
		"Sec-Fetch-Site": "same-origin",
	}
	if w := post(e.h, "/sim/api/send", send, ok); w.Code != http.StatusNoContent {
		t.Fatalf("same-origin send: got %d %s", w.Code, w.Body.String())
	}
	if len(e.engine.got) != 1 {
		t.Fatalf("engine got %d messages, want 1", len(e.engine.got))
	}
	if w := post(e.h, "/api/age", age, ok); w.Code != http.StatusOK {
		t.Fatalf("same-origin age: got %d %s", w.Code, w.Body.String())
	}
	// Non-browser clients (curl) send neither Origin nor Sec-Fetch-Site.
	if w := post(e.h, "/api/age", age, map[string]string{"Content-Type": "application/json"}); w.Code != http.StatusOK {
		t.Fatalf("plain json age: got %d %s", w.Code, w.Body.String())
	}
	// GETs are unaffected.
	if w := do(e.h, "GET", "/api/state", "", true); w.Code != http.StatusOK {
		t.Fatalf("GET state: %d", w.Code)
	}
}
