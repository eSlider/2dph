package ann

import (
	"bufio"
	"container/heap"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Row is one leaf vector to index, keyed by the brain leaf id (string).
//
// Since issue #3 a row also carries the leaf metadata that search filters on
// (root, source, D24 validity interval) so retrieval can skip ineligible rows
// before the top-k cut. A rare root (facts = 0.09% of the live corpus) would
// otherwise never survive a limit*3 candidate window. The fields are optional
// for backward compatibility with WAL lines written before v2: empty Root
// matches no root filter, and empty intervals mean "legacy leaf, always
// active", exactly like rank.Filter.
type Row struct {
	ID        string
	Vec       []float32
	Root      string
	Source    string
	ValidFrom string
	ValidTo   string
}

// Result is one nearest-neighbor hit with a cosine similarity in [0,1]
// (higher is closer), matching the baseline linear scan's Score semantics.
type Result struct {
	ID    string
	Score float32
}

// Params are IVF parameters (mirror of config vector.ann). Zero fields fall
// back to sane defaults for text embeddings.
type Params struct {
	Dim     int // vector dimension (256 for the brain model)
	NList   int // k-means cells (default 2000 for ~300k vectors)
	NProbe  int // cells scanned per search (default 128: 6.4% of NList)
	RngSeed int64
}

// Defaults returns Params with the brain defaults. NList=2000 (cells of
// ~150 vectors at 313k), NProbe=128: measured recall@30 >= 0.93 on the real
// corpus at ~100ms/search (probe #204). coder/hnsw (HNSW) was dropped here:
// on 313k real embeddings only 34% of nodes stay reachable from the entry
// (isolated nodes, naive neighbor eviction) — recall@5 collapsed to 0.16.
func Defaults() Params {
	return Params{Dim: 256, NList: 2000, NProbe: 128}
}

func (p Params) withDefaults() Params {
	d := Defaults()
	if p.Dim <= 0 {
		p.Dim = d.Dim
	}
	if p.NList <= 0 {
		p.NList = d.NList
	}
	if p.NProbe <= 0 {
		p.NProbe = d.NProbe
	}
	return p
}

// WithDefaults returns p with zero fields filled from Defaults. Exported so
// callers can log/forward the effective parameters.
func (p Params) WithDefaults() Params { return p.withDefaults() }

// zeroNorm reports whether the vector is all zeros (a degenerate embedding).
// Cosine of a zero vector is NaN and must never enter the index.
func zeroNorm(v []float32) bool {
	for _, f := range v {
		if f != 0 {
			return false
		}
	}
	return true
}

// Index is an in-memory IVF (inverted file) over leaf embeddings with file
// persistence: a base snapshot (path) plus an append-only WAL (path+".wal")
// of upserts since the snapshot. Load replays the WAL; Upsert appends to it
// and mutates the lists; Save writes a fresh snapshot and resets the WAL.
//
// Deleted leafs are tombstoned (Delete): the id leaves idCell immediately and
// Search never ranks it, but the vector row stays in its cell until the next
// Save compacts it away. Without that, a deleted leaf keeps burning top-k
// slots while the caller's leafHitByID silently drops it — recall decays with
// no metric (#4). Tombstones also reach the WAL, so a restart keeps them.
//
// The index lives entirely outside liblbug (#204): building and searching it
// never touches kb.lbug, so a liblbug crash cannot take the index down.
// Search is exact-cosine within the NProbe probed cells — the k-means cells
// only restrict the candidate set, never re-rank it.
//
// Searches are safe for concurrent readers; Upsert/Build/Delete/Save take the
// write lock (single-writer, same rule as the brain DB).
type Index struct {
	params Params

	centroids [][]float32 // NList x Dim, L2-normalized k-means means
	lists     [][]Row     // vectors per cell
	idCell    map[string]int
	// tombstones maps a deleted id to the cell its (still stored) row lives
	// in. Search skips these ids; Save drops the rows and clears the map.
	tombstones map[string]int

	path string
	wal  string
	mu   sync.RWMutex

	walFile *os.File
	dirty   int // WAL entries since the last snapshot
	skipped int // rows refused at build/upsert (zero-norm / wrong dim)
}

// New returns an in-memory index (no persistence).
func New(p Params) *Index { return newIndex("", p) }

// Open loads the snapshot at path (if present) and replays the WAL. A missing
// index file is not an error: it yields an empty index, so callers fall back
// to a linear scan until a build lands. A corrupt snapshot is an error.
func Open(path string, p Params) (*Index, error) {
	idx := newIndex(path, p)
	if err := idx.loadSnapshot(); err != nil {
		if _, statErr := os.Stat(path); statErr == nil {
			return nil, err
		}
		// Missing snapshot: an empty index is a valid state.
	}
	if err := idx.replayWAL(); err != nil {
		return nil, err
	}
	return idx, nil
}

func newIndex(path string, p Params) *Index {
	p = p.withDefaults()
	return &Index{params: p, path: path, wal: path + ".wal", idCell: map[string]int{}}
}

// rowEligible checks dim and non-zero norm without touching the index.
func (ix *Index) rowEligible(r Row) bool {
	if len(r.Vec) != ix.params.Dim {
		return false
	}
	return !zeroNorm(r.Vec)
}

// Build replaces the index with rows and, when path is set, writes a fresh
// snapshot and truncates the WAL. Duplicate ids collapse (idCell is a map):
// re-building the same corpus is idempotent.
//
// The k-means sample is shuffled and capped at 50k so a clustered corpus
// (import waves) cannot skew the cells (see probe #204). Deterministic with
// a RngSeed, time-seeded otherwise.
func (ix *Index) Build(rows []Row) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.centroids, ix.lists, ix.idCell = nil, nil, map[string]int{}
	ix.tombstones = nil
	ix.skipped = 0

	eligible := make([]Row, 0, len(rows))
	for _, r := range rows {
		if !ix.rowEligible(r) {
			ix.skipped++
			continue
		}
		eligible = append(eligible, r)
	}
	if len(eligible) == 0 {
		ix.dirty = 0
		if ix.path != "" {
			if err := ix.saveSnapshot(); err != nil {
				return err
			}
		}
		return nil
	}

	sample := ix.sample(eligible, 50000)
	// Cap cells for small corpora: k-means with k ~ n is slow and pointless
	// (cells of ~1-4 vectors). At 313k the cap never fires.
	nl := ix.params.NList
	if cap := len(eligible) / 4; cap < nl {
		if cap < 32 {
			cap = 32
		}
		nl = cap
	}
	ix.centroids = kmeans(sample, nl, 10, ix.params.RngSeed)
	ix.assign(eligible)

	ix.dirty = 0
	if ix.path != "" {
		if err := ix.saveSnapshot(); err != nil {
			return err
		}
	}
	return nil
}

