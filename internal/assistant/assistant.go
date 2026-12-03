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
type CatalogItem struct {
	Key, Display string
	Synonyms     []string
}

// DefaultCatalog returns the demo catalog.
func DefaultCatalog() []CatalogItem {
	return []CatalogItem{
		{"casti", "căști", []string{"casti", "casca"}},
		{"manusi", "mănuși", []string{"manusi", "manusa"}},
		{"veste", "veste reflectorizante", []string{"veste", "vesta"}},
		{"ciment", "saci ciment", []string{"ciment"}},
		{"bocanci", "bocanci", []string{"bocanci", "bocanc"}},
		{"ochelari", "ochelari de protecție", []string{"ochelari"}},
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
