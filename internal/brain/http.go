//go:build cgo && system_ladybug

package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/eSlider/2dph/internal/brain/rank"
	"github.com/eSlider/2dph/internal/contract"
)

// ingestMu serializes /ingest writes: the serve process holds kb.lbug open
// for its lifetime, and Ladybug dies silently if the same file is opened a
// second time inside one process. The read handle is released for the write
// window and reopened afterwards (see ingestWriteLocked).
var ingestMu sync.Mutex

// Ready opens the Ladybug file for the life of the serve process.
func Ready() error {
	return openBrain()
}

// HTTP is the in-process API used by bin/brain/serve.go.
type HTTP struct{}

func (HTTP) Search(ctx context.Context, query string, limit int, asOf, root, sort string, noWeb bool) ([]byte, error) {
	sortDate, sortDesc := false, false
	if sort != "" {
		if sort == "date" || sort == "date:asc" {
			sortDate = true
		} else if sort == "date:desc" {
			sortDate, sortDesc = true, true
		}
	}
	hits, err := searchHits(query, root, "", limit, asOf, sortDate, sortDesc)
	if err != nil {
		return nil, err
	}
	gv, err := applyProvenanceToHits(hits, asOf)
	if err != nil {
		return nil, err
	}
	for i := range hits {
		if hits[i].Text != "" {
			runes := []rune(hits[i].Text)
			if len(runes) > 280 {
				runes = runes[:280]
			}
			hits[i].Snippet = string(runes)
		}
	}
	webOut := rank.Deduce(hits, query, root, noWeb, func(q string) rank.SecondSource {
		return lookupWeb(ctx, q)
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(toJSONOut(hits, query, root, asOf, webOut, gv)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (HTTP) Get(_ context.Context, id string, body bool) ([]byte, error) {
	p, gv, err := lookupLeafProvenance(id, "")
	if err != nil {
		return nil, err
	}
	rec := p.Rec
	out := contract.GetResponse{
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
		out.Text = rec.Text
	} else {
		runes := []rune(rec.Text)
		if len(runes) > 280 {
			runes = runes[:280]
		}
		out.Snippet = string(runes)
	}
	return json.Marshal(out)
}

func (HTTP) Stats(context.Context) ([]byte, error) {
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
	return json.Marshal(map[string]any{
		"total": total, "by_root": byRoot, "db": dbPath(), "ann": annStatsJSON(),
		"index_at": fresh.IndexAt, "import_at": fresh.ImportAt, "kb_mtime": fresh.KBMtime,
		"pack_mtime": fresh.PackMtime, "stale": fresh.Stale, "stale_after": fresh.StaleAfter,
		"last_error":       fresh.LastError,
		"contract_version": contract.ReadContractVersion,
		"schema_version":   contract.ReadSchemaVersion,
		"graph_version":    ComputeGraphVersion(dbPath()),
	})
}

// Evidence returns provenance/status/evidence for a batch of ids in request
// order. Missing ids get found=false/status=missing, never an HTTP 500.
func (HTTP) Evidence(_ context.Context, ids []string, asOf string) ([]byte, error) {
	if len(ids) == 0 {
		return nil, contract.Invalidf("evidence: ids required")
	}
	if len(ids) > contract.MaxBatchIDs {
		return nil, contract.Invalidf("evidence: ids limit %d exceeded (%d)", contract.MaxBatchIDs, len(ids))
	}
	if !contract.ValidDay(asOf) {
		return nil, contract.Invalidf("evidence: as_of %q is not YYYY-MM-DD", asOf)
	}
	prov, gv, err := loadProvenance(ids, asOf)
	if err != nil {
		return nil, err
	}
	res := make([]contract.BatchItem, 0, len(ids))
	for _, id := range ids {
		res = append(res, batchItemFromProvenance(id, prov[id], true))
	}
	return json.Marshal(contract.EvidenceResponse{
		ContractVersion: contract.ReadContractVersion,
		SchemaVersion:   contract.ReadSchemaVersion,
		GraphVersion:    gv,
		Count:           len(res),
		Results:         res,
	})
}

// Resolve executes POST /resolve for ids and/or claims with explicit
// statuses (missing/expired/conflict), deterministic aggregate verdict,
// citations/evidence when include_evidence != false.
func (HTTP) Resolve(_ context.Context, body []byte) ([]byte, error) {
	req, err := contract.ValidateResolveRequest(body)
	if err != nil {
		return nil, err
	}
	if !brainOpen() {
		return nil, fmt.Errorf("brain not open")
	}
	includeEvidence := true
	if req.IncludeEvidence != nil {
		includeEvidence = *req.IncludeEvidence
	}
	prov, gv, err := loadProvenance(req.IDs, req.AsOf)
	if err != nil {
		return nil, err
	}
	results := make([]contract.BatchItem, 0, len(req.IDs))
	for _, id := range req.IDs {
		results = append(results, batchItemFromProvenance(id, prov[id], includeEvidence))
	}
	claims := make([]contract.ResolveClaim, 0, len(req.Claims))
	for _, claim := range req.Claims {
		rc, err := resolveClaim(claim, req.Root, req.AsOf, includeEvidence)
		if err != nil {
			return nil, err
		}
		claims = append(claims, rc)
	}
	statuses := make([]string, 0, len(results)+len(claims))
	conflictSet := map[string]struct{}{}
	for _, it := range results {
		statuses = append(statuses, it.Status)
		for _, id := range it.ConflictsWith {
			conflictSet[id] = struct{}{}
		}
	}
	for _, c := range claims {
		statuses = append(statuses, c.Status)
		for _, id := range c.Conflicts {
			conflictSet[id] = struct{}{}
		}
	}
	conflicts := make([]string, 0, len(conflictSet))
	for id := range conflictSet {
		conflicts = append(conflicts, id)
	}
	sort.Strings(conflicts)
	return json.Marshal(contract.ResolveResponse{
		ContractVersion: contract.ReadContractVersion,
		SchemaVersion:   contract.ReadSchemaVersion,
		GraphVersion:    gv,
		AsOf:            req.AsOf,
		Root:            req.Root,
		Status:          aggregateStatus(statuses),
		Count:           len(results) + len(claims),
		Results:         results,
		Claims:          claims,
		Conflicts:       conflicts,
	})
}

func resolveClaim(claim, root, asOf string, includeEvidence bool) (contract.ResolveClaim, error) {
	out := contract.ResolveClaim{Claim: claim, Status: contract.StatusMissing}
	hits, err := queryFTS(claim, 10, rank.Filter{Root: root})
	if err != nil {
		return out, nil // unparsable/unmatched claim → explicit missing, not 500
	}
	hits, _ = rank.GateFacts(claim, hits, nil, relevanceGate())
	matched := make([]string, 0, 5)
	seen := map[string]bool{}
	for _, h := range hits {
		if root != "" && h.Root != root {
			continue
		}
		if seen[h.ID] {
			continue
		}
		seen[h.ID] = true
		matched = append(matched, h.ID)
		if len(matched) >= 5 {
			break
		}
	}
	if len(matched) == 0 {
		return out, nil
	}
	prov, _, err := loadProvenance(matched, asOf)
	if err != nil {
		return out, err
	}
	statuses := make([]string, 0, len(matched))
	for _, id := range matched {
		p := prov[id]
		it := batchItemFromProvenance(id, p, includeEvidence)
		if p != nil {
			it.Claim = ""
		}
		out.Evidence = append(out.Evidence, it)
		statuses = append(statuses, it.Status)
		for _, cid := range it.ConflictsWith {
			out.Conflicts = append(out.Conflicts, cid)
		}
	}
	out.Conflicts = sortedUnique(out.Conflicts)
	out.Found = len(out.Evidence) > 0
	out.Status = aggregateStatus(statuses)
	return out, nil
}

// aggregateStatus folds per-item statuses deterministically:
// conflict > confirmed (only if every found item is confirmed) > expired
// (only if every found item is expired) > missing (nothing found) >
// unconfirmed.
func aggregateStatus(statuses []string) string {
	if len(statuses) == 0 {
		return contract.StatusMissing
	}
	anyFound := false
	allConfirmed := true
	allExpired := true
	anyConflict := false
	anyUnconfirmed := false
	for _, s := range statuses {
		switch s {
		case contract.StatusConflict:
			anyConflict = true
			anyFound = true
			allConfirmed = false
			allExpired = false
		case contract.StatusConfirmed:
			anyFound = true
			allExpired = false
		case contract.StatusExpired:
			anyFound = true
			allConfirmed = false
		case contract.StatusMissing:
			allConfirmed = false
			allExpired = false
		default:
			anyFound = true
			anyUnconfirmed = true
			allConfirmed = false
			allExpired = false
		}
	}
	if anyConflict {
		return contract.StatusConflict
	}
	if anyFound && allConfirmed {
		return contract.StatusConfirmed
	}
	if anyFound && allExpired {
		return contract.StatusExpired
	}
	if !anyFound {
		return contract.StatusMissing
	}
	if anyUnconfirmed || !allConfirmed {
		return contract.StatusUnconfirmed
	}
	return contract.StatusUnconfirmed
}

func (HTTP) Audit(context.Context) ([]byte, error) {
	brainMu.RLock()
	defer brainMu.RUnlock()
	if conn == nil {
		return nil, fmt.Errorf("brain not open")
	}
	res, err := conn.Query("MATCH (l:Leaf) RETURN l.root, l.confidence, count(*)")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var rows []map[string]any
	for res.HasNext() {
		row, err := res.Next()
		if err != nil {
			return nil, err
		}
		vals, err := row.GetAsSlice()
		if err != nil || len(vals) < 3 {
			continue
		}
		rows = append(rows, map[string]any{
			"root":       fmt.Sprint(vals[0]),
			"confidence": fmt.Sprint(vals[1]),
			"count":      asInt(vals[2]),
		})
	}
	return json.Marshal(map[string]any{
		"status": "ok", "by_confidence": rows,
		"contract_version": contract.ReadContractVersion,
	})
}

// embedIngestLeafs fills missing embeddings for /ingest leafs. Package-level
// var so tests can run the full Ingest path offline, without the HF model.
var embedIngestLeafs = embedIngestLeafsWithModel

func embedIngestLeafsWithModel(leafs []LeafInput) error {
	model, err := getEmbedModel()
	if err != nil {
		return fmt.Errorf("model: %w", err)
	}
	// Shared process-living model: never Close it here (Close frees only the
	// tokenizer and would break concurrent requests while leaking nothing).
	return embedLeafs(model, leafs)
}

func (HTTP) Ingest(ctx context.Context, body []byte) ([]byte, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return json.Marshal(map[string]any{
			"mode":    "add",
			"command": "bin/brain/add.go",
			"rebuild": "bin/brain/index.go --rebuild",
		})
	}
	leafs, err := parseIngestLeafs(body)
	if err != nil {
		return nil, err
	}
	if err := embedIngestLeafs(leafs); err != nil {
		return nil, err
	}
	ingestMu.Lock()
	defer ingestMu.Unlock()
	// Writers must own the swap: block all readers for the close → write →
	// reopen window so a handler never runs a statement against a connection
	// that Ingest just closed.
	brainMu.Lock()
	defer brainMu.Unlock()
	dbpath := dbPath()
	ids, err := ingestWriteLocked(dbpath, leafs)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"mode": "add", "ids": ids, "db": dbpath})
}

// ingestWriteLocked closes the serve read handle BEFORE opening kb.lbug
// writable — Ladybug dies silently in-process when the same file is opened
// twice — writes leafs through the private writable handle, then reopens the
// serve read connection so /search, /get and /stats see the new leafs without
// a restart. The reopen runs on every exit path — including
// InitSchema/AddLeafs/EnsureIndexes errors — so the process never lands in a
// "brain not open" state for its lifetime (Ladybug WAL snapshots the read
// connection at its first query). Caller holds brainMu.Lock.
func ingestWriteLocked(dbpath string, leafs []LeafInput) ([]string, error) {
	closeBrainLocked() // release the read handle: same-file double-open kills lbug
	wdb, wconn, err := OpenWritable(dbpath)
	if err != nil {
		_ = refreshBrainLocked() // restore serving before reporting the error
		return nil, err
	}
	closed := false
	closeW := func() {
		if !closed {
			closed = true
			if wconn != nil {
				wconn.Close()
			}
			if wdb != nil {
				wdb.Close()
			}
		}
	}
	restore := func() {
		closeW()
		_ = refreshBrainLocked()
	}
	defer restore()
	if err := InitSchema(wconn); err != nil {
		return nil, err
	}
	ids, err := AddLeafs(wconn, leafs)
	if err != nil {
		return nil, err
	}
	if err := EnsureIndexes(wconn); err != nil {
		return nil, err
	}
	// Ladybug only exposes the write to fresh readers once the writable
	// connection closes; the deferred restore() closes it and reopens the
	// serve read connection.
	return ids, nil
}

// refreshBrain reopens the long-lived serve read connection so data written
// by Ingest's own connection becomes visible (Ladybug WAL snapshots the read
// connection at its first query; without a reopen ingested facts stay hidden
// from /search, /get and /stats until the process restarts).
func refreshBrain() error {
	brainMu.Lock()
	defer brainMu.Unlock()
	return refreshBrainLocked()
}

// refreshBrainLocked assumes brainMu is held write-locked.
func refreshBrainLocked() error {
	closeBrainLocked()
	return openWithSandboxLocked(brainCfg().Eps)
}

func parseIngestLeafs(raw []byte) ([]LeafInput, error) {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, contract.Invalidf("ingest: invalid json: %v", err)
	}
	var objs []map[string]any
	switch t := payload.(type) {
	case []any:
		for _, x := range t {
			m, ok := x.(map[string]any)
			if !ok {
				return nil, contract.Invalidf("ingest: list items must be objects")
			}
			objs = append(objs, m)
		}
	case map[string]any:
		if leafs, ok := t["leafs"].([]any); ok {
			for _, x := range leafs {
				m, ok := x.(map[string]any)
				if !ok {
					return nil, contract.Invalidf("ingest: leafs items must be objects")
				}
				objs = append(objs, m)
			}
		} else {
			objs = []map[string]any{t}
		}
	default:
		return nil, contract.Invalidf("ingest: json must be object, list, or {leafs:[...]}")
	}
	out := make([]LeafInput, 0, len(objs))
	for i, m := range objs {
		typ := ingestField(m, "type")
		if typ == "" {
			typ = ingestField(m, "type_")
		}
		leaf := contract.Leaf{
			Source: ingestField(m, "source"), ExternalID: ingestField(m, "external_id"),
			Kind: typ, Text: ingestField(m, "text"),
			Root: ingestField(m, "root"), Confidence: ingestField(m, "confidence"),
			SourceRev: ingestField(m, "source_rev"), How: ingestField(m, "how"),
			Loc: ingestField(m, "loc"), ValidFrom: ingestField(m, "valid_from"),
			ValidTo: ingestField(m, "valid_to"), ObservedAt: ingestField(m, "observed_at"),
		}.Normalize()
		check := leaf
		if check.ExternalID == "" {
			// Legacy /ingest clients (cron/mailsync) predate external_id; keep
			// it empty to preserve ContentHash/id, validate everything else.
			check.ExternalID = check.ContentHash()
		}
		if err := check.Validate(); err != nil {
			return nil, contract.Invalidf("leaf %d: %v", i, err)
		}
		out = append(out, LeafInput{
			Text: leaf.Text, Source: leaf.Source, Root: leaf.Root,
			Confidence: leaf.Confidence, SourceRev: leaf.SourceRev,
			How: leaf.How, Loc: leaf.Loc, Type: leaf.Kind,
			ValidFrom: leaf.ValidFrom, ValidTo: leaf.ValidTo,
			ExternalID: leaf.ExternalID, ObservedAt: leaf.ObservedAt,
		})
	}
	return out, nil
}

func ingestField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s := fmt.Sprint(v)
	if s == "<nil>" {
		return ""
	}
	return s
}

func asInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}
