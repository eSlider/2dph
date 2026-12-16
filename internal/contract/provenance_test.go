package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

const fixtureSearch11 = `{
  "contract_version": "1.1",
  "schema_version": "1.1",
  "graph_version": "abc123",
  "query": "matrix",
  "root_filter": "",
  "count": 1,
  "results": [{
    "id": "leaf-1", "text": "two source fact", "root": "facts", "confidence": "confirmed",
    "score": 1.0, "source": "docker ps x compose.yaml", "external_id": "f1",
    "source_rev": "working-tree", "loc": "compose.yaml", "how": "facts/extract",
    "observed_at": "2026-08-31T09:15:00Z", "valid_from": "2026-01-01", "valid_to": "2026-12-31",
    "evidence": [
      {"source": "docker ps", "loc": "compose.yaml", "source_rev": "working-tree", "observed_at": "2026-08-31T09:15:00Z", "kind": "fact"},
      {"source": "compose.yaml", "loc": "compose.yaml", "source_rev": "working-tree", "observed_at": "2026-08-31T09:15:00Z", "kind": "fact"}
    ],
    "status": "confirmed", "conflicts_with": ["c1"], "supersedes": ["old1"], "superseded_by": ["new1"],
    "graph_version": "abc123"
  }]
}`

const fixtureGet11 = `{
  "contract_version": "1.1", "schema_version": "1.1", "graph_version": "abc123",
  "id": "leaf-1", "root": "facts", "confidence": "confirmed",
  "source": "docker ps x compose.yaml", "type": "fact", "external_id": "f1",
  "source_rev": "working-tree", "loc": "compose.yaml", "how": "facts/extract",
  "observed_at": "2026-08-31T09:15:00Z", "valid_from": "2026-01-01", "valid_to": "2026-12-31",
  "evidence": [{"source": "docker ps", "observed_at": "2026-08-31T09:15:00Z", "kind": "fact"}],
  "status": "confirmed", "conflicts_with": [], "supersedes": [], "superseded_by": [],
  "text": "full body"
}`

func TestValidateNewProvenanceFields(t *testing.T) {
	sr, err := ValidateSearchResponse([]byte(fixtureSearch11))
	if err != nil {
		t.Fatalf("search 1.1 rejected: %v", err)
	}
	h := sr.Results[0]
	if h.Source != "docker ps x compose.yaml" || h.ExternalID != "f1" || h.Status != "confirmed" {
		t.Fatalf("provenance not parsed: %+v", h)
	}
	if len(h.Evidence) != 2 || h.Evidence[0].Source != "docker ps" {
		t.Fatalf("evidence: %+v", h.Evidence)
	}
	if len(h.Supersedes) != 1 || len(h.SupersededBy) != 1 || len(h.ConflictsWith) != 1 {
		t.Fatalf("relations: %+v", h)
	}
	if sr.GraphVersion != "abc123" || sr.SchemaVersion != "1.1" {
		t.Fatalf("versions: %+v", sr)
	}
	gr, err := ValidateGetResponse([]byte(fixtureGet11))
	if err != nil {
		t.Fatalf("get 1.1 rejected: %v", err)
	}
	if gr.ObservedAt == "" || gr.ValidFrom == "" || gr.SourceRev == "" || gr.Loc == "" || gr.How == "" {
		t.Fatalf("get provenance missing: %+v", gr)
	}
}

func TestValidateProvenanceRejectsBadFields(t *testing.T) {
	cases := []struct {
		name string
		edit func(*map[string]any)
		want string
	}{
		{"bad status", func(m *map[string]any) {
			(*m)["results"].([]any)[0].(map[string]any)["status"] = "maybe"
		}, "status"},
		{"evidence missing source", func(m *map[string]any) {
			delete((*m)["results"].([]any)[0].(map[string]any)["evidence"].([]any)[0].(map[string]any), "source")
		}, "evidence[0].source"},
		{"bad observed_at", func(m *map[string]any) {
			(*m)["results"].([]any)[0].(map[string]any)["observed_at"] = "yesterday"
		}, "observed_at"},
		{"empty supersedes id", func(m *map[string]any) {
			(*m)["results"].([]any)[0].(map[string]any)["supersedes"] = []any{""}
		}, "supersedes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(fixtureSearch11), &m); err != nil {
				t.Fatal(err)
			}
			tc.edit(&m)
			body, _ := json.Marshal(m)
			_, err := ValidateSearchResponse(body)
			mustErr(t, err, tc.want)
		})
	}
}

func TestIndependentSourcesAndBuildEvidence(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"docker ps x compose.yaml", 2},
		{"a x a", 1},
		{"a x b x c", 3},
		{"mail", 1},
		{"", 0},
	}
	for _, c := range cases {
		if got := len(IndependentSources(c.in)); got != c.want {
			t.Errorf("IndependentSources(%q) = %d, want %d", c.in, got, c.want)
		}
	}
	ev := BuildEvidence("a x b", "loc", "rev", "2026-08-31T09:15:00Z", "fact")
	if len(ev) != 2 || ev[0].Source != "a" || ev[1].Source != "b" || ev[0].Kind != "fact" {
		t.Fatalf("evidence = %+v", ev)
	}
}

