//go:build cgo && system_ladybug

package brain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eSlider/2dph/internal/contract"
)

func TestProvenanceSearchGetEvidenceResolve(t *testing.T) {
	dir := t.TempDir()
	dbpath := filepath.Join(dir, "kb.lbug")
	wdb, wconn, err := OpenWritable(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	if err := InitSchema(wconn); err != nil {
		t.Fatal(err)
	}
	ids, err := AddLeafs(wconn, []LeafInput{
		{
			Text: "alpha fact version one", Source: "docker ps x compose.yaml",
			ExternalID: "fact-1", Root: "facts", Confidence: "confirmed", Type: "fact",
			SourceRev: "rev1", Loc: "compose.yaml", How: "facts/extract",
			ObservedAt: "2026-08-01T00:00:00Z", ValidFrom: "2026-01-01", ValidTo: "2099-12-31",
		},
		{
			Text: "alpha fact version two", Source: "docker ps x compose.yaml",
			ExternalID: "fact-1", Root: "facts", Confidence: "confirmed", Type: "fact",
			SourceRev: "rev2", Loc: "compose.yaml", How: "facts/extract",
			ObservedAt: "2026-08-02T00:00:00Z", ValidFrom: "2026-01-01", ValidTo: "2099-12-31",
		},
		{
			Text: "beta mail note", Source: "mail", ExternalID: "msg-1",
			Root: "info", Confidence: "confirmed", Type: "mail",
			SourceRev: "r1", Loc: "mail/msg-1", How: "mail/import",
			ObservedAt: "2026-08-03T00:00:00Z",
		},
		{
			Text: "gamma stale note", Source: "docs", ExternalID: "doc-1",
			Root: "info", Confidence: "confirmed", Type: "reference",
			Loc: "docs/x.md", How: "kb/index", ObservedAt: "2026-08-04T00:00:00Z",
			ValidFrom: "2019-01-01", ValidTo: "2020-01-01",
		},
		{
			Text: "delta conflict one", Source: "a x b", ExternalID: "c-1",
			Root: "facts", Confidence: "confirmed", Type: "fact", How: "facts/extract",
			ObservedAt: "2026-08-05T00:00:00Z",
		},
		{
			Text: "delta conflict two", Source: "c x d", ExternalID: "c-2",
			Root: "facts", Confidence: "confirmed", Type: "fact", How: "facts/extract",
			ObservedAt: "2026-08-05T00:00:00Z",
		},
		{
			Text: "epsilon unresolved hypothesis", Source: "a x b", ExternalID: "h-1",
			Root: "facts", Confidence: "hypothesis", Type: "fact", How: "facts/extract",
			ObservedAt: "2026-08-06T00:00:00Z",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 7 {
		t.Fatalf("ids=%v", ids)
	}
	oldID, newID, mailID, expiredID, confA, confB, hypID := ids[0], ids[1], ids[2], ids[3], ids[4], ids[5], ids[6]
	if err := execParams(wconn,
		"MATCH (a:Leaf {id:$a}), (b:Leaf {id:$b}) MERGE (a)-[r:SYNAPTIC]->(b) SET r.type=$t",
		map[string]any{"a": confA, "b": confB, "t": "conflicts_with"}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureIndexes(wconn); err != nil {
		t.Fatal(err)
	}
	wconn.Close()
	wdb.Close()

	openFixtureRead(t, dbpath)
	prevEmbed := embedQueryFn
	embedQueryFn = func(string) ([]float64, error) { return make([]float64, EmbedDim), nil }
	t.Cleanup(func() { embedQueryFn = prevEmbed })

	h := HTTP{}
	ctx := context.Background()

	getMarkup := func(id string, body bool) contract.GetResponse {
		t.Helper()
		raw, err := h.Get(ctx, id, body)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		g, err := contract.ValidateGetResponse(raw)
		if err != nil {
			t.Fatalf("Get(%s) contract: %v (%s)", id, err, raw)
		}
		return g
	}

	old := getMarkup(oldID, false)
	if old.ObservedAt != "2026-08-01T00:00:00Z" || old.ValidFrom != "2026-01-01" || old.ValidTo != "2099-12-31" ||
		old.SourceRev != "rev1" || old.Loc != "compose.yaml" || old.How != "facts/extract" ||
		old.ExternalID != "fact-1" || old.Status != contract.StatusConfirmed {
		t.Fatalf("old provenance = %+v", old)
	}
	if len(old.Evidence) != 2 || old.Evidence[0].Source != "docker ps" || old.Evidence[1].Source != "compose.yaml" {
		t.Fatalf("old evidence = %+v", old.Evidence)
	}
	if len(old.SupersededBy) != 1 || old.SupersededBy[0] != newID || len(old.Supersedes) != 0 {
		t.Fatalf("old chain: supersedes=%v superseded_by=%v", old.Supersedes, old.SupersededBy)
	}
	if old.GraphVersion == "" || old.SchemaVersion != contract.ReadSchemaVersion {
		t.Fatalf("old versions: gv=%q sv=%q", old.GraphVersion, old.SchemaVersion)
	}
	if old.CreatedAt == "" || old.UpdatedAt == "" {
		t.Fatalf("created/updated missing: %+v", old)
	}

	newLeaf := getMarkup(newID, true)
	if newLeaf.Text != "alpha fact version two" {
		t.Fatalf("new text = %q", newLeaf.Text)
	}
	if len(newLeaf.Supersedes) != 1 || newLeaf.Supersedes[0] != oldID || len(newLeaf.SupersededBy) != 0 {
		t.Fatalf("new chain: supersedes=%v superseded_by=%v", newLeaf.Supersedes, newLeaf.SupersededBy)
	}

	mail := getMarkup(mailID, false)
	if mail.Status != contract.StatusUnconfirmed || len(mail.Evidence) != 1 || mail.Evidence[0].Source != "mail" {
		t.Fatalf("mail provenance = %+v", mail)
	}
	if got := getMarkup(expiredID, false).Status; got != contract.StatusExpired {
		t.Fatalf("expired status = %q", got)
	}
	ca := getMarkup(confA, false)
	if ca.Status != contract.StatusConflict || len(ca.ConflictsWith) != 1 || ca.ConflictsWith[0] != confB {
		t.Fatalf("conflict A = %+v", ca)
	}
	if cb := getMarkup(confB, false); len(cb.ConflictsWith) != 1 || cb.ConflictsWith[0] != confA {
		t.Fatalf("conflict B = %+v", cb)
	}
	if got := getMarkup(hypID, false).Status; got != contract.StatusConflict {
		t.Fatalf("hypothesis facts status = %q", got)
	}

	// Search carries provenance + graph_version top-level and per hit.
	sraw, err := h.Search(ctx, "alpha", 10, "", "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := contract.ValidateSearchResponse(sraw)
	if err != nil {
		t.Fatalf("search contract: %v (%s)", err, sraw)
	}
	if sr.GraphVersion == "" || sr.SchemaVersion != contract.ReadSchemaVersion || len(sr.Results) == 0 {
		t.Fatalf("search response = %+v", sr)
	}
	foundProv := false
	for _, hit := range sr.Results {
		if hit.ID == oldID || hit.ID == newID {
			foundProv = true
			if hit.ObservedAt == "" || hit.ExternalID != "fact-1" || hit.Status != contract.StatusConfirmed ||
				len(hit.Evidence) != 2 || hit.GraphVersion != sr.GraphVersion {
				t.Fatalf("search hit provenance = %+v", hit)
			}
		}
	}
	if !foundProv {
		t.Fatalf("search did not return fact hits: %+v", sr.Results)
	}

	// Batch evidence: found + explicit missing, preserving order.
	eraw, err := h.Evidence(ctx, []string{oldID, "missing-id", mailID}, "2099-01-01")
	if err != nil {
		t.Fatal(err)
	}
	er, err := contract.ValidateEvidenceResponse(eraw)
	if err != nil {
		t.Fatalf("evidence contract: %v (%s)", err, eraw)
	}
	if er.GraphVersion == "" || er.Count != 3 || len(er.Results) != 3 {
		t.Fatalf("evidence response = %+v", er)
	}
	if !er.Results[0].Found || er.Results[0].Status != contract.StatusConfirmed || len(er.Results[0].Evidence) != 2 {
		t.Fatalf("evidence[0] = %+v", er.Results[0])
	}
	if er.Results[1].Found || er.Results[1].Status != contract.StatusMissing {
		t.Fatalf("evidence[1] = %+v", er.Results[1])
	}
	if er.Results[2].Source != "mail" || len(er.Results[2].Evidence) != 1 {
		t.Fatalf("evidence[2] = %+v", er.Results[2])
	}

	// Resolve by ids: explicit missing; evidence included.
	rraw, err := h.Resolve(ctx, []byte(`{"ids":["`+oldID+`","missing-id"],"as_of":"2099-01-01"}`))
	if err != nil {
		t.Fatal(err)
	}
	rr, err := contract.ValidateResolveResponse(rraw)
	if err != nil {
		t.Fatalf("resolve contract: %v (%s)", err, rraw)
	}
	if rr.GraphVersion == "" || rr.Count != 2 || rr.Status == "" {
		t.Fatalf("resolve response = %+v", rr)
	}
	if !rr.Results[0].Found || rr.Results[0].Status != contract.StatusConfirmed || len(rr.Results[0].Evidence) != 2 {
		t.Fatalf("resolve[0] = %+v", rr.Results[0])
	}
	if rr.Results[1].Status != contract.StatusMissing {
		t.Fatalf("resolve[1] = %+v", rr.Results[1])
	}

	// Resolve claims via FTS; include_evidence=false omits evidence arrays.
	craw, err := h.Resolve(ctx, []byte(`{"claims":["beta mail note"],"root":"info"}`))
	if err != nil {
		t.Fatal(err)
	}
	cr, err := contract.ValidateResolveResponse(craw)
	if err != nil {
		t.Fatalf("resolve claims contract: %v (%s)", err, craw)
	}
	if len(cr.Claims) != 1 || !cr.Claims[0].Found || len(cr.Claims[0].Evidence) == 0 {
		t.Fatalf("claim result = %+v", cr.Claims)
	}
	// explicit conflict status via ids
	xraw, err := h.Resolve(ctx, []byte(`{"ids":["`+confA+`"],"include_evidence":false}`))
	if err != nil {
		t.Fatal(err)
	}
	xr, err := contract.ValidateResolveResponse(xraw)
	if err != nil {
		t.Fatalf("resolve conflict contract: %v", err)
	}
	if xr.Status != contract.StatusConflict || len(xr.Conflicts) != 1 || xr.Conflicts[0] != confB {
		t.Fatalf("resolve conflict = %+v", xr)
	}
	if len(xr.Results[0].Evidence) != 0 {
		t.Fatalf("include_evidence=false still has evidence: %+v", xr.Results[0].Evidence)
	}

	// Invalid resolve request -> validation error (HTTP layer maps to 400).
	if _, err := h.Resolve(ctx, []byte(`{"ids":[]}`)); err == nil || !contract.IsInvalid(err) {
		t.Fatalf("invalid resolve err = %v", err)
	}

	// Stats carries graph_version/schema_version/index_at; stable per state.
	sraw2, err := h.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st, err := contract.ValidateStatsResponse(sraw2)
	if err != nil {
		t.Fatalf("stats contract: %v (%s)", err, sraw2)
	}
	if st.GraphVersion == "" || st.SchemaVersion != contract.ReadSchemaVersion {
		t.Fatalf("stats versions = %+v", st)
	}
	if st.GraphVersion != old.GraphVersion {
		t.Fatalf("graph_version unstable across endpoints: %q vs %q", st.GraphVersion, old.GraphVersion)
	}
	var sm map[string]any
	_ = json.Unmarshal(sraw2, &sm)
	if _, ok := sm["index_at"]; !ok {
		t.Fatalf("stats missing index_at: %s", sraw2)
	}
	if !strings.Contains(string(sraw2), "graph_version") {
		t.Fatalf("stats json missing graph_version")
	}
}

func TestMainGetJSONMatchesContract(t *testing.T) {
	dir := t.TempDir()
	dbpath := filepath.Join(dir, "kb.lbug")
	wdb, wconn, err := OpenWritable(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	if err := InitSchema(wconn); err != nil {
		t.Fatal(err)
	}
	ids, err := AddLeafs(wconn, []LeafInput{{
		Text: "cli get json fact", Source: "src-a x src-b",
		ExternalID: "cli-1", Root: "facts", Confidence: "confirmed", Type: "fact",
		ObservedAt: "2026-08-01T00:00:00Z",
	}})
	if err != nil {
		t.Fatal(err)
	}
	wconn.Close()
	wdb.Close()

	prev := dbPathFn
	dbPathFn = func() string { return dbpath }
	t.Cleanup(func() { dbPathFn = prev })

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := MainGet([]string{"--json", "--body", ids[0]})
	w.Close()
	os.Stdout = old
	if code != 0 {
		t.Fatalf("MainGet code=%d", code)
	}
	raw := make([]byte, 0, 1024)
	buf := make([]byte, 1024)
	for {
		n, rerr := r.Read(buf)
		raw = append(raw, buf[:n]...)
		if rerr != nil {
			break
		}
	}
	r.Close()
	got, err := contract.ValidateGetResponse(raw)
	if err != nil {
		t.Fatalf("CLI get --json contract: %v (%s)", err, raw)
	}
	if got.Status != contract.StatusConfirmed || len(got.Evidence) != 2 || got.Evidence[0].Source != "src-a" {
		t.Fatalf("CLI get --json provenance = %+v", got)
	}
}
