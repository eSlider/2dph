//go:build cgo && system_ladybug

package brain

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// TestLoadMatrixMultiChunk verifies the streaming decoder reads F32 data
// across chunk boundaries with the same values as the old whole-file buffer.
func TestLoadMatrixMultiChunk(t *testing.T) {
	const vocab, dim = 70000, 4 // 1.12 MB > 1 MB chunk
	dataSize := vocab * dim * 4
	hdr := fmt.Sprintf(`{"embeddings":{"dtype":"F32","shape":[%d,%d],"data_offsets":[0,%d]}}`,
		vocab, dim, dataSize)
	path := filepath.Join(t.TempDir(), "model.safetensors")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var hlen [8]byte
	binary.LittleEndian.PutUint64(hlen[:], uint64(len(hdr)))
	if _, err := f.Write(hlen[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(hdr); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, dataSize)
	for i := 0; i < vocab*dim; i++ {
		bits := math.Float32bits(float32(i) * 0.25)
		off := i * 4
		data[off] = byte(bits)
		data[off+1] = byte(bits >> 8)
		data[off+2] = byte(bits >> 16)
		data[off+3] = byte(bits >> 24)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	mat, v, d, err := loadMatrix(path)
	if err != nil {
		t.Fatalf("loadMatrix: %v", err)
	}
	if v != vocab || d != dim || len(mat) != vocab*dim {
		t.Fatalf("got v=%d d=%d len=%d", v, d, len(mat))
	}
	for _, i := range []int{0, 1, 262143, 262144, 262145, len(mat) - 1} {
		want := float32(i) * 0.25
		if mat[i] != want {
			t.Fatalf("mat[%d] = %v, want %v", i, mat[i], want)
		}
	}
}
