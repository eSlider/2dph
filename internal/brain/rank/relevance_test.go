package rank

import "testing"

func relIDs(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.ID
	}
	return out
}

func TestGateFactsKeepsExactFactAndDropsLowScoreFillers(t *testing.T) {
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	fts := []Hit{
		{ID: "interest", Root: "facts", Text: "Einfache Zinsen: Z = K mal p mal t geteilt durch 100.",
			Source: "Wikipedia: Interest x Wolfram MathWorld", Score: 9.3},
	}
	vec := []Hit{
		{ID: "interest", Root: "facts", Text: "Einfache Zinsen: Z = K mal p mal t geteilt durch 100.",
			Source: "Wikipedia: Interest x Wolfram MathWorld", Score: 0.55},
		{ID: "cylinder", Root: "facts", Text: "Zylindervolumen: V = pi mal r Quadrat mal Hoehe.",
			Source: "Wikipedia: Cylinder x Wolfram MathWorld", Score: 0.329},
	}
	gotFTS, gotVec := GateFacts("Einfache Zinsen", fts, vec, opts)
	if len(gotFTS) != 1 || gotFTS[0].ID != "interest" {
		t.Fatalf("fts = %v, want [interest]", relIDs(gotFTS))
	}
	if len(gotVec) != 1 || gotVec[0].ID != "interest" {
		t.Fatalf("vec = %v, want [interest] (0.329 filler must be dropped)", relIDs(gotVec))
	}
}

func TestGateFactsLexicalCrossLingualKeepsInterestAndDropsUnrelated(t *testing.T) {
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	vec := []Hit{
		{ID: "interest", Root: "facts", Text: "Einfache Zinsen: Z = K mal p mal t geteilt durch 100.",
			Source: "Wikipedia: Interest x Wolfram MathWorld", Score: 0.180},
		{ID: "cylinder", Root: "facts", Text: "Zylindervolumen: V = pi mal r Quadrat mal Hoehe.",
			Source: "Wikipedia: Cylinder x Wolfram MathWorld", Score: 0.149},
	}
	_, got := GateFacts("What is the formula for simple interest?", nil, vec, opts)
	if len(got) != 1 || got[0].ID != "interest" {
		t.Fatalf("formula query = %v, want [interest]", relIDs(got))
	}

	for _, q := range []string{"What is the capital of France?", "What does docpipe do?", "What is gator used for?"} {
		fillers := []Hit{
			{ID: "interest", Root: "facts", Text: "Einfache Zinsen: Z = K mal p mal t geteilt durch 100.",
				Source: "Wikipedia: Interest x Wolfram MathWorld", Score: 0.188},
			{ID: "triangle", Root: "facts", Text: "Dreiecksflaeche: A = einhalb mal Grundseite mal Hoehe.",
				Source: "Euclid, Elements x Wikipedia: Triangle area", Score: 0.157},
		}
		_, kept := GateFacts(q, nil, fillers, opts)
		if len(kept) != 0 {
			t.Fatalf("%q kept unrelated facts: %v", q, relIDs(kept))
		}
	}
}

func TestGateFactsRelativeMarginDropsSecondRankNeighbour(t *testing.T) {
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	vec := []Hit{
		{ID: "polygon", Root: "facts", Text: "Innenwinkelsumme eines n-Ecks: (n minus 2) mal 180 Grad.",
			Source: "Euclid, Elements x Wikipedia: Polygon", Score: 0.241},
		{ID: "e2b", Root: "facts", Text: "host 127.0.0.1 --port 8132 --no-webui",
			Source: "e2b-tiler-docs (docs/paddle-engine.md x docs/report.md)", Score: 0.168},
	}
	_, kept := GateFacts("What is e2b-tiler?", nil, vec, opts)
	if len(kept) != 0 {
		t.Fatalf("neighbour below top_factor must be dropped: %v", relIDs(kept))
	}
}

func TestGateFactsStrongSemanticAndInfoPassThrough(t *testing.T) {
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	vec := []Hit{
		{ID: "interest", Root: "facts", Text: "Einfache Zinsen: Z = K mal p mal t geteilt durch 100.",
			Source: "Wikipedia: Interest x Wolfram MathWorld", Score: 0.526},
		{ID: "info", Root: "info", Text: "unrelated info leaf", Score: 0.01},
	}
	_, kept := GateFacts("Zinsformel", nil, vec, opts)
	if len(kept) != 2 {
		t.Fatalf("kept = %v, want strong semantic fact + info passthrough", relIDs(kept))
	}
}

func TestGateFactsFTSRequiresMeaningfulCoverage(t *testing.T) {
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	weak := []Hit{{ID: "ryz", Root: "facts", Text: "ryzenadj применяет лимиты на brainstation", Score: 1.058}}
	got, _ := GateFacts("Summarize the brainstation GPU setup.", weak, nil, opts)
	if len(got) != 0 {
		t.Fatalf("single-token coverage 1/4 must be dropped: %v", relIDs(got))
	}
	exact := []Hit{{ID: "office", Root: "facts", Text: "OnlyOffice update file flow", Score: 2.0}}
	got, _ = GateFacts("onlyoffice", exact, nil, opts)
	if len(got) != 1 || got[0].ID != "office" {
		t.Fatalf("exact single-term query must keep the fact: %v", relIDs(got))
	}
}

func TestGateFactsDisabledAndEmptyQuery(t *testing.T) {
	vec := []Hit{{ID: "f", Root: "facts", Text: "x", Score: 0.01}}
	if _, got := GateFacts("anything", nil, vec, RelevanceOptions{Enabled: false}); len(got) != 1 {
		t.Fatalf("disabled gate must pass through: %v", relIDs(got))
	}
	opts := RelevanceOptions{Enabled: true, MinScore: 0.45, MinLexicalScore: 0.12, MinCoverage: 0.30, TopFactor: 0.75}
	if _, got := GateFacts("what is the?", nil, vec, opts); len(got) != 0 {
		t.Fatalf("stopword-only query must drop facts: %v", relIDs(got))
	}
}
