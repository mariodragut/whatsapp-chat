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

// numberWords are unambiguous number words.
var numberWords = map[string]int{
	"doi": 2, "doua": 2, "trei": 3, "patru": 4,
	"cinci": 5, "sase": 6, "sapte": 7, "opt": 8, "noua": 9, "zece": 10,
	"unsprezece": 11, "doisprezece": 12, "treisprezece": 13,
	"paisprezece": 14, "cincisprezece": 15, "saisprezece": 16, "saptesprezece": 17,
	"optsprezece": 18, "nouasprezece": 19, "douazeci": 20, "treizeci": 30,
	"patruzeci": 40, "cincizeci": 50, "suta": 100,
}

// weakNumberWords count only directly before an item.
var weakNumberWords = map[string]int{"o": 1, "un": 1, "una": 1, "unu": 1}

var siteStops = map[string]bool{"pentru": true, "pana": true, "maine": true}

var inflections = []string{"ului", "uri", "ul", "le", "a", "e", "i"}

type token struct {
	text       string
	start, end int // rune offsets
}

// tokenize splits on non-alphanumerics and at digit/letter boundaries.
func tokenize(runes []rune) []token {
	var toks []token
	start := -1
	flush := func(end int) {
		if start >= 0 {
			toks = append(toks, token{string(runes[start:end]), start, end})
			start = -1
		}
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			continue
		}
		if start >= 0 && unicode.IsDigit(runes[start]) != unicode.IsDigit(r) {
			flush(i)
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(runes))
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

// siteFrom collects site words starting at token index from, stopping at
// punctuation or a stop word. It returns the original-casing text and the
// consumed token indexes.
func siteFrom(orig []rune, toks []token, from int) (string, map[int]bool) {
	used := map[int]bool{}
	last := -1
	for j := from; j < len(toks); j++ {
		if siteStops[toks[j].text] {
			break
		}
		if j > from && hasPunct(orig[toks[j-1].end:toks[j].start]) {
			break
		}
		used[j] = true
		last = j
	}
	if last < 0 {
		return "", used
	}
	return string(orig[toks[from].start:toks[last].end]), used
}

// extractSite finds "santier(ul) <words>"; the keyword token is included in
// the consumed indexes.
func extractSite(orig []rune, toks []token) (string, map[int]bool) {
	for i, t := range toks {
		if !strings.HasPrefix(t.text, "santier") {
			continue
		}
		site, used := siteFrom(orig, toks, i+1)
		used[i] = true
		return site, used
	}
	return "", nil
}

// itemKey returns the catalog key for a token: the whole token or the token
// minus a short inflection suffix must equal a synonym.
func (r *Rules) itemKey(tok string) string {
	cands := []string{tok}
	for _, suf := range inflections {
		if strings.HasSuffix(tok, suf) && len(tok) > len(suf) {
			cands = append(cands, strings.TrimSuffix(tok, suf))
		}
	}
	for _, c := range r.catalog {
		for _, syn := range c.Synonyms {
			for _, cand := range cands {
				if cand == syn {
					return c.Key
				}
			}
		}
	}
	return ""
}

func (r *Rules) findItem(toks []token, skip map[int]bool) string {
	for i, t := range toks {
		if skip[i] {
			continue
		}
		if k := r.itemKey(t.text); k != "" {
			return k
		}
	}
	return ""
}

// beforeItem reports whether token i is directly followed by an item token,
// optionally through "de".
func (r *Rules) beforeItem(toks []token, i int) bool {
	j := i + 1
	if j < len(toks) && toks[j].text == "de" {
		j++
	}
	return j < len(toks) && r.itemKey(toks[j].text) != ""
}

func (r *Rules) findQty(toks []token, skip map[int]bool) int {
	for i, t := range toks {
		if skip[i] {
			continue
		}
		if n, err := strconv.Atoi(t.text); err == nil && n > 0 {
			if i > 0 && toks[i-1].text == "pentru" && !r.beforeItem(toks, i) {
				continue
			}
			return n
		}
		if n, ok := numberWords[t.text]; ok && (len(toks) == 1 || r.beforeItem(toks, i)) {
			return n
		}
		if n, ok := weakNumberWords[t.text]; ok && r.beforeItem(toks, i) {
			return n
		}
	}
	return 0
}

var nonSiteWords = map[string]bool{
	"salut": true, "buna": true, "da": true, "nu": true, "ok": true, "multumesc": true,
	"mersi": true, "ce": true, "cum": true, "ajutor": true, "status": true, "anulez": true,
}

// looksLikeSite decides whether a bare message can be a site name.
func looksLikeSite(ftext string, toks []token) bool {
	if len(toks) == 0 || len(toks) > 5 || strings.Contains(ftext, "?") {
		return false
	}
	for _, t := range toks {
		if !nonSiteWords[t.text] {
			return true
		}
	}
	return false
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
		return Result{Kind: KindStatus, State: t.State}, nil
	}

	st := t.State
	site, used := extractSite(orig, toks)
	item := r.findItem(toks, used)
	qty := r.findQty(toks, used)
	if site == "" && item == "" && qty == 0 && st.Item != "" && st.Qty > 0 && st.Site == "" &&
		looksLikeSite(ftext, toks) {
		// Bare answer to "which site?".
		site, _ = siteFrom(orig, toks, 0)
	}
	if site != "" {
		st.Site = site
	}
	if item != "" {
		st.Item = item
	}
	if qty > 0 {
		st.Qty = qty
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
		return Result{Kind: KindReply, State: st, Reply: r.qtyQuestion(st.Item) + " Scrieți câte bucăți vă trebuie, de exemplu 20."}, nil
	case st.Item == "":
		st.Site = site0(t.State, site)
		return Result{Kind: KindReply, State: st,
			Reply: "De ce material aveți nevoie? Avem:\n" + r.catalogList()}, nil
	default:
		return Result{Kind: KindReply, State: st, Reply: "Pentru ce șantier?"}, nil
	}
}

// qtyQuestion asks for the quantity with the right agreement:
// "De câte căști aveți nevoie?" / "De câți saci de ciment aveți nevoie?".
// With no item yet it asks for pieces ("bucăți", feminine).
func (r *Rules) qtyQuestion(key string) string {
	what, masculine := "bucăți", false
	if key != "" {
		what = DisplayName(r.catalog, key)
		for _, c := range r.catalog {
			if c.Key == key {
				masculine = c.Masculine
			}
		}
	}
	if masculine {
		return "De câți " + what + " aveți nevoie?"
	}
	return "De câte " + what + " aveți nevoie?"
}

// site0 returns the site explicitly known from the user (previous state or
// this message), excluding the profile fallback.
func site0(prev State, found string) string {
	if found != "" {
		return found
	}
	return prev.Site
}