// sample returns a shuffled copy of rows capped at maxN (k-means input).
func (ix *Index) sample(rows []Row, maxN int) []Row {
	out := make([]Row, len(rows))
	copy(out, rows)
	seed := ix.params.RngSeed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	rand.New(rand.NewSource(seed)).Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	if len(out) > maxN {
		out = out[:maxN]
	}
	return out
}

// assign puts every eligible row into the nearest cell and fills idCell.
func (ix *Index) assign(rows []Row) {
	nl := len(ix.centroids)
	cells := make([][]Row, nl)
	// bounded workers: cosine to NList centroids per row, parallel.
	workers := 8
	if len(rows) < workers {
		workers = len(rows)
	}
	if workers < 1 {
		workers = 1
	}
	type job struct {
		idx int
		r   Row
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	var cellsMu sync.Mutex
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for j := range jobs {
				c := nearestCell(j.r.Vec, ix.centroids)
				cellsMu.Lock()
				cells[c] = append(cells[c], j.r)
				cellsMu.Unlock()
			}
		}()
	}
	for i, r := range rows {
		jobs <- job{idx: i, r: r}
	}
	close(jobs)
	wg.Wait()
	ix.lists = cells
	ix.idCell = make(map[string]int, len(rows))
	for c, cell := range cells {
		for _, r := range cell {
			ix.idCell[r.ID] = c
		}
	}
}

