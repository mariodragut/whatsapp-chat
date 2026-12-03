package meta

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func jsonEq(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestClientSendShapes(t *testing.T) {
	var body []byte
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		w.Write([]byte(`{"messages":[{"id":"x"}]}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "v23.0", "PID", "TOK", srv.Client())

	cases := []struct {
		name string
		m    domain.Outbound
		want string
	}{
		{"text", domain.Outbound{To: "407", Kind: domain.OutText, Text: "salut"},
			`{"messaging_product":"whatsapp","to":"407","type":"text","text":{"body":"salut"}}`},
		{"buttons", domain.Outbound{To: "407", Kind: domain.OutButtons, Text: "Aprobi?", Buttons: []domain.Button{
			{ID: "approve:R1", Title: "Aprobă"},
			{ID: "reject:R1", Title: "un titlu foarte lung de tot"}}},
			`{"messaging_product":"whatsapp","to":"407","type":"interactive","interactive":{"type":"button","body":{"text":"Aprobi?"},"action":{"buttons":[
{"type":"reply","reply":{"id":"approve:R1","title":"Aprobă"}},
{"type":"reply","reply":{"id":"reject:R1","title":"un titlu foarte lung"}}]}}}`},
		{"template", domain.Outbound{To: "407", Kind: domain.OutTemplate, Template: &domain.Template{
			Name: "cerere", Lang: "ro", Params: []string{"A", "B"}, ButtonPayloads: []string{"approve:R1", "reject:R1"}}},
			`{"messaging_product":"whatsapp","to":"407","type":"template","template":{"name":"cerere","language":{"code":"ro"},"components":[
{"type":"body","parameters":[{"type":"text","text":"A"},{"type":"text","text":"B"}]},
{"type":"button","sub_type":"quick_reply","index":"0","parameters":[{"type":"payload","payload":"approve:R1"}]},
{"type":"button","sub_type":"quick_reply","index":"1","parameters":[{"type":"payload","payload":"reject:R1"}]}]}}`},
	}
	for _, tc := range cases {
		if err := c.Send(context.Background(), tc.m); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if path != "/v23.0/PID/messages" || auth != "Bearer TOK" {
			t.Errorf("%s: path %q auth %q", tc.name, path, auth)
		}
		jsonEq(t, body, tc.want)
	}
}

func TestClientButtonLimits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server must not be hit for invalid button counts")
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "v23.0", "P", "T", srv.Client())
	for _, n := range []int{0, 4} {
		err := c.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutButtons, Text: "x", Buttons: make([]domain.Button, n)})
		if err == nil {
			t.Fatalf("expected error for %d buttons", n)
		}
	}
}

func TestButtonTitleRuneTruncation(t *testing.T) {
	title := "Aprobă cererea șefului țării" // cut at 20 runes lands after ș/ț region
	p, err := buildPayload(domain.Outbound{To: "1", Kind: domain.OutButtons, Text: "x", Buttons: []domain.Button{{ID: "a", Title: title}}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(p)
	var got struct {
		Interactive struct {
			Action struct {
				Buttons []struct {
					Reply struct{ Title string } `json:"reply"`
				}
			}
		}
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	tt := got.Interactive.Action.Buttons[0].Reply.Title
	if !utf8.ValidString(tt) || utf8.RuneCountInString(tt) != 20 || tt != string([]rune(title)[:20]) {
		t.Fatalf("bad title %q (%d runes)", tt, utf8.RuneCountInString(tt))
	}
}

func TestClientWindowError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":131047,"message":"Re-engagement message"}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "v23.0", "P", "T", srv.Client())
	err := c.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutText, Text: "x"})
	if !IsWindowClosed(err) {
		t.Fatalf("expected window closed, got %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 131047 || !strings.Contains(ae.Error(), "Re-engagement") {
		t.Fatalf("bad api error %v", err)
	}
	if IsWindowClosed(nil) {
		t.Fatal("nil is not window closed")
	}
}

func TestClientNonJSONError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		w.Write([]byte("bad gateway"))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "", "P", "T", nil)
	err := c.Send(context.Background(), domain.Outbound{To: "1", Kind: domain.OutText, Text: "x"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 502 {
		t.Fatalf("expected *APIError code 502, got %v", err)
	}
}
