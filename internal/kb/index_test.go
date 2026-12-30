package kb

import (
	"math"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/store"
)

func TestVectorIndexANN(t *testing.T) {
	const n = 400
	const dims = 8
	chunks := make([]store.KBChunk, n)
	for i := 0; i < n; i++ {
		v := make([]float32, dims)
		// Assign each chunk to one of 8 dominant directions with small noise.
		axis := i % dims
		v[axis] = 1
		v[(axis+1)%dims] = float32(i%17) / 100
		chunks[i] = store.KBChunk{Content: "chunk", Embedding: v}
	}
	idx := buildVectorIndex(chunks)
	if idx == nil {
		t.Fatal("expected index")
	}
	if len(idx.centroids) < 2 {
		t.Fatalf("expected multiple lists, got %d", len(idx.centroids))
	}
	// Query near axis 3 should return chunks with i%8 == 3 in the top results.
	q := make([]float32, dims)
	q[3] = 1
	q[4] = 0.05
	got := idx.search(q, 10)
	if len(got) == 0 {
		t.Fatal("no results")
	}
	hits := 0
	for _, g := range got {
		if g.chunkIdx%dims == 3 {
			hits++
		}
	}
	if hits < 8 {
		t.Fatalf("expected most top results from axis 3, got %d/10", hits)
	}
	// Search with mismatched dimensions returns nil.
	if got := idx.search(make([]float32, dims+1), 5); got != nil {
		t.Fatalf("dimension mismatch should return nil, got %d", len(got))
	}
	// Zero vectors are omitted.
	if idx := buildVectorIndex([]store.KBChunk{{Embedding: make([]float32, dims)}}); idx != nil {
		t.Fatalf("zero vector should not build an index, got %+v", idx)
	}
	_ = math.Sqrt(0)
}
