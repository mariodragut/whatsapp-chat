package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func TestFold(t *testing.T) {
	for in, want := range map[string]string{
		"Căști ȘANTIER ţară ş î â": "casti santier tara s i a",
	} {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q)=%q want %q", in, got, want)
		}
	}
}

func TestDisplayName(t *testing.T) {
	c := DefaultCatalog()
	if DisplayName(c, "casti") != "căști" || DisplayName(c, "zzz") != "zzz" {
		t.Fatal("bad display name")
	}
}

func TestHandle(t *testing.T) {
	r := NewRules(DefaultCatalog())
	u := domain.User{Site: "Militari"}
	cases := []struct {
		name  string
		text  string
		state State
		kind  Kind
		item  string
		qty   int
		site  string
		reply string // substring
		st    State
	}{
		{"full", "vreau 30 de căști pe șantierul Pipera", State{}, KindRequest, "casti", 30, "Pipera", "", State{}},
		{"user site", "30 casti", State{}, KindRequest, "casti", 30, "Militari", "", State{}},
		{"word cedilla", "treizeci de căşti pe santierul X", State{}, KindRequest, "casti", 30, "X", "", State{}},
		{"site stop word", "20 manusi pe santierul Pipera Nord pentru maine", State{}, KindRequest, "manusi", 20, "Pipera Nord", "", State{}},
		{"site punct", "5 veste la șantierul Voluntari, urgent", State{}, KindRequest, "veste", 5, "Voluntari", "", State{}},
		{"missing qty", "vreau casti", State{}, KindReply, "", 0, "", "câte", State{Item: "casti"}},
		{"followup", "25", State{Item: "casti"}, KindRequest, "casti", 25, "Militari", "", State{}},
		{"unknown item", "vreau 10 tractoare", State{}, KindReply, "", 0, "", "ciment", State{Qty: 10}},
		{"status", "cererile mele", State{}, KindStatus, "", 0, "", "", State{}},
		{"status2", "Status", State{}, KindStatus, "", 0, "", "", State{}},
		{"cancel", "anulez", State{Item: "casti"}, KindReply, "", 0, "", "Am anulat cererea în curs.", State{}},
		{"greeting", "Salut", State{}, KindReply, "", 0, "", "bocanci", State{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := r.Handle(context.Background(), Turn{User: u, Text: c.text, State: c.state})
			if err != nil {
				t.Fatal(err)
			}
			if res.Kind != c.kind || res.Item != c.item || res.Qty != c.qty || res.Site != c.site {
				t.Fatalf("got %+v", res)
			}
			if !strings.Contains(res.Reply, c.reply) {
				t.Fatalf("reply %q lacks %q", res.Reply, c.reply)
			}
			if c.kind == KindReply && res.State != c.st {
				t.Fatalf("state %+v want %+v", res.State, c.st)
			}
		})
	}
}

func TestNoSiteAsksSite(t *testing.T) {
	r := NewRules(DefaultCatalog())
	res, _ := r.Handle(context.Background(), Turn{Text: "10 ciment"})
	if res.Kind != KindReply || res.State.Item != "ciment" || res.State.Qty != 10 || !strings.Contains(res.Reply, "șantier") {
		t.Fatalf("got %+v", res)
	}
}
