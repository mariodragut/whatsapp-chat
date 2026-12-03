package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func sign(body, secret string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"a":1}`)
	good := sign(string(body), "s3cret")
	cases := []struct {
		name, header, secret string
		want                 bool
	}{
		{"valid", good, "s3cret", true},
		{"wrong secret", good, "other", false},
		{"missing prefix", strings.TrimPrefix(good, "sha256="), "s3cret", false},
		{"empty", "", "s3cret", false},
		{"bad hex", "sha256=zz", "s3cret", false},
		{"empty secret", good, "", false},
	}
	for _, c := range cases {
		if got := VerifySignature(body, c.header, c.secret); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestWebhookRejectsUnsigned(t *testing.T) {
	called := false
	w := newWebhook("sec", "tok", func(context.Context, domain.Inbound) { called = true }, t.Logf)
	for _, hdr := range []string{"", "sha256=deadbeef"} {
		req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(`{}`))
		if hdr != "" {
			req.Header.Set("X-Hub-Signature-256", hdr)
		}
		rec := httptest.NewRecorder()
		w.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("hdr %q: code %d", hdr, rec.Code)
		}
	}
	w.wg.Wait()
	if called {
		t.Fatal("handler called")
	}
}

const fixture = `{"entry":[{"changes":[{"value":{
"statuses":[{"id":"s1","status":"delivered"}],
"messages":[
{"from":"40700000001","id":"m1","timestamp":"1780000000","type":"text","text":{"body":"vreau 10 saci ciment"}},
{"from":"40700000002","id":"m2","timestamp":"1780000001","type":"interactive","interactive":{"type":"button_reply","button_reply":{"id":"approve:R1","title":"Aprobă"}}},
{"from":"40700000002","id":"m3","timestamp":"1780000002","type":"button","button":{"payload":"reject:R2","text":"Respinge"}},
{"from":"40700000003","id":"m4","timestamp":"1780000003","type":"image"}
]}}]}]}`

func TestWebhookParses(t *testing.T) {
	var mu sync.Mutex
	var got []domain.Inbound
	w := newWebhook("sec", "tok", func(_ context.Context, in domain.Inbound) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	}, t.Logf)
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(fixture))
	req.Header.Set("X-Hub-Signature-256", sign(fixture, "sec"))
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	w.wg.Wait()
	if len(got) != 3 {
		t.Fatalf("got %d inbound: %+v", len(got), got)
	}
	// Order is preserved within one POST.
	if got[0].Kind != domain.InText || got[0].Text != "vreau 10 saci ciment" || got[0].ID != "m1" ||
		got[0].From != "40700000001" || got[0].Channel != domain.ChannelWhatsApp || got[0].At.Unix() != 1780000000 {
		t.Errorf("text: %+v", got[0])
	}
	if got[1].Kind != domain.InButton || got[1].ButtonID != "approve:R1" || got[1].Text != "" {
		t.Errorf("reply: %+v", got[1])
	}
	if got[2].Kind != domain.InButton || got[2].ButtonID != "reject:R2" {
		t.Errorf("template button: %+v", got[2])
	}
}

func TestWebhookVerifyGET(t *testing.T) {
	w := NewWebhook("sec", "tok", func(context.Context, domain.Inbound) {}, t.Logf)
	req := httptest.NewRequest(http.MethodGet, "/webhook?hub.mode=subscribe&hub.verify_token=tok&hub.challenge=12345", nil)
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "12345" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	for _, q := range []string{
		"hub.mode=subscribe&hub.verify_token=bad&hub.challenge=12345",
		"hub.mode=unsubscribe&hub.verify_token=tok&hub.challenge=12345",
		"hub.verify_token=tok&hub.challenge=12345",
	} {
		req = httptest.NewRequest(http.MethodGet, "/webhook?"+q, nil)
		rec = httptest.NewRecorder()
		w.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: code %d", q, rec.Code)
		}
	}
}

func TestWebhookOversizeBody(t *testing.T) {
	called := false
	w := newWebhook("sec", "tok", func(context.Context, domain.Inbound) { called = true }, t.Logf)
	body := `{"pad":"` + strings.Repeat("a", 1<<20) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sign(body, "sec"))
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, req)
	w.wg.Wait()
	if rec.Code < 400 || called {
		t.Fatalf("code %d called %v", rec.Code, called)
	}
}

func TestWebhookHandlerPanicRecovered(t *testing.T) {
	w := newWebhook("sec", "tok", func(context.Context, domain.Inbound) { panic("boom") }, t.Logf)
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(fixture))
	req.Header.Set("X-Hub-Signature-256", sign(fixture, "sec"))
	w.ServeHTTP(httptest.NewRecorder(), req)
	w.wg.Wait() // would crash the test binary without recover
}

func TestWebhookNilHandlerPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic")
		}
	}()
	NewWebhook("sec", "tok", nil, nil)
}

func TestWebhookLogsStatusErrors(t *testing.T) {
	var logged string
	w := newWebhook("sec", "tok", func(context.Context, domain.Inbound) {}, func(f string, a ...any) {
		logged += fmt.Sprintf(f, a...) + "\n"
	})
	body := `{"entry":[{"changes":[{"value":{"statuses":[{"id":"s1","status":"failed","errors":[{"code":131047,"title":"Re-engagement"}]}]}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sign(body, "sec"))
	w.ServeHTTP(httptest.NewRecorder(), req)
	w.wg.Wait()
	if !strings.Contains(logged, "131047") {
		t.Fatalf("log lacks code: %q", logged)
	}
}

func TestWebhookStatusFunc(t *testing.T) {
	type call struct {
		to, status string
		errs       []APIErrorDetail
	}
	var mu sync.Mutex
	var calls []call
	inbound := 0
	w := newWebhook("sec", "tok", func(context.Context, domain.Inbound) { inbound++ }, t.Logf,
		WithStatusFunc(func(to, status string, errs []APIErrorDetail) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, call{to, status, errs})
		}))
	body := `{"entry":[{"changes":[{"value":{"statuses":[` +
		`{"id":"s1","status":"delivered","recipient_id":"40700000001"},` +
		`{"id":"s2","status":"failed","recipient_id":"40700000003","errors":[{"code":131047,"title":"Re-engagement message"}]}` +
		`]}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", sign(body, "sec"))
	rec := httptest.NewRecorder()
	w.ServeHTTP(rec, req)
	w.wg.Wait()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if len(calls) != 2 || inbound != 0 {
		t.Fatalf("calls %+v, inbound %d", calls, inbound)
	}
	if c := calls[0]; c.to != "40700000001" || c.status != "delivered" || len(c.errs) != 0 {
		t.Fatalf("first call %+v", c)
	}
	if c := calls[1]; c.to != "40700000003" || c.status != "failed" || len(c.errs) != 1 ||
		c.errs[0] != (APIErrorDetail{Code: 131047, Title: "Re-engagement message"}) {
		t.Fatalf("second call %+v", c)
	}

	// Unsigned bodies never reach the callback.
	calls = nil
	req = httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	w.ServeHTTP(httptest.NewRecorder(), req)
	w.wg.Wait()
	if len(calls) != 0 {
		t.Fatalf("unsigned status reached callback: %+v", calls)
	}
}