func TestEvaluateStatusRules(t *testing.T) {
	cases := []struct {
		name                             string
		root, conf, source, vf, vt, asOf string
		conflicts                        []string
		want                             string
	}{
		{"two source facts confirmed", "facts", "confirmed", "a x b", "", "", "2026-06-01", nil, StatusConfirmed},
		{"legacy empty confidence facts two source", "facts", "", "a x b", "", "", "2026-06-01", nil, StatusConfirmed},
		{"single source facts unconfirmed", "facts", "confirmed", "a", "", "", "2026-06-01", nil, StatusUnconfirmed},
		{"info single source unconfirmed", "info", "confirmed", "mail", "", "", "2026-06-01", nil, StatusUnconfirmed},
		{"duplicate source not independent", "facts", "confirmed", "a x a", "", "", "2026-06-01", nil, StatusUnconfirmed},
		{"explicit conflict wins", "facts", "confirmed", "a x b", "", "", "2026-06-01", []string{"x"}, StatusConflict},
		{"facts hypothesis conflict", "facts", "hypothesis", "a x b", "", "", "2026-06-01", nil, StatusConflict},
		{"info hypothesis unconfirmed", "info", "hypothesis", "a x b", "", "", "2026-06-01", nil, StatusUnconfirmed},
		{"valid_to past expired", "facts", "confirmed", "a x b", "2020-01-01", "2020-12-31", "2026-06-01", nil, StatusExpired},
		{"valid_from future expired", "facts", "confirmed", "a x b", "2027-01-01", "", "2026-06-01", nil, StatusExpired},
		{"as_of inside interval confirmed", "facts", "confirmed", "a x b", "2026-01-01", "2026-12-31", "2026-06-01", nil, StatusConfirmed},
		{"expired precedence over conflict", "facts", "hypothesis", "a x b", "2020-01-01", "2020-12-31", "2026-06-01", []string{"x"}, StatusExpired},
		{"empty as_of skips expiry", "facts", "confirmed", "a x b", "2020-01-01", "2020-12-31", "", nil, StatusConfirmed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateStatus(tc.root, tc.conf, tc.source, tc.vf, tc.vt, tc.asOf, tc.conflicts)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateResolveRequest(t *testing.T) {
	if _, err := ValidateResolveRequest([]byte(`{"ids":["a","b"],"as_of":"2026-06-01","root":"facts"}`)); err != nil {
		t.Fatalf("valid ids rejected: %v", err)
	}
	if _, err := ValidateResolveRequest([]byte(`{"claims":["matrix federation"]}`)); err != nil {
		t.Fatalf("valid claims rejected: %v", err)
	}
	bad := []struct {
		body string
		want string
	}{
		{`{}`, "ids or claims"},
		{`{"ids":[""]}`, "empty"},
		{`{"claims":["  "]}`, "empty"},
		{`{"ids":["a"],"as_of":"01-01-2025"}`, "as_of"},
		{`{"ids":["a"],"root":"other"}`, "root"},
		{`not json`, "resolve"},
	}
	for _, tc := range bad {
		_, err := ValidateResolveRequest([]byte(tc.body))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("body %s: err=%v want %q", tc.body, err, tc.want)
		}
		if err != nil && !IsInvalid(err) {
			t.Errorf("body %s: err not ErrInvalid: %v", tc.body, err)
		}
	}
	// batch limit 64 (ids+claims)
	ids := make([]string, MaxBatchIDs+1)
	for i := range ids {
		ids[i] = "x"
	}
	body, _ := json.Marshal(map[string]any{"ids": ids})
	if _, err := ValidateResolveRequest(body); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("limit error expected, got %v", err)
	}
}

func TestValidateEvidenceAndResolveResponses(t *testing.T) {
	evBody := `{"contract_version":"1.1","schema_version":"1.1","graph_version":"g1","count":2,"results":[
	  {"id":"a","found":true,"status":"confirmed","evidence":[{"source":"a x b"}]},
	  {"id":"missing","found":false,"status":"missing"}]}`
	if _, err := ValidateEvidenceResponse([]byte(evBody)); err != nil {
		t.Fatalf("valid evidence rejected: %v", err)
	}
	badEv := `{"contract_version":"1.1","count":1,"results":[{"id":"a","found":true,"status":"missing"}]}`
	if _, err := ValidateEvidenceResponse([]byte(badEv)); err == nil {
		t.Fatal("found+missing must fail")
	}
	resBody := `{"contract_version":"1.1","graph_version":"g1","status":"unconfirmed","count":2,
	  "results":[{"id":"a","found":true,"status":"unconfirmed"}],
	  "claims":[{"claim":"x","found":true,"status":"confirmed"}],
	  "conflicts":[]}`
	if _, err := ValidateResolveResponse([]byte(resBody)); err != nil {
		t.Fatalf("valid resolve rejected: %v", err)
	}
	if _, err := ValidateResolveResponse([]byte(`{"contract_version":"1.1","status":"bogus","count":0,"results":[]}`)); err == nil {
		t.Fatal("bad status must fail")
	}
}
