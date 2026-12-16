//go:build cgo && system_ladybug

package brain

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/eSlider/2dph/internal/brain/rank"
	"github.com/eSlider/2dph/internal/contract"
	"github.com/eSlider/2dph/pkg/cli"
)

func MainGet(args []string) int {
	opt, err := rank.ParseGet(args)
	if err != nil {
		return cli.Fail(err)
	}
	id, body, jsonOut := opt.ID, opt.Body, opt.JSONOut
	if err := openBrain(); err != nil {
		fmt.Fprintf(os.Stderr, "open brain: %v\n", err)
		return 1
	}
	defer closeBrain()
	p, gv, err := lookupLeafProvenance(id, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "brain/get: %v\n", err)
		return 1
	}
	rec := p.Rec
	out := Dict{
		{"id", rec.ID},
		{"root", rec.Root},
		{"confidence", rec.Confidence},
		{"source", rec.Source},
		{"type", rec.Type},
	}
	appendProvenanceDict := func(d Dict) Dict {
		for _, kv := range provenanceKVs(rec, p, gv) {
			if kv.V != "" {
				d = append(d, kv)
			}
		}
		return d
	}
	if jsonOut {
		resp := contract.GetResponse{
			ContractVersion: contract.ReadContractVersion,
			SchemaVersion:   contract.ReadSchemaVersion,
			ID:              rec.ID,
			Root:            rec.Root,
			Confidence:      rec.Confidence,
			Source:          rec.Source,
			Type:            rec.Type,
			ValidFrom:       rec.ValidFrom,
			ValidTo:         rec.ValidTo,
			ExternalID:      rec.ExternalID,
			SourceRev:       rec.SourceRev,
			Loc:             rec.Loc,
			How:             rec.How,
			ObservedAt:      rec.ObservedAt,
			Evidence:        p.Evidence,
			Status:          p.Status,
			ConflictsWith:   p.ConflictsWith,
			Supersedes:      p.Supersedes,
			SupersededBy:    p.SupersededBy,
			GraphVersion:    gv,
			CreatedAt:       rec.CreatedAt,
			UpdatedAt:       rec.UpdatedAt,
		}
		if body {
			resp.Text = rec.Text
		} else {
			resp.Snippet = clip(rec.Text, 280)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return b2i(enc.Encode(resp))
	}
	out = appendProvenanceDict(out)
	if body {
		out = append(out, KV{"text", rec.Text})
	} else {
		out = append(out, KV{"snippet", clip(rec.Text, 280)})
	}
	fmt.Print(toYAML(out, 0))
	return 0
}

func MainStats(args []string) int {
	opt, err := rank.ParseJSONFlag("brain-stats", args)
	if err != nil {
		return cli.Fail(err)
	}
	jsonOut := opt.JSONOut
	if err := openBrain(); err != nil {
		fmt.Fprintf(os.Stderr, "open brain: %v\n", err)
		return 1
	}
	defer closeBrain()
	s, err := leafStats()
	if err != nil {
		fmt.Fprintf(os.Stderr, "brain/stats: %v\n", err)
		return 1
	}
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return b2i(enc.Encode(s))
	}
	by := s["by_root"].(map[string]int)
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	byRoot := make(Dict, 0, len(keys))
	for _, k := range keys {
		byRoot = append(byRoot, KV{k, by[k]})
	}
	out := Dict{
		{"total", s["total"]},
		{"by_root", byRoot},
		{"db", s["db"]},
		{"model", s["model"]},
		{"schema_version", s["schema_version"]},
		{"graph_version", s["graph_version"]},
		{"index_at", s["index_at"]},
		{"import_at", s["import_at"]},
		{"kb_mtime", s["kb_mtime"]},
		{"stale", s["stale"]},
	}
	fmt.Print(toYAML(out, 0))
	return 0
}