// Upsert adds only rows whose id is not already indexed (incremental wave:
// new leafs only, never a rebuild). Re-adding an existing id is a no-op, so
// upserts are idempotent. When path is set, new rows are also appended to the
// WAL so a restart replays them.
func (ix *Index) Upsert(rows []Row) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.upsertLocked(rows)
}

func (ix *Index) upsertLocked(rows []Row) error {
	if len(rows) == 0 {
		return nil
	}
	var enc *WALEncoder
	if ix.path != "" {
		if err := ix.ensureWAL(); err != nil {
			return err
		}
		enc = newWALEncoder(ix.walFile)
	}
	for _, r := range rows {
		if !ix.rowEligible(r) {
			ix.skipped++
			continue
		}
		if !ix.insertLocked(r) {
			continue // idempotent: already live
		}
		if enc != nil {
			if err := enc.Append(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// insertLocked adds r unless its id is already live. A tombstoned id is
// revived in place: the id is the content hash (text|source|external_id|kind),
// so the stored vector equals the new one and the row can stay where it is.
func (ix *Index) insertLocked(r Row) bool {
	if c, dead := ix.tombstones[r.ID]; dead {
		delete(ix.tombstones, r.ID)
		ix.idCell[r.ID] = c
		ix.dirty++
		return true
	}
	if _, live := ix.idCell[r.ID]; live {
		return false
	}
	if len(ix.centroids) == 0 {
		// Index built empty (no eligible rows): bootstrap a single cell.
		ix.centroids = [][]float32{r.Vec}
		ix.lists = make([][]Row, 1)
	}
	c := nearestCell(r.Vec, ix.centroids)
	ix.lists[c] = append(ix.lists[c], r)
	ix.idCell[r.ID] = c
	ix.dirty++
	return true
}

// Delete tombstones ids: they leave Len and Search immediately, but their
// vector rows stay in the cells until the next Save compacts them away.
// Unknown or already-dead ids are ignored, so a reconcile pass can hand over
// every obsolete id without bookkeeping. The deletes are appended to the WAL
// so a restart between Delete and Save keeps them dead. Returns how many ids
// actually changed state.
func (ix *Index) Delete(ids ...string) (int, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if len(ids) == 0 {
		return 0, nil
	}
	var enc *WALEncoder
	if ix.path != "" {
		if err := ix.ensureWAL(); err != nil {
			return 0, err
		}
		enc = newWALEncoder(ix.walFile)
	}
	n := 0
	for _, id := range ids {
		if !ix.applyDelLocked(id) {
			continue
		}
		n++
		if enc != nil {
			if err := enc.AppendDel(id); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// applyDelLocked tombstones one live id (no WAL write); reports whether the
// id was live.
func (ix *Index) applyDelLocked(id string) bool {
	c, live := ix.idCell[id]
	if !live {
		return false
	}
	delete(ix.idCell, id)
	if ix.tombstones == nil {
		ix.tombstones = map[string]int{}
	}
	ix.tombstones[id] = c
	ix.dirty++
	return true
}

// Search returns the k nearest cosine neighbors (descending similarity)
// among the vectors of the NProbe cells whose centroids are closest to the
// query. A zero query vector or an empty index yields no hits (the caller
// falls back to a linear scan / FTS-only ranking).
func (ix *Index) Search(vec []float32, k int) []Result {
	return ix.search(float64Vec(vec), k, nil)
}

// Search64 is Search for the float64 query vector the embedding daemon
// returns. The cosine is accumulated in float64 over the float32 stored
// values — bit-identical to the baseline linear scan's cosineToQuery — so
// the candidate order matches the scan exactly when the probed cells cover
// the true neighbors (probe #204: float32 query rounding reordered dense
// top-30 and broke recall@5 vs baseline).
func (ix *Index) Search64(q []float64, k int) []Result {
	return ix.search(q, k, nil)
}

// SearchFiltered is Search64 restricted to the rows pred accepts (nil pred =
// every row). The filter is applied *inside* the cell scan, so ineligible rows
// never consume a top-k slot (issue #3).
//
// Eligibility is sparse by nature (facts are 0.09% of the corpus), so when the
// configured NProbe cells do not yield k eligible rows the probe set doubles
// until it does or the whole index has been scanned. Filtered retrieval is
// therefore an exact filtered pass in the worst case instead of a silently
// empty answer — and with a rare filter that worst case is the normal case.
// pred receives a copy of the row and must not retain it.
func (ix *Index) SearchFiltered(q []float64, k int, pred func(Row) bool) []Result {
	return ix.search(q, k, pred)
}

func (ix *Index) search(q []float64, k int, pred func(Row) bool) []Result {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if k <= 0 || len(ix.centroids) == 0 || zeroNorm64(q) {
		return nil
	}
	// Score the cells (exact cosine to NList centroids).
	type cs struct {
		idx int
		sim float64
	}
	cells := make([]cs, len(ix.centroids))
	for i, c := range ix.centroids {
		cells[i] = cs{idx: i, sim: cosine64(q, c)}
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].sim > cells[j].sim })
	// Collect candidates from the probed cells and rank by exact cosine. A
	// bounded top-k heap keeps memory per search O(k) instead of retaining
	// every scanned row (a filtered facts query scans the whole index).
	// bestFirst reports whether a ranks ahead of b in the deterministic order:
	// descending similarity, ties broken by id — identical to the baseline
	// scan's queryVector tie-break, so the RRF merge keeps the same top-k when
	// the candidate sets match (#204).
	bestFirst := func(a, b cand) bool {
		if a.sim != b.sim {
			return a.sim > b.sim
		}
		return a.r.ID < b.r.ID
	}
	out := make(candHeap, 0, k)
	eligible := 0
	probe := ix.params.NProbe
	if probe > len(cells) {
		probe = len(cells)
	}
	if probe < 1 {
		probe = 1
	}
	scanned := 0
	for {
		for ; scanned < probe; scanned++ {
			for _, r := range ix.lists[cells[scanned].idx] {
				if _, dead := ix.tombstones[r.ID]; dead {
					continue // deleted leaf: must not occupy a top-k slot (#4)
				}
				if pred != nil && !pred(r) {
					continue
				}
				eligible++
				c := cand{r: r, sim: cosine64(q, r.Vec)}
				// Root of out is the worst kept candidate (see candHeap).
				if len(out) < k {
					heap.Push(&out, c)
				} else if bestFirst(c, out[0]) {
					out[0] = c
					heap.Fix(&out, 0)
				}
			}
		}
		// Unfiltered search keeps the fixed NProbe budget (#204 recall gate);
		// a filter widens the probe set until it has k eligible rows or the
		// whole index is covered.
		if pred == nil || eligible >= k || probe >= len(cells) {
			break
		}
		probe *= 2
		if probe > len(cells) {
			probe = len(cells)
		}
	}
	sort.Slice(out, func(i, j int) bool { return bestFirst(out[i], out[j]) })
	res := make([]Result, len(out))
	for i, c := range out {
		res[i] = Result{ID: c.r.ID, Score: float32(c.sim)}
	}
	return res
}

// cand is one scanned row with its exact cosine similarity. candHeap keeps
// the k best candidates: root is the worst (lowest sim, largest id on ties).
type cand struct {
	r   Row
	sim float64
}

type candHeap []cand

func (h candHeap) Len() int { return len(h) }
func (h candHeap) Less(i, j int) bool {
	if h[i].sim != h[j].sim {
		return h[i].sim < h[j].sim
	}
	return h[i].r.ID > h[j].r.ID
}
func (h candHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *candHeap) Push(x any)   { *h = append(*h, x.(cand)) }
func (h *candHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// Lookup reports whether id is live in the index (used for idempotent
// upsert; tombstoned ids report false — they are no longer searchable).
func (ix *Index) Lookup(id string) bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	_, ok := ix.idCell[id]
	return ok
}

// Len is the number of live indexed vectors (tombstoned ids excluded).
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.idCell)
}

// IDs returns the live ids. The reconcile pass in ensure diffs them against
// the DB leaf set to tombstone ids whose leaf no longer exists (#4).
func (ix *Index) IDs() []string {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]string, 0, len(ix.idCell))
	for id := range ix.idCell {
		out = append(out, id)
	}
	return out
}

// Tombstones is the number of deleted ids whose rows are still stored
// (dropped by the next Save compaction).
func (ix *Index) Tombstones() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return len(ix.tombstones)
}

