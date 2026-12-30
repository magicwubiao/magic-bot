package kb

import (
	"math"
	"sort"

	"github.com/magicwubiao/magic-bot/internal/store"
)

// vectorIndex is a small in-memory IVF (inverted file) index over chunk
// embeddings. Vectors are L2-normalized so cosine similarity is a dot product.
// It keeps retrieval sub-linear for larger knowledge bases while remaining
// dependency-free and deterministic.
type vectorIndex struct {
	dims      int
	centroids [][]float32
	lists     [][]int // entry indices per centroid
	entries   []indexEntry
}

type indexEntry struct {
	chunkIdx int
	vec      []float32 // normalized
}

type scoredEntry struct {
	chunkIdx int
	score    float64
}

func normalizeVec(v []float32) ([]float32, bool) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum <= 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil, false
	}
	inv := float32(1 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out, true
}

func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// buildVectorIndex builds an IVF index over chunks that carry compatible
// embeddings. Vectors with a different dimension or zero norm are omitted.
func buildVectorIndex(chunks []store.KBChunk) *vectorIndex {
	// Determine the dominant embedding dimension.
	dims := 0
	for _, c := range chunks {
		if len(c.Embedding) > 0 {
			dims = len(c.Embedding)
			break
		}
	}
	if dims == 0 {
		return nil
	}
	idx := &vectorIndex{dims: dims}
	for i, c := range chunks {
		if len(c.Embedding) != dims {
			continue
		}
		vec, ok := normalizeVec(c.Embedding)
		if !ok {
			continue
		}
		idx.entries = append(idx.entries, indexEntry{chunkIdx: i, vec: vec})
	}
	n := len(idx.entries)
	if n == 0 {
		return nil
	}
	// Small index: a single list (exact search).
	if n < 256 {
		idx.centroids = [][]float32{make([]float32, dims)}
		for _, e := range idx.entries {
			for i, x := range e.vec {
				idx.centroids[0][i] += x
			}
		}
		if c, ok := normalizeVec(idx.centroids[0]); ok {
			idx.centroids[0] = c
		} else {
			idx.centroids[0] = make([]float32, dims)
		}
		idx.lists = [][]int{make([]int, n)}
		for i := range idx.entries {
			idx.lists[0][i] = i
		}
		return idx
	}

	// Choose k = sqrt(n) clusters; initialize centroids with evenly spaced
	// entries, then run a few Lloyd iterations.
	nlist := int(math.Sqrt(float64(n)))
	if nlist < 2 {
		nlist = 2
	}
	if nlist > n {
		nlist = n
	}
	centroids := make([][]float32, nlist)
	for k := 0; k < nlist; k++ {
		e := idx.entries[k*n/nlist]
		centroids[k] = append([]float32(nil), e.vec...)
	}
	assign := make([]int, n)
	for iter := 0; iter < 8; iter++ {
		sums := make([][]float64, nlist)
		counts := make([]int, nlist)
		for k := range sums {
			sums[k] = make([]float64, dims)
		}
		for i, e := range idx.entries {
			best, bestSim := 0, math.Inf(-1)
			for k, c := range centroids {
				s := dot(e.vec, c)
				if s > bestSim {
					best, bestSim = k, s
				}
			}
			assign[i] = best
			counts[best]++
			for d, x := range e.vec {
				sums[best][d] += float64(x)
			}
		}
		for k := 0; k < nlist; k++ {
			if counts[k] == 0 {
				continue
			}
			c := make([]float32, dims)
			for d := range c {
				c[d] = float32(sums[k][d])
			}
			if norm, ok := normalizeVec(c); ok {
				centroids[k] = norm
			}
		}
	}
	lists := make([][]int, nlist)
	for i, k := range assign {
		lists[k] = append(lists[k], i)
	}
	idx.centroids = centroids
	idx.lists = lists
	return idx
}

// search returns the approximately nearest entries for a normalized query
// vector, ordered by descending cosine similarity.
func (idx *vectorIndex) search(q []float32, topN int) []scoredEntry {
	if idx == nil || len(idx.entries) == 0 || len(q) != idx.dims || topN <= 0 {
		return nil
	}
	if len(idx.centroids) <= 1 {
		out := make([]scoredEntry, 0, len(idx.entries))
		for _, e := range idx.entries {
			out = append(out, scoredEntry{chunkIdx: e.chunkIdx, score: dot(q, e.vec)})
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
		if len(out) > topN {
			out = out[:topN]
		}
		return out
	}
	// Probe the nearest nprobe clusters (at least 2, at most 8).
	type cp struct {
		k   int
		sim float64
	}
	cps := make([]cp, len(idx.centroids))
	for k, c := range idx.centroids {
		cps[k] = cp{k: k, sim: dot(q, c)}
	}
	sort.SliceStable(cps, func(i, j int) bool { return cps[i].sim > cps[j].sim })
	nprobe := len(idx.centroids) / 8
	if nprobe < 2 {
		nprobe = 2
	}
	if nprobe > 8 {
		nprobe = 8
	}
	if nprobe > len(cps) {
		nprobe = len(cps)
	}
	total := 0
	for _, c := range cps[:nprobe] {
		total += len(idx.lists[c.k])
	}
	out := make([]scoredEntry, 0, total)
	for _, c := range cps[:nprobe] {
		for _, ei := range idx.lists[c.k] {
			e := idx.entries[ei]
			out = append(out, scoredEntry{chunkIdx: e.chunkIdx, score: dot(q, e.vec)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	if len(out) > topN {
		out = out[:topN]
	}
	return out
}