func MainEval(args []string) int {
	opt, err := rank.ParseJSONFlag("brain-eval", args)
	if err != nil {
		return cli.Fail(err)
	}
	jsonOut := opt.JSONOut
	if err := openBrain(); err != nil {
		fmt.Fprintf(os.Stderr, "open brain: %v\n", err)
		return 1
	}
	defer closeBrain()
	recalled := 0
	details := make([]any, 0, len(rank.EvalQuestions))
	jsDetails := make([]map[string]any, 0, len(rank.EvalQuestions))
	for _, q := range rank.EvalQuestions {
		hits, err := queryFTS(q.Query, 5, rank.Filter{})
		ok := false
		if err == nil {
			frag := strings.ToLower(q.Fragment)
			for _, h := range hits {
				if strings.Contains(strings.ToLower(h.Text), frag) {
					ok = true
					break
				}
			}
		}
		if ok {
			recalled++
		}
		details = append(details, Dict{
			{"q", q.Query},
			{"fragment", q.Fragment},
			{"in_top5", ok},
		})
		jsDetails = append(jsDetails, map[string]any{
			"q": q.Query, "fragment": q.Fragment, "in_top5": ok,
		})
	}
	n := len(rank.EvalQuestions)
	recall := 0.0
	if n > 0 {
		recall = float64(recalled) / float64(n)
	}
	fRecalled, fTotal, fDetails, fJSDetails := evalFilteredGate()
	fRecall := 0.0
	if fTotal > 0 {
		fRecall = float64(fRecalled) / float64(fTotal)
	}
	// A corpus without the asked slice (e.g. no promoted facts yet) skips the
	// filtered cases: that is not a retrieval regression. When cases do run,
	// they are held to the same threshold as the unfiltered gate.
	passed := recall >= rank.EvalRecallThreshold &&
		(fTotal == 0 || fRecall >= rank.EvalRecallThreshold)
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{
			"recall@5":          round3(recall),
			"passed":            passed,
			"gate":              n,
			"details":           jsDetails,
			"filtered_recall@5": round3(fRecall),
			"filtered_gate":     fTotal,
			"filtered_details":  fJSDetails,
		})
	} else {
		out := Dict{
			{"recall@5", round3(recall)},
			{"passed", passed},
			{"gate", n},
			{"details", details},
			{"filtered_recall@5", round3(fRecall)},
			{"filtered_gate", fTotal},
			{"filtered_details", fDetails},
		}
		fmt.Print(toYAML(out, 0))
	}
	if !passed {
		return 2
	}
	return 0
}

