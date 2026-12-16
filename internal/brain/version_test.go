package brain

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestComputeGraphVersionStableAndChanges(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "kb.lbug")
	if err := os.WriteFile(db, []byte("state-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(db, t1, t1); err != nil {
		t.Fatal(err)
	}
	v1 := ComputeGraphVersion(db)
	if v1 == "" || len(v1) != 16 {
		t.Fatalf("graph version %q", v1)
	}
	if v2 := ComputeGraphVersion(db); v2 != v1 {
		t.Fatalf("graph version unstable: %q vs %q", v1, v2)
	}
	if err := os.WriteFile(db, []byte("state-2-longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(time.Second)
	if err := os.Chtimes(db, t2, t2); err != nil {
		t.Fatal(err)
	}
	if v3 := ComputeGraphVersion(db); v3 == v1 {
		t.Fatalf("graph version did not change after DB write: %q", v3)
	}
}
