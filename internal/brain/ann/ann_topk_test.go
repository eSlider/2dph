package ann

import "testing"

// TestSearchTopKHeapOrderAndTies: the bounded top-k heap must return the same
// deterministic order as the old full-sort path and keep id-ascending
// tie-breaks when more than k rows have identical similarity (#355).
func TestSearchTopKHeapOrderAndTies(t *testing.T) {
	ix := New(Params{Dim: 2, NList: 1, NProbe: 1})
	rows := []Row{
		{ID: "d", Vec: []float32{1, 0}},
		{ID: "b", Vec: []float32{1, 0}},
		{ID: "c", Vec: []float32{1, 0}},
		{ID: "a", Vec: []float32{1, 0}},
	}
	if err := ix.Build(rows); err != nil {
		t.Fatalf("Build: %v", err)
	}
	got := ix.Search([]float32{1, 0}, 2)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("Search = %+v, want [a b]", got)
	}
	// k larger than the corpus returns every row in the same order.
	all := ix.Search([]float32{1, 0}, 10)
	if len(all) != 4 || all[0].ID != "a" || all[1].ID != "b" || all[2].ID != "c" || all[3].ID != "d" {
		t.Fatalf("Search(k=10) = %+v, want [a b c d]", all)
	}
}