// provenanceKVs serializes provenance fields for CLI/YAML output (same shape
// as JSON omitempty: empty slices/strings are skipped by caller). graph_version
// is added separately to top-level JSON; for hit/detail it is part of the row.
func provenanceKVs(rec leafRecord, p *leafProvenance, gv string) []KV {
	out := []KV{
		{"external_id", rec.ExternalID},
		{"source_rev", rec.SourceRev},
		{"loc", rec.Loc},
		{"how", rec.How},
		{"observed_at", rec.ObservedAt},
		{"valid_from", rec.ValidFrom},
		{"valid_to", rec.ValidTo},
		{"status", p.Status},
		{"graph_version", gv},
	}
	if rec.CreatedAt != "" {
		out = append(out, KV{"created_at", rec.CreatedAt})
	}
	if rec.UpdatedAt != "" {
		out = append(out, KV{"updated_at", rec.UpdatedAt})
	}
	if len(p.Evidence) > 0 {
		ev := make([]any, 0, len(p.Evidence))
		for _, e := range p.Evidence {
			ev = append(ev, Dict{
				{"source", e.Source}, {"loc", e.Loc}, {"source_rev", e.SourceRev},
				{"observed_at", e.ObservedAt}, {"kind", e.Kind},
			})
		}
		out = append(out, KV{"evidence", ev})
	}
	if len(p.ConflictsWith) > 0 {
		out = append(out, KV{"conflicts_with", stringsToAny(p.ConflictsWith)})
	}
	if len(p.Supersedes) > 0 {
		out = append(out, KV{"supersedes", stringsToAny(p.Supersedes)})
	}
	if len(p.SupersededBy) > 0 {
		out = append(out, KV{"superseded_by", stringsToAny(p.SupersededBy)})
	}
	return out
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// evalFilteredGate runs the filter-aware cases of rank.EvalFilteredQuestions
// (issue #3) through the real retrieval path (root/repo/as-of applied before
// the top-k cut). A case passes when the fragment survives the top-5 cut and
// every returned hit is eligible — a filter leak or an empty answer from a
// rare root both fail. Cases whose corpus slice is absent are skipped: an
// empty corpus is not a retrieval bug (the same honesty rule as
// "throttled ≠ absence"). Returns recalled, total and the per-case reports.
func evalFilteredGate() (int, int, []any, []map[string]any) {
	const k = 5
	recalled, total := 0, 0
	details := make([]any, 0, len(rank.EvalFilteredQuestions))
	jsDetails := make([]map[string]any, 0, len(rank.EvalFilteredQuestions))
	for _, q := range rank.EvalFilteredQuestions {
		rep := map[string]any{
			"q": q.Query, "fragment": q.Fragment, "root": q.Root,
			"repo": q.Repo, "as_of": q.AsOf,
		}
		if !corpusHasSlice(q) {
			rep["skipped"] = "no matching leafs in corpus"
			details = append(details, dictFromMap(rep))
			jsDetails = append(jsDetails, rep)
			continue
		}
		emb, embErr := embedQueryFn(q.Query)
		hits, err := searchHitsEmb(q.Query, emb, q.Filter(), k, false, false)
		if embErr != nil {
			rep["note"] = "fts-only (no embedding model)"
		}
		inTop, eligible := false, true
		if err != nil {
			rep["error"] = err.Error()
		} else {
			f := q.Filter()
			for i, h := range hits {
				if !f.Eligible(h.Root, h.Source, h.ValidFrom, h.ValidTo) {
					eligible = false
				}
				if i < k && strings.Contains(strings.ToLower(h.Text), strings.ToLower(q.Fragment)) {
					inTop = true
				}
			}
		}
		ok := err == nil && inTop && eligible
		rep["in_top5"] = inTop
		rep["eligible"] = eligible
		rep["hits"] = len(hits)
		total++
		if ok {
			recalled++
		}
		details = append(details, dictFromMap(rep))
		jsDetails = append(jsDetails, rep)
	}
	return recalled, total, details, jsDetails
}

// corpusHasSlice reports whether the corpus holds at least one leaf the case
// could retrieve: the asked root, or a source containing the asked repo.
func corpusHasSlice(q rank.EvalQuestion) bool {
	brainMu.RLock()
	defer brainMu.RUnlock()
	if conn == nil {
		return false
	}
	stmtText := "MATCH (l:Leaf) RETURN count(*)"
	params := map[string]any{}
	switch {
	case q.Root != "":
		stmtText = "MATCH (l:Leaf {root:$root}) RETURN count(*)"
		params["root"] = q.Root
	case q.Repo != "":
		stmtText = "MATCH (l:Leaf) WHERE contains(l.source, $repo) RETURN count(*)"
		params["repo"] = q.Repo
	default:
		return true
	}
	stmt, err := conn.Prepare(stmtText)
	if err != nil {
		return false
	}
	defer stmt.Close()
	res, err := conn.Execute(stmt, params)
	if err != nil {
		return false
	}
	defer res.Close()
	if !res.HasNext() {
		return false
	}
	row, err := res.Next()
	if err != nil {
		return false
	}
	vals, err := row.GetAsSlice()
	if err != nil || len(vals) == 0 {
		return false
	}
	return asInt(vals[0]) > 0
}

func dictFromMap(m map[string]any) Dict {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(Dict, 0, len(keys))
	for _, k := range keys {
		out = append(out, KV{k, m[k]})
	}
	return out
}

func leafStats() (map[string]any, error) {
	brainMu.RLock()
	defer brainMu.RUnlock()
	if conn == nil {
		return nil, fmt.Errorf("brain not open")
	}
	res, err := conn.Query("MATCH (l:Leaf) RETURN l.root, count(*)")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	byRoot := map[string]int{}
	total := 0
	for res.HasNext() {
		row, err := res.Next()
		if err != nil {
			return nil, err
		}
		vals, err := row.GetAsSlice()
		if err != nil || len(vals) < 2 {
			continue
		}
		n := int(asInt(vals[1]))
		byRoot[fmt.Sprint(vals[0])] = n
		total += n
	}
	fresh := ViewFreshnessForDB(dbPath())
	return map[string]any{
		"total":            total,
		"by_root":          byRoot,
		"db":               dbPath(),
		"model":            ModelID,
		"index_at":         fresh.IndexAt,
		"import_at":        fresh.ImportAt,
		"kb_mtime":         fresh.KBMtime,
		"pack_mtime":       fresh.PackMtime,
		"stale":            fresh.Stale,
		"stale_after":      fresh.StaleAfter,
		"last_error":       fresh.LastError,
		"contract_version": contract.ReadContractVersion,
		"schema_version":   contract.ReadSchemaVersion,
		"graph_version":    ComputeGraphVersion(dbPath()),
	}, nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func round3(f float64) float64 {
	return float64(int(f*1000+0.5)) / 1000
}
