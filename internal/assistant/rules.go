package assistant

import (
	"context"
	"strconv"
	"strings"
	"unicode"
)

// Rules is the rule-based Romanian parser.
type Rules struct {
	catalog []CatalogItem
}

func NewRules(catalog []CatalogItem) *Rules { return &Rules{catalog: catalog} }

var foldMap = map[rune]rune{
	'ă': 'a', 'â': 'a', 'î': 'i',
	'ș': 's', 'ş': 's', 'ț': 't', 'ţ': 't',
}

// Fold lowercases and strips Romanian diacritics (both comma-below and
// cedilla forms). It maps rune to rune, so rune offsets are preserved.
func Fold(s string) string {
	out := []rune(s)
	for i, r := range out {
		r = unicode.ToLower(r)
		if m, ok := foldMap[r]; ok {
			r = m
		}
		out[i] = r
	}
	return string(out)
}

var numberWords = map[string]int{
	"unu": 1, "una": 1, "un": 1, "o": 1, "doi": 2, "doua": 2, "trei": 3, "patru": 4,
	"cinci": 5, "sase": 6, "sapte": 7, "opt": 8, "noua": 9, "zece": 10,
	"unsprezece": 11, "doisprezece": 12, "doua sprezece": 12, "treisprezece": 13,
	"paisprezece": 14, "cincisprezece": 15, "saisprezece": 16, "saptesprezece": 17,
	"optsprezece": 18, "nouasprezece": 19, "douazeci": 20, "treizeci": 30,
	"patruzeci": 40, "cincizeci": 50, "o suta": 100, "suta": 100,
}

var siteStops = map[string]bool{"pentru": true, "pana": true, "maine": true}

type token struct {
	text       string
	start, end int // rune offsets
}

func tokenize(runes []rune) []token {
	var toks []token
	start := -1
	for i := 0; i <= len(runes); i++ {
		in := i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]))
		if in && start < 0 {
			start = i
		} else if !in && start >= 0 {
			toks = append(toks, token{string(runes[start:i]), start, i})
			start = -1
		}
	}
	return toks
}

func hasPunct(runes []rune) bool {
	for _, r := range runes {
		if strings.ContainsRune(",.;:!?()", r) {
			return true
		}
	}
	return false
}

// extractSite returns the site name (original casing) and the indexes of the
// tokens it consumed, including the "santier(ul)" keyword.
func extractSite(orig []rune, toks []token) (string, map[int]bool) {
	for i, t := range toks {
		if !strings.HasPrefix(t.text, "santier") {
			continue
		}
		used := map[int]bool{i: true}
		j := i + 1
		last := -1
		for ; j < len(toks); j++ {
			if siteStops[toks[j].text] || hasPunct(orig[toks[j-1].end:toks[j].start]) {
				break
			}
			used[j] = true
			last = j
		}
		if last < 0 {
			return "", used
		}
		return string(orig[toks[i+1].start:toks[last].end]), used
	}
	return "", nil
}

func (r *Rules) findItem(toks []token) string {
	for _, t := range toks {
		for _, c := range r.catalog {
			for _, syn := range c.Synonyms {
				if strings.HasPrefix(t.text, syn) {
					return c.Key
				}
			}
		}
	}
	return ""
}

func findQty(toks []token, skip map[int]bool) int {
	for i, t := range toks {
		if skip[i] {
			continue
		}
		if n, err := strconv.Atoi(t.text); err == nil && n > 0 {
			return n
		}
		if n, ok := numberWords[t.text]; ok {
			return n
		}
	}
	return 0
}

func hasWord(toks []token, words ...string) bool {
	for _, t := range toks {
		for _, w := range words {
			if t.text == w {
				return true
			}
		}
	}
	return false
}

func (r *Rules) catalogList() string {
	names := make([]string, len(r.catalog))
	for i, c := range r.catalog {
		names[i] = "• " + c.Display
	}
	return strings.Join(names, "\n")
}

func (r *Rules) help() string {
	return "Bună! Pot înregistra cereri de materiale. Spuneți, de exemplu: „vreau 30 de căști pe șantierul Pipera”.\nMateriale disponibile:\n" + r.catalogList()
}

// Handle implements Assistant.
func (r *Rules) Handle(_ context.Context, t Turn) (Result, error) {
	orig := []rune(t.Text)
	folded := []rune(Fold(t.Text))
	toks := tokenize(folded)
	ftext := string(folded)

	if hasWord(toks, "anulez", "renunt") {
		return Result{Kind: KindReply, Reply: "Am anulat cererea în curs."}, nil
	}
	if hasWord(toks, "status") || strings.Contains(ftext, "cererile mele") {
		return Result{Kind: KindStatus}, nil
	}

	st := t.State
	site, used := extractSite(orig, toks)
	if site != "" {
		st.Site = site
	}
	if item := r.findItem(toks); item != "" {
		st.Item = item
	}
	if q := findQty(toks, used); q > 0 {
		st.Qty = q
	}

	if st == (State{}) {
		return Result{Kind: KindReply, Reply: r.help()}, nil
	}
	if st.Site == "" {
		st.Site = t.User.Site
	}

	switch {
	case st.Item != "" && st.Qty > 0 && st.Site != "":
		return Result{Kind: KindRequest, Item: st.Item, Qty: st.Qty, Site: st.Site}, nil
	case st.Qty <= 0:
		// Site fallback is not persisted; only what the user said is carried.
		st.Site = site0(t.State, site)
		what := "bucăți"
		if st.Item != "" {
			what = DisplayName(r.catalog, st.Item)
		}
		return Result{Kind: KindReply, State: st, Reply: "Câte " + what + " aveți nevoie? Scrieți câte bucăți vă trebuie, de exemplu 20."}, nil
	case st.Item == "":
		st.Site = site0(t.State, site)
		return Result{Kind: KindReply, State: st,
			Reply: "Ce material aveți nevoie? Avem:\n" + r.catalogList()}, nil
	default:
		return Result{Kind: KindReply, State: st, Reply: "Pentru ce șantier este cererea?"}, nil
	}
}

// site0 returns the site explicitly known from the user (previous state or
// this message), excluding the profile fallback.
func site0(prev State, found string) string {
	if found != "" {
		return found
	}
	return prev.Site
}
