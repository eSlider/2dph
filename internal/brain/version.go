package brain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/eSlider/2dph/internal/contract"
)

// ComputeGraphVersion returns a deterministic snapshot id for the current
// brain DB state: sha256[:16] over db path, kb.lbug size+mtime and index_at
// from the freshness state file. It is stable while the DB file is unchanged
// and changes on any write/reindex, so clients invalidate caches by comparing
// equality (not numeric ordering). Cgo-free so /stats/search/get paths and
// tests share one rule.
func ComputeGraphVersion(dbPath string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s", dbPath)
	if st, err := os.Stat(dbPath); err == nil {
		fmt.Fprintf(h, "|size=%d|mtime=%d", st.Size(), st.ModTime().UnixNano())
	}
	if dbPath != "" {
		fresh := ViewFreshnessForDB(dbPath)
		fmt.Fprintf(h, "|index_at=%s", fresh.IndexAt)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// SchemaVersion is the read-response schema version exposed as schema_version.
func SchemaVersion() string { return contract.ReadSchemaVersion }
