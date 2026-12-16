//go:build cgo && system_ladybug

package brain

import (
	"fmt"
	"sort"
	"strings"

	"github.com/eSlider/2dph/internal/contract"
)

type leafRecord struct {
	ID         string
	Text       string
	Root       string
	Confidence string
	Source     string
	Type       string
	ValidFrom  string
	ValidTo    string
	ExternalID string
	SourceRev  string
	Loc        string
	How        string
	ObservedAt string
	CreatedAt  string
	UpdatedAt  string
}

type leafProvenance struct {
	Rec           leafRecord
	Evidence      []contract.Evidence
	Status        string
	ConflictsWith []string
	Supersedes    []string
	SupersededBy  []string
}

const leafFullStmt = "MATCH (l:Leaf {id:$id}) RETURN l.id, l.text, l.root, l.confidence, " +
	"l.source, l.type, l.valid_from, l.valid_to, l.external_id, l.source_rev, l.loc, " +
	"l.how, l.observed_at, l.created_at, l.updated_at"

func recordFromVals(vals []any) (leafRecord, bool) {
	if len(vals) < 15 {
		return leafRecord{}, false
	}
	return leafRecord{
		ID:         nullStr(vals[0]),
		Text:       nullStr(vals[1]),
		Root:       nullStr(vals[2]),
		Confidence: nullStr(vals[3]),
		Source:     nullStr(vals[4]),
		Type:       nullStr(vals[5]),
		ValidFrom:  nullStr(vals[6]),
		ValidTo:    nullStr(vals[7]),
		ExternalID: nullStr(vals[8]),
		SourceRev:  nullStr(vals[9]),
		Loc:        nullStr(vals[10]),
		How:        nullStr(vals[11]),
		ObservedAt: nullStr(vals[12]),
		CreatedAt:  nullStr(vals[13]),
		UpdatedAt:  nullStr(vals[14]),
	}, true
}

// loadProvenance loads full leaf records + derived provenance (evidence,
// status, explicit conflicts, version chains by source+external_id) for ids.
// Missing ids are omitted from the map (callers emit an explicit missing
// status). graph_version is the stable snapshot id of the current DB state.
func loadProvenance(ids []string, asOf string) (map[string]*leafProvenance, string, error) {
	out := map[string]*leafProvenance{}
	seen := map[string]bool{}
	uniq := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		uniq = append(uniq, id)
	}
	dbpath := dbPath()
	gv := ComputeGraphVersion(dbpath)
	if len(uniq) == 0 {
		return out, gv, nil
	}
	day := asOf
	if day == "" {
		day = contract.TodayUTC()
	}

	brainMu.RLock()
	if conn == nil {
		brainMu.RUnlock()
		return nil, gv, fmt.Errorf("brain not open")
	}
	stmt, err := conn.Prepare(leafFullStmt)
	if err != nil {
		brainMu.RUnlock()
		return nil, gv, err
	}
	recs := make(map[string]leafRecord, len(uniq))
	for _, id := range uniq {
		res, err := conn.Execute(stmt, map[string]any{"id": id})
		if err != nil {
			stmt.Close()
			brainMu.RUnlock()
			return nil, gv, err
		}
		if res.HasNext() {
			row, rerr := res.Next()
			if rerr == nil {
				vals, verr := row.GetAsSlice()
				if verr == nil {
					if rec, ok := recordFromVals(vals); ok {
						recs[rec.ID] = rec
					}
				}
			}
		}
		res.Close()
	}
	stmt.Close()
	if len(recs) == 0 {
		brainMu.RUnlock()
		return out, gv, nil
	}

	// Version chains: one scan constrained to the (source, external_id) pairs
	// of requested leafs with non-empty external_id.
	type pair struct{ source, eid string }
	pairs := map[pair]bool{}
	for _, rec := range recs {
		if rec.ExternalID != "" {
			pairs[pair{rec.Source, rec.ExternalID}] = true
		}
	}
	type verRow struct {
		id, source, eid, obs string
	}
	versions := map[pair][]verRow{}
	if len(pairs) > 0 {
		clauses := make([]string, 0, len(pairs))
		args := map[string]any{}
		i := 0
		for p := range pairs {
			clauses = append(clauses, fmt.Sprintf("(l.source=$s%d AND l.external_id=$e%d)", i, i))
			args[fmt.Sprintf("s%d", i)] = p.source
			args[fmt.Sprintf("e%d", i)] = p.eid
			i++
		}
		q := "MATCH (l:Leaf) WHERE " + strings.Join(clauses, " OR ") +
			" RETURN l.id, l.source, l.external_id, l.observed_at"
		if vstmt, perr := conn.Prepare(q); perr == nil {
			if vres, verr := conn.Execute(vstmt, args); verr == nil {
				for vres.HasNext() {
					row, rerr := vres.Next()
					if rerr != nil {
						continue
					}
					vals, verr := row.GetAsSlice()
					if verr != nil || len(vals) < 4 {
						continue
					}
					p := pair{nullStr(vals[1]), nullStr(vals[2])}
					versions[p] = append(versions[p], verRow{
						id: nullStr(vals[0]), source: p.source, eid: p.eid, obs: nullStr(vals[3]),
					})
				}
				vres.Close()
			}
			vstmt.Close()
		}
	}

	// Explicit conflict edges (SYNAPTIC type conflict|conflicts_with, both
	// directions).
	conflictAdj := map[string][]string{}
	if cstmt, cerr := conn.Prepare(
		"MATCH (a:Leaf)-[r:SYNAPTIC]->(b:Leaf) WHERE r.type='conflict' OR r.type='conflicts_with' RETURN a.id, b.id",
	); cerr == nil {
		if cres, rerr := conn.Execute(cstmt, nil); rerr == nil {
			for cres.HasNext() {
				row, e := cres.Next()
				if e != nil {
					continue
				}
				vals, e := row.GetAsSlice()
				if e != nil || len(vals) < 2 {
					continue
				}
				a, b := nullStr(vals[0]), nullStr(vals[1])
				conflictAdj[a] = append(conflictAdj[a], b)
				conflictAdj[b] = append(conflictAdj[b], a)
			}
			cres.Close()
		}
		cstmt.Close()
	}
	brainMu.RUnlock()

	for _, rec := range recs {
		p := &leafProvenance{Rec: rec}
		p.Evidence = contract.BuildEvidence(rec.Source, rec.Loc, rec.SourceRev, rec.ObservedAt, rec.Type)
		p.ConflictsWith = sortedUnique(conflictAdj[rec.ID])
		p.Status = contract.EvaluateStatus(rec.Root, rec.Confidence, rec.Source,
			rec.ValidFrom, rec.ValidTo, day, p.ConflictsWith)
		if rec.ExternalID != "" {
			key := pair{rec.Source, rec.ExternalID}
			rows := versions[key]
			sort.Slice(rows, func(i, j int) bool {
				if rows[i].obs != rows[j].obs {
					return rows[i].obs < rows[j].obs
				}
				return rows[i].id < rows[j].id
			})
			for _, r := range rows {
				if r.id == rec.ID {
					continue
				}
				if r.obs < rec.ObservedAt || (r.obs == rec.ObservedAt && r.id < rec.ID) {
					p.Supersedes = append(p.Supersedes, r.id)
				} else if r.obs > rec.ObservedAt || (r.obs == rec.ObservedAt && r.id > rec.ID) {
					p.SupersededBy = append(p.SupersededBy, r.id)
				}
			}
			p.Supersedes = sortedUnique(p.Supersedes)
			p.SupersededBy = sortedUnique(p.SupersededBy)
		}
		out[rec.ID] = p
	}
	return out, gv, nil
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// lookupLeafProvenance returns one leaf record + provenance and graph version.
func lookupLeafProvenance(id, asOf string) (*leafProvenance, string, error) {
	m, gv, err := loadProvenance([]string{id}, asOf)
	if err != nil {
		return nil, gv, err
	}
	p, ok := m[id]
	if !ok {
		return nil, gv, fmt.Errorf("no leaf %s", id)
	}
	return p, gv, nil
}

