//go:build cgo && system_ladybug

package brain

import (
	"math"
	"strings"
	"testing"
)

func unitEmbed(parts map[int]float64) []float64 {
	v := make([]float64, EmbedDim)
	sum := 0.0
	for i, x := range parts {
		v[i] = x
		sum += x * x
	}
	if sum >= 1 {
		norm := math.Sqrt(sum)
		for i, x := range parts {
			v[i] = x / norm
		}
		return v
	}
	v[EmbedDim-1] = math.Sqrt(1 - sum)
	return v
}

func relevanceFixtureLeafs() []LeafInput {
	e := func(i int) []float64 {
		v := make([]float64, EmbedDim)
		v[i] = 1
		return v
	}
	return []LeafInput{
		{
			Text:   "Einfache Zinsen: Z = K mal p mal t geteilt durch 100 (K Kapital, p Zinssatz in Prozent, t Jahre).",
			Source: "Wikipedia: Interest x Wolfram MathWorld", ExternalID: "law-arith-interest",
			Root: "facts", Confidence: "confirmed", Type: "fact", Loc: "https://en.wikipedia.org/wiki/Interest",
			How: "brain /ingest", Embedding: e(0),
		},
		{
			Text:   "Zylindervolumen: V = pi mal r Quadrat mal Hoehe.",
			Source: "Wikipedia: Cylinder x Wolfram MathWorld", ExternalID: "law-geom-cylinder",
			Root: "facts", Confidence: "confirmed", Type: "fact", Embedding: e(1),
		},
		{
			Text:   "host 127.0.0.1 --port 8132 --no-webui",
			Source: "e2b-tiler-docs (docs/paddle-engine.md x docs/report.md)", ExternalID: "fact-e2b",
			Root: "facts", Confidence: "confirmed", Type: "fact", Embedding: e(2),
		},
		{
			Text:   "unrelated info leaf about gardening",
			Source: "docs/garden.md", Root: "info", Confidence: "confirmed", Type: "reference", Embedding: e(4),
		},
	}
}

func TestRelevanceGateFactsE2E(t *testing.T) {
	dbpath := annFixtureDBLeafs(t, relevanceFixtureLeafs())
	openFixtureRead(t, dbpath)
	setAnnCfg(t, false, "")

	formulaQ := unitEmbed(map[int]float64{0: 0.180, 1: 0.140, 2: 0.100})
	capitalQ := unitEmbed(map[int]float64{0: 0.130, 1: 0.120, 2: 0.110, 4: 0.050})
	e2bQ := unitEmbed(map[int]float64{1: 0.241, 2: 0.168})
	zero := make([]float64, EmbedDim)

	queries := map[string][]float64{
		"What is the formula for simple interest?": formulaQ,
		"What is the capital of France?":           capitalQ,
		"What does docpipe do?":                    capitalQ,
		"What is gator used for?":                  capitalQ,
		"What is e2b-tiler?":                       e2bQ,
		"Einfache Zinsen":                          zero,
	}
	prevEmbed := embedQueryFn
	embedQueryFn = func(q string) ([]float64, error) {
		if v, ok := queries[q]; ok {
			return v, nil
		}
		return zero, nil
	}
	t.Cleanup(func() { embedQueryFn = prevEmbed })

	// Exact fact query stays available through FTS even with a zero vector.
	hits, err := searchHits("Einfache Zinsen", "facts", "", 5, "", false, false)
	if err != nil {
		t.Fatalf("exact search: %v", err)
	}
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "Einfache Zinsen") {
		t.Fatalf("exact query hits = %+v", hits)
	}

	// Cross-lingual formula query keeps the relevant fact and drops fillers.
	hits, err = searchHits("What is the formula for simple interest?", "facts", "", 5, "", false, false)
	if err != nil {
		t.Fatalf("formula search: %v", err)
	}
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "Einfache Zinsen") {
		t.Fatalf("formula query hits = %+v", hits)
	}

	// Unrelated queries must not return nearest-neighbour facts.
	for _, q := range []string{"What is the capital of France?", "What does docpipe do?", "What is gator used for?", "What is e2b-tiler?"} {
		hits, err = searchHits(q, "facts", "", 5, "", false, false)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if len(hits) != 0 {
			t.Fatalf("%q returned unrelated facts: %+v", q, hits)
		}
	}

	// Unfiltered search keeps the low-score info leaf but drops unrelated facts.
	hits, err = searchHits("What is the capital of France?", "", "", 5, "", false, false)
	if err != nil {
		t.Fatalf("unfiltered search: %v", err)
	}
	sawInfo := false
	for _, h := range hits {
		if h.Root == "facts" {
			t.Fatalf("unfiltered search leaked fact %s for unrelated query", h.ID)
		}
		if h.Root == "info" {
			sawInfo = true
		}
	}
	if !sawInfo {
		t.Fatalf("info search must remain unaffected: %+v", hits)
	}
}
