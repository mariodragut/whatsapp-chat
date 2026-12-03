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
		{"missing qty", "vreau casti", State{}, KindReply, "", 0, "", "De câte căști aveți nevoie?", State{Item: "casti"}},
		{"missing qty pairs", "vreau manusi", State{}, KindReply, "", 0, "", "De câte perechi de mănuși aveți nevoie?", State{Item: "manusi"}},
		{"missing qty masculine", "vreau ciment", State{}, KindReply, "", 0, "", "De câți saci de ciment aveți nevoie?", State{Item: "ciment"}},
		{"missing item", "vreau 10 bucati", State{}, KindReply, "", 0, "", "De ce material aveți nevoie?", State{Qty: 10}},
		{"followup", "25", State{Item: "casti"}, KindRequest, "casti", 25, "Militari", "", State{}},
		{"unknown item", "vreau 10 tractoare", State{}, KindReply, "", 0, "", "ciment", State{Qty: 10}},
		{"status", "cererile mele", State{}, KindStatus, "", 0, "", "", State{}},
		{"status2", "Status", State{}, KindStatus, "", 0, "", "", State{}},
		{"cancel", "anulez", State{Item: "casti"}, KindReply, "", 0, "", "Am anulat cererea în curs.", State{}},
		{"glued", "30casti", State{}, KindRequest, "casti", 30, "Militari", "", State{}},
		{"castigul", "vreau castigul", State{}, KindReply, "", 0, "", "ciment", State{}},
		{"cascaval", "vreau cascaval", State{}, KindReply, "", 0, "", "ciment", State{}},
		{"need", "am nevoie de 30 casti la santierul Pipera", State{}, KindRequest, "casti", 30, "Pipera", "", State{}},
		{"saci", "trimiteti 5 saci de ciment pe santier Militari", State{}, KindRequest, "ciment", 5, "Militari", "", State{}},
		{"pentru o echipa", "casti pentru o echipa", State{}, KindReply, "", 0, "", "De câte", State{Item: "casti"}},
		{"pentru 10 oameni", "casti, pentru 10 oameni", State{}, KindReply, "", 0, "", "De câte", State{Item: "casti"}},
		{"status keeps state", "status", State{Item: "casti", Qty: 5}, KindStatus, "", 0, "", "", State{}},
		{"pentru 30 casti", "pentru 30 casti la santierul Pipera", State{}, KindRequest, "casti", 30, "Pipera", "", State{}},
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

func TestStatusKeepsState(t *testing.T) {
	r := NewRules(DefaultCatalog())
	in := State{Item: "casti", Qty: 5}
	res, _ := r.Handle(context.Background(), Turn{Text: "status", State: in})
	if res.Kind != KindStatus || res.State != in {
		t.Fatalf("got %+v", res)
	}
}

func TestNotASiteWhileAwaitingSite(t *testing.T) {
	r := NewRules(DefaultCatalog())
	in := State{Item: "casti", Qty: 5}
	for _, txt := range []string{"salut", "Mulțumesc", "unde este?", "una doua trei patru cinci sase sapte"} {
		res, _ := r.Handle(context.Background(), Turn{Text: txt, State: in})
		if res.Kind != KindReply || res.State != in || !strings.Contains(res.Reply, "Pentru ce șantier?") {
			t.Fatalf("%q: got %+v", txt, res)
		}
	}
}

func TestMultiTurnBareSite(t *testing.T) {
	r := NewRules(DefaultCatalog())
	var st State
	var res Result
	for _, txt := range []string{"casti", "20", "Pipera"} {
		res, _ = r.Handle(context.Background(), Turn{Text: txt, State: st})
		st = res.State
	}
	if res.Kind != KindRequest || res.Item != "casti" || res.Qty != 20 || res.Site != "Pipera" {
		t.Fatalf("got %+v", res)
	}
}

func TestNoSiteAsksSite(t *testing.T) {
	r := NewRules(DefaultCatalog())
	res, _ := r.Handle(context.Background(), Turn{Text: "10 ciment"})
	if res.Kind != KindReply || res.State.Item != "ciment" || res.State.Qty != 10 || !strings.Contains(res.Reply, "șantier") {
		t.Fatalf("got %+v", res)
	}
}
