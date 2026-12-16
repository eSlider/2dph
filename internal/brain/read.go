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
	out = appendProvenanceDict(out)
	if body {
		out = append(out, KV{"text", rec.Text})
	} else {
		out = append(out, KV{"snippet", clip(rec.Text, 280)})
	}
	if jsonOut {
		m := map[string]any{}
		for _, kv := range out {
			m[kv.K] = kv.V
		}
		m["contract_version"] = contract.ReadContractVersion
		m["schema_version"] = contract.ReadSchemaVersion
		m["graph_version"] = gv
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return b2i(enc.Encode(m))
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
		hits, err := queryFTS(q.Query, 5)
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
	passed := recall >= rank.EvalRecallThreshold
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{
			"recall@5": round3(recall),
			"passed":   passed,
			"gate":     n,
			"details":  jsDetails,
		})
	} else {
		out := Dict{
			{"recall@5", round3(recall)},
			{"passed", passed},
			{"gate", n},
			{"details", details},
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
