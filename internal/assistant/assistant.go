// Package assistant turns free-form chat text into structured procurement
// requests. Rules is the rule-based implementation; a LLM-backed one can
// replace it behind the same Assistant interface.
package assistant

import (
	"context"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

// State is a partially collected request, persisted as JSON between turns.
type State struct {
	Item string
	Qty  int
	Site string
}

// Turn is one inbound message plus the conversation state so far.
type Turn struct {
	User  domain.User
	Text  string
	State State
}

type Kind string

const (
	KindRequest Kind = "request"
	KindStatus  Kind = "status"
	KindReply   Kind = "reply"
)

// Result is the assistant's decision for a turn.
type Result struct {
	Kind  Kind
	Item  string
	Qty   int
	Site  string
	Reply string
	State State
}

// Assistant is the replaceable "AI" seam.
type Assistant interface {
	Handle(ctx context.Context, t Turn) (Result, error)
}

// CatalogItem is a requestable item. Synonyms are matched on folded text.
// Display is the plural used with counts ("30 de căști"), Singular the form
// used for one ("1 cască"); Masculine drives agreement ("cei"/"cele").
type CatalogItem struct {
	Key, Display string
	Synonyms     []string
	Masculine    bool
	Singular     string
}

// DefaultCatalog returns the demo catalog.
func DefaultCatalog() []CatalogItem {
	return []CatalogItem{
		{Key: "casti", Display: "căști", Singular: "cască", Synonyms: []string{"casti", "casca"}},
		{Key: "manusi", Display: "perechi de mănuși", Singular: "pereche de mănuși", Synonyms: []string{"manusi", "manusa"}},
		{Key: "veste", Display: "veste reflectorizante", Singular: "vestă reflectorizantă", Synonyms: []string{"veste", "vesta"}},
		{Key: "ciment", Display: "saci de ciment", Singular: "sac de ciment", Masculine: true, Synonyms: []string{"ciment"}},
		{Key: "bocanci", Display: "perechi de bocanci", Singular: "pereche de bocanci", Synonyms: []string{"bocanci", "bocanc"}},
		{Key: "ochelari", Display: "perechi de ochelari de protecție", Singular: "pereche de ochelari de protecție", Synonyms: []string{"ochelari"}},
	}
}

// DisplayName returns the Romanian display name for a catalog key, or the key
// itself when unknown.
func DisplayName(catalog []CatalogItem, key string) string {
	for _, c := range catalog {
		if c.Key == key {
			return c.Display
		}
	}
	return key
}