// applyProvenanceToHits copies derived provenance onto search hits; missing
// hits (race/deleted) keep their existing fields. Error is non-fatal for
// search callers? Callers decide.
func applyProvenanceToHits(hits []Hit, asOf string) (string, error) {
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.ID)
	}
	prov, gv, err := loadProvenance(ids, asOf)
	if err != nil {
		return gv, err
	}
	for i := range hits {
		p := prov[hits[i].ID]
		if p == nil {
			continue
		}
		h := &hits[i]
		rec := p.Rec
		h.Source = rec.Source
		h.ExternalID = rec.ExternalID
		h.SourceRev = rec.SourceRev
		h.Loc = rec.Loc
		h.How = rec.How
		h.ObservedAt = rec.ObservedAt
		h.ValidFrom = rec.ValidFrom
		h.ValidTo = rec.ValidTo
		h.Evidence = p.Evidence
		h.Status = p.Status
		h.ConflictsWith = p.ConflictsWith
		h.Supersedes = p.Supersedes
		h.SupersededBy = p.SupersededBy
		h.GraphVersion = gv
	}
	return gv, nil
}

func batchItemFromProvenance(id string, p *leafProvenance, includeEvidence bool) contract.BatchItem {
	if p == nil {
		return contract.BatchItem{ID: id, Found: false, Status: contract.StatusMissing}
	}
	rec := p.Rec
	it := contract.BatchItem{
		ID: rec.ID, Found: true, Status: p.Status,
		Root: rec.Root, Confidence: rec.Confidence, Source: rec.Source, Type: rec.Type,
		ExternalID: rec.ExternalID, SourceRev: rec.SourceRev, Loc: rec.Loc, How: rec.How,
		ObservedAt: rec.ObservedAt, ValidFrom: rec.ValidFrom, ValidTo: rec.ValidTo,
		ConflictsWith: p.ConflictsWith, Supersedes: p.Supersedes, SupersededBy: p.SupersededBy,
	}
	if includeEvidence {
		it.Evidence = p.Evidence
	}
	return it
}
