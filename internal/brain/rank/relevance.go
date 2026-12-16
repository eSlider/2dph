package rank

import (
	"strings"
	"unicode"
)

// RelevanceOptions is the deterministic relevance gate for facts hits
// (issue #354). The facts root is tiny compared to info, so filter-aware
// retrieval returns the nearest facts for any query; this gate rejects facts
// that have neither lexical support nor enough semantic similarity.
type RelevanceOptions struct {
	Enabled         bool
	MinScore        float64 // strong cosine similarity accepted without lexical support
	MinLexicalScore float64 // minimum cosine for a lexically supported vector hit
	MinCoverage     float64 // share of meaningful query terms present in the hit
	TopFactor       float64 // lexically supported hit must be >= TopFactor * top fact score
}

// relevanceStopwords are query words that carry no topical evidence. Kept
// small and language-local (EN/DE/RU) so exact identifiers and content words
// always count.
var relevanceStopwords = map[string]bool{
	"a": true, "an": true, "the": true, "is": true, "are": true, "am": true,
	"were": true, "be": true, "been": true, "being": true,
	"do": true, "does": true, "did": true, "done": true,
	"what": true, "which": true, "who": true, "whom": true, "whose": true,
	"when": true, "where": true, "why": true, "how": true,
	"of": true, "for": true, "to": true, "in": true, "on": true, "at": true,
	"by": true, "with": true, "from": true, "into": true, "about": true,
	"as": true, "and": true, "or": true, "but": true, "not": true, "no": true,
	"this": true, "that": true, "these": true, "those": true, "it": true, "its": true,
	"i": true, "you": true, "we": true, "they": true, "he": true, "she": true,
	"him": true, "her": true, "his": true, "their": true, "our": true, "my": true,
	"me": true, "us": true, "them": true, "please": true, "tell": true, "show": true,
	"can": true, "could": true, "should": true, "would": true, "will": true,
	"may": true, "might": true, "must": true, "have": true, "has": true, "had": true,
	// German function words.
	"der": true, "die": true, "das": true, "den": true, "dem": true, "des": true,
	"ein": true, "eine": true, "einen": true, "einem": true, "einer": true, "eines": true,
	"und": true, "oder": true, "ist": true, "sind": true, "war": true, "waren": true,
	"wie": true, "wer": true, "wo": true, "wann": true, "was": true,
	"welche": true, "welcher": true, "welches": true, "welchen": true, "welchem": true,
	"für": true, "mit": true, "von": true, "zu": true, "im": true,
	"auf": true, "aus": true, "bei": true, "nach": true, "über": true,
	"unter": true, "sich": true, "man": true, "wird": true, "werden": true,
	"hat": true, "haben": true, "kann": true, "könnte": true, "bitte": true,
	// Russian function words.
	"что": true, "как": true, "где": true, "когда": true, "кто": true, "это": true,
	"для": true, "или": true, "при": true, "про": true, "о": true, "об": true,
	"в": true, "во": true, "на": true, "с": true, "со": true, "из": true,
	"к": true, "ко": true, "по": true, "и": true, "а": true, "но": true,
	"не": true, "ли": true, "же": true, "бы": true, "то": true, "такое": true,
	"такой": true, "какая": true, "какой": true, "какие": true,
	"расскажи": true, "объясни": true, "покажи": true, "найди": true, "мне": true,
}

// relevanceTokens splits text into lowercase word tokens.
func relevanceTokens(s string) []string {
	s = strings.ToLower(s)
	out := make([]string, 0, 8)
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		tok := b.String()
		b.Reset()
		if !relevanceStopwords[tok] {
			out = append(out, tok)
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

// QueryTerms returns the deduplicated meaningful query terms.
func QueryTerms(query string) []string {
	raw := relevanceTokens(query)
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

func relevanceTokenMatch(queryTok string, hitTokens map[string]bool) bool {
	if hitTokens[queryTok] {
		return true
	}
	for tok := range hitTokens {
		if relevancePrefixMatch(queryTok, tok) {
			return true
		}
	}
	return false
}

func relevancePrefixMatch(a, b string) bool {
	if a == b || a == "" || b == "" {
		return false
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	if len(ra) >= 4 && strings.HasPrefix(string(rb), string(ra)) {
		return true
	}
	// German compounds and inflections (Zinsformel/Zinsen, Formel/Formel):
	// two long tokens sharing a 4-rune stem are the same concept.
	if len(ra) >= 5 && len(rb) >= 5 {
		n := 0
		for n < len(ra) && n < len(rb) && ra[n] == rb[n] {
			n++
		}
		if n >= 4 {
			return true
		}
	}
	return false
}

// lexicalSupport returns matched query terms and the coverage ratio against a
// hit's text and provenance metadata (source/loc/external_id).
func lexicalSupport(terms []string, text string) (int, float64) {
	if len(terms) == 0 {
		return 0, 0
	}
	hitTokens := map[string]bool{}
	for _, tok := range relevanceTokens(text) {
		hitTokens[tok] = true
	}
	matched := 0
	for _, term := range terms {
		if relevanceTokenMatch(term, hitTokens) {
			matched++
		}
	}
	return matched, float64(matched) / float64(len(terms))
}

func hitSearchText(h Hit) string {
	return strings.Join([]string{h.Text, h.Source, h.Loc, h.ExternalID}, " ")
}

func keepFactVectorHit(terms []string, h Hit, score, topScore float64, opts RelevanceOptions) bool {
	if score >= opts.MinScore {
		return true
	}
	matched, cov := lexicalSupport(terms, hitSearchText(h))
	if matched == 0 || cov < opts.MinCoverage {
		return false
	}
	if score < opts.MinLexicalScore {
		return false
	}
	if topScore > 0 && score < topScore*opts.TopFactor {
		return false
	}
	return true
}

func keepFactFTSHit(terms []string, h Hit, opts RelevanceOptions) bool {
	matched, cov := lexicalSupport(terms, hitSearchText(h))
	return matched > 0 && cov >= opts.MinCoverage
}

// GateFacts applies the relevance gate to facts hits only (info hits pass
// through unchanged). fts hits are lexical candidates (coverage gate); vec
// hits carry cosine similarity (score/lexical/margin gate). When enabled and
// the query has no meaningful terms, facts are dropped rather than returning
// nearest-neighbour filler.
func GateFacts(query string, fts, vec []Hit, opts RelevanceOptions) ([]Hit, []Hit) {
	if !opts.Enabled {
		return fts, vec
	}
	terms := QueryTerms(query)
	filter := func(in []Hit, keep func(Hit) bool) []Hit {
		out := make([]Hit, 0, len(in))
		for _, h := range in {
			if h.Root != "facts" || keep(h) {
				out = append(out, h)
			}
		}
		return out
	}
	if len(terms) == 0 {
		return filter(fts, func(Hit) bool { return false }), filter(vec, func(Hit) bool { return false })
	}
	topScore := 0.0
	for _, h := range vec {
		if h.Root == "facts" && h.Score > topScore {
			topScore = h.Score
		}
	}
	fts = filter(fts, func(h Hit) bool { return keepFactFTSHit(terms, h, opts) })
	vec = filter(vec, func(h Hit) bool { return keepFactVectorHit(terms, h, h.Score, topScore, opts) })
	return fts, vec
}