// Stats is a point-in-time index report. Ratio is the tombstone fraction of
// all stored rows — the silent-recall-loss metric of #4: dead rows still
// compete for top-k slots until a compaction, and ensure rebuilds the index
// once it crosses the 10% threshold.
type Stats struct {
	Live       int     `json:"live"`
	Tombstones int     `json:"tombstones"`
	Ratio      float64 `json:"tombstone_ratio"`
	Dirty      int     `json:"dirty_wal"`
	Skipped    int     `json:"skipped"`
	Cells      int     `json:"cells"`
}

// Stats returns a consistent snapshot of the counters.
func (ix *Index) Stats() Stats {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	live, tombstones := len(ix.idCell), len(ix.tombstones)
	return Stats{
		Live: live, Tombstones: tombstones, Ratio: tombstoneRatio(tombstones, live+tombstones),
		Dirty: ix.dirty, Skipped: ix.skipped, Cells: len(ix.centroids),
	}
}

// TombstoneRatio is the fraction of stored rows that are dead (0 when empty).
func (ix *Index) TombstoneRatio() float64 {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return tombstoneRatio(len(ix.tombstones), len(ix.idCell)+len(ix.tombstones))
}

func tombstoneRatio(tombstones, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(tombstones) / float64(total)
}

// Dirty is the number of WAL entries (upserts + tombstones) since the last
// snapshot.
func (ix *Index) Dirty() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.dirty
}

// Skipped is the number of rows refused at build/upsert (zero-norm/dim).
func (ix *Index) Skipped() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.skipped
}

// Save writes the current index as the new snapshot and truncates the WAL
// (compaction). Tombstoned rows are dropped from the snapshot and from the
// in-memory cells, so a save is also the delete compaction. No-op for
// in-memory indexes.
func (ix *Index) Save() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.path == "" {
		return nil
	}
	if err := ix.saveSnapshot(); err != nil {
		return err
	}
	ix.compactLocked()
	return ix.resetWAL()
}

// SaveTo persists the current index as a fresh snapshot at path and switches
// this index's persistence target there (subsequent Upserts append to
// path+".wal"). Used by the build tool to land a new index.
func (ix *Index) SaveTo(path string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.path = path
	ix.wal = path + ".wal"
	if err := ix.saveSnapshot(); err != nil {
		return err
	}
	ix.compactLocked()
	return ix.resetWAL()
}

// snapshot format (little-endian, fixed layout so 320MB loads fast):
//
//	magic "2DPHANN2" (8 bytes)
//	dim int32, nlist int32, nprobe int32
//	centroids: nlist * (dim * float32)
//	cells: nlist * { count int32, count * row }
//	row:   idLen int32, id, root, source, validFrom, validTo (each len int32 + bytes),
//	       dim * float32
//
// v2 (issue #3) added the four metadata strings per row: filter-aware retrieval
// (root/repo/as-of) reads them without a graph point lookup. A v1 snapshot
// ("2DPHANN1") carries no metadata and is refused with ErrStaleFormat — the
// caller falls back to the linear scan and the wave's ann-build rebuilds it;
// reading v1 as v2 would mis-place every row boundary and drop all filters.
const (
	snapshotMagic   = "2DPHANN2"
	snapshotMagicV1 = "2DPHANN1"
	// FormatVersion is the current snapshot format; surfaced by
	// bin/brain/ann.go stats so a rollout can see whether a rebuild happened.
	FormatVersion = 2
)

// ErrStaleFormat means the snapshot was written by an older index version and
// must be rebuilt: callers fall back to the linear scan until then.
var ErrStaleFormat = errors.New("ann snapshot: stale format")

func (ix *Index) saveSnapshot() error {
	if err := os.MkdirAll(filepath.Dir(ix.path), 0o755); err != nil {
		return err
	}
	tmp := ix.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	if err := ix.writeSnapshot(bw); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, ix.path)
}

func (ix *Index) writeSnapshot(w io.Writer) error {
	if _, err := w.Write([]byte(snapshotMagic)); err != nil {
		return err
	}
	p := ix.params
	hdr := [3]int32{int32(p.Dim), int32(len(ix.centroids)), int32(p.NProbe)}
	if err := binary.Write(w, binary.LittleEndian, &hdr); err != nil {
		return err
	}
	for _, c := range ix.centroids {
		for _, v := range c {
			if err := binary.Write(w, binary.LittleEndian, v); err != nil {
				return err
			}
		}
	}
	for _, cell := range ix.lists {
		// Live count first: tombstoned rows are not written at all (#4), so
		// the snapshot never carries dead vectors after a compaction.
		var live int32
		for _, r := range cell {
			if _, dead := ix.tombstones[r.ID]; !dead {
				live++
			}
		}
		if err := binary.Write(w, binary.LittleEndian, live); err != nil {
			return err
		}
		for _, r := range cell {
			if _, dead := ix.tombstones[r.ID]; dead {
				continue
			}
			if err := writeString(w, r.ID); err != nil {
				return err
			}
			for _, s := range []string{r.Root, r.Source, r.ValidFrom, r.ValidTo} {
				if err := writeString(w, s); err != nil {
					return err
				}
			}
			for _, v := range r.Vec {
				if err := binary.Write(w, binary.LittleEndian, v); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// metaStringMax bounds one metadata string read from a snapshot (root/source
// names and ISO days are short; anything bigger is a corrupt offset).
const metaStringMax = 4096

func writeString(w io.Writer, s string) error {
	if err := binary.Write(w, binary.LittleEndian, int32(len(s))); err != nil {
		return err
	}
	_, err := io.WriteString(w, s)
	return err
}

func readString(r io.Reader, max int) (string, error) {
	var n int32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if n < 0 || n > int32(max) {
		return "", fmt.Errorf("ann snapshot: bad string len %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return string(b), nil
}

// compactLocked drops tombstoned rows from the cells, rebuilds idCell and
// clears the tombstone set. It runs after the snapshot landed, so a failure
// mid-save leaves the WAL + tombstones intact for the next attempt. One
// O(rows) pass without k-means — bounded by the snapshot write it follows.
func (ix *Index) compactLocked() {
	if len(ix.tombstones) == 0 {
		return
	}
	for c, cell := range ix.lists {
		if len(cell) == 0 {
			continue
		}
		kept := cell[:0]
		for _, r := range cell {
			if _, dead := ix.tombstones[r.ID]; dead {
				continue
			}
			kept = append(kept, r)
		}
		for i := len(kept); i < len(cell); i++ {
			cell[i] = Row{} // drop the dead rows' vector references
		}
		ix.lists[c] = kept
	}
	ix.idCell = make(map[string]int, len(ix.idCell))
	for c, cell := range ix.lists {
		for _, r := range cell {
			ix.idCell[r.ID] = c
		}
	}
	ix.tombstones = nil
}

// loadSnapshot imports the index from path (empty index when absent).
func (ix *Index) loadSnapshot() error {
	f, err := os.Open(ix.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	return ix.readSnapshot(br)
}

func (ix *Index) readSnapshot(r io.Reader) error {
	magic := make([]byte, len(snapshotMagic))
	if _, err := io.ReadFull(r, magic); err != nil {
		return fmt.Errorf("ann snapshot: %w", err)
	}
	switch string(magic) {
	case snapshotMagic:
	case snapshotMagicV1:
		return fmt.Errorf("%w: v1 snapshot carries no filter metadata (current v%d) — rebuild the index", ErrStaleFormat, FormatVersion)
	default:
		return fmt.Errorf("ann snapshot: bad magic %q", magic)
	}
	var hdr [3]int32
	if err := binary.Read(r, binary.LittleEndian, &hdr); err != nil {
		return err
	}
	dim, nlist := int(hdr[0]), int(hdr[1])
	if dim != ix.params.Dim {
		return fmt.Errorf("ann snapshot: dim %d != params dim %d", dim, ix.params.Dim)
	}
	if nlist <= 0 || nlist > 1<<20 {
		return fmt.Errorf("ann snapshot: bad nlist %d", nlist)
	}
	centroids := make([][]float32, nlist)
	for i := range centroids {
		c := make([]float32, dim)
		if err := binary.Read(r, binary.LittleEndian, c); err != nil {
			return err
		}
		centroids[i] = c
	}
	ix.centroids = centroids
	ix.lists = make([][]Row, nlist)
	// Do not preallocate for a million rows: a small index (a few hundred
	// rows on a brain host) paid ~60 MB of map buckets for nothing (#355).
	ix.idCell = make(map[string]int)
	ix.tombstones = nil // a snapshot is compacted by construction
	var cnt int32
	for c := 0; c < nlist; c++ {
		if err := binary.Read(r, binary.LittleEndian, &cnt); err != nil {
			return err
		}
		if cnt < 0 || cnt > 1<<26 {
			return fmt.Errorf("ann snapshot: bad cell count %d", cnt)
		}
		cell := make([]Row, 0, cnt)
		for j := 0; j < int(cnt); j++ {
			id, err := readString(r, 1<<16)
			if err != nil {
				return err
			}
			var meta [4]string
			for k := range meta {
				if meta[k], err = readString(r, metaStringMax); err != nil {
					return err
				}
			}
			vec := make([]float32, dim)
			if err := binary.Read(r, binary.LittleEndian, vec); err != nil {
				return err
			}
			cell = append(cell, Row{
				ID: id, Vec: vec,
				Root: meta[0], Source: meta[1], ValidFrom: meta[2], ValidTo: meta[3],
			})
			ix.idCell[id] = c
		}
		ix.lists[c] = cell
	}
	return nil
}

// replayWAL applies every WAL entry (upsert row or tombstone) to the
// in-memory index. A torn tail (crash mid-append) is tolerated: entries up to
// the first bad line stick.
func (ix *Index) replayWAL() error {
	f, err := os.Open(ix.wal)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	dec := newWALDecoder(f)
	for {
		rec, err := dec.Next()
		if err != nil {
			return nil // EOF or torn tail: keep the valid prefix
		}
		if rec.Del {
			ix.applyDelLocked(rec.ID)
			continue
		}
		if !ix.rowEligible(rec.Row) {
			ix.skipped++
			continue
		}
		ix.insertLocked(rec.Row)
	}
}

func (ix *Index) ensureWAL() error {
	if ix.walFile != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ix.wal), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(ix.wal, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	ix.walFile = f
	return nil
}

// resetWAL truncates the WAL after a snapshot (compaction).
func (ix *Index) resetWAL() error {
	if ix.walFile != nil {
		if err := ix.walFile.Close(); err != nil {
			return err
		}
		ix.walFile = nil
	}
	if err := os.Remove(ix.wal); err != nil && !os.IsNotExist(err) {
		return err
	}
	ix.dirty = 0
	return nil
}

// Close flushes the WAL handle. The index stays usable (in-memory).
func (ix *Index) Close() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.walFile != nil {
		err := ix.walFile.Close()
		ix.walFile = nil
		return err
	}
	return nil
}

// ExactRank brute-forces the k nearest rows by cosine (test oracle and the
// fallback the search path uses when the ANN index is absent).
func ExactRank(q []float32, rows []Row, k int) []Result {
	type scored struct {
		r   Row
		cos float32
	}
	all := make([]scored, 0, len(rows))
	for _, r := range rows {
		if len(r.Vec) != len(q) || zeroNorm(r.Vec) {
			continue
		}
		all = append(all, scored{r: r, cos: float32(cosine(q, r.Vec))})
	}
	// insertion sort on small result sets, stable enough for tests
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j].cos > all[j-1].cos; j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	if len(all) > k {
		all = all[:k]
	}
	out := make([]Result, 0, len(all))
	for _, s := range all {
		out = append(out, Result{ID: s.r.ID, Score: s.cos})
	}
	return out
}

// nearestCell returns the index of the centroid closest (cosine) to v.
func nearestCell(v []float32, centroids [][]float32) int {
	best, bestSim := 0, -2.0
	for i, c := range centroids {
		s := cosine(v, c)
		if s > bestSim {
			bestSim = s
			best = i
		}
	}
	return best
}

// kmeans runs Lloyd's algorithm on sample with k centroids and iters rounds,
// seeded for determinism. Centers are initialized from random sample rows.
func kmeans(rows []Row, k, iters int, seed int64) [][]float32 {
	if k > len(rows) {
		k = len(rows)
	}
	rng := rand.New(rand.NewSource(seed))
	dim := len(rows[0].Vec)
	cent := make([][]float32, k)
	for i := range cent {
		c := rows[rng.Intn(len(rows))].Vec
		cent[i] = make([]float32, dim)
		copy(cent[i], c)
	}
	assign := make([]int, len(rows))
	workers := 8
	if len(rows) < workers {
		workers = len(rows)
	}
	if workers < 1 {
		workers = 1
	}
	for it := 0; it < iters; it++ {
		// assignment pass (parallel)
		{
			var wg sync.WaitGroup
			jobs := make(chan int)
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					for i := range jobs {
						assign[i] = nearestCell(rows[i].Vec, cent)
					}
				}()
			}
			for i := range rows {
				jobs <- i
			}
			close(jobs)
			wg.Wait()
		}
		// mean recompute
		sum := make([][]float64, k)
		cnt := make([]int, k)
		for i := range sum {
			sum[i] = make([]float64, dim)
		}
		for i, r := range rows {
			c := assign[i]
			cnt[c]++
			for j, v := range r.Vec {
				sum[c][j] += float64(v)
			}
		}
		for c := 0; c < k; c++ {
			if cnt[c] == 0 {
				continue
			}
			for j := 0; j < dim; j++ {
				cent[c][j] = float32(sum[c][j] / float64(cnt[c]))
			}
		}
	}
	return cent
}

// cosine computes cosine similarity (float64 accumulation; float32 inputs
// match the stored embeddings exactly, and the baseline scan uses the same
// values — so candidate order is identical when the candidate set matches).
func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// cosine64 is the exact scan's cosine: float64 query vs float32 stored
// values, accumulated in float64 (mirror of brain.cosineToQuery).
func cosine64(q []float64, v []float32) float64 {
	n := len(q)
	if len(v) < n {
		n = len(v)
	}
	var dot, nq, nv float64
	for i := 0; i < n; i++ {
		dot += q[i] * float64(v[i])
		nq += q[i] * q[i]
		nv += float64(v[i]) * float64(v[i])
	}
	if nq == 0 || nv == 0 {
		return 0
	}
	return dot / (math.Sqrt(nq) * math.Sqrt(nv))
}

func zeroNorm64(q []float64) bool {
	for _, f := range q {
		if f != 0 {
			return false
		}
	}
	return true
}

func float64Vec(v []float32) []float64 {
	out := make([]float64, len(v))
	for i, f := range v {
		out[i] = float64(f)
	}
	return out
}
