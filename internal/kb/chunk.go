package kb

import (
	"strings"
	"unicode/utf8"
)

// ChunkText splits text into rune-bounded chunks of at most maxRunes runes,
// preferring paragraph and line boundaries. Adjacent chunks overlap by up to
// overlap runes so answers spanning a boundary remain retrievable.
func ChunkText(text string, maxRunes, overlap int) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if maxRunes <= 0 {
		maxRunes = DefaultChunkRunes
	}
	if overlap < 0 {
		overlap = 0
	}
	if overlap >= maxRunes {
		overlap = maxRunes / 4
	}

	// Split into paragraph-ish blocks, then hard-split oversized blocks.
	var blocks []string
	for _, para := range strings.Split(text, "\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		if utf8.RuneCountInString(para) <= maxRunes {
			blocks = append(blocks, para)
			continue
		}
		r := []rune(para)
		for start := 0; start < len(r); start += maxRunes - overlap {
			end := start + maxRunes
			if end > len(r) {
				end = len(r)
			}
			blocks = append(blocks, strings.TrimSpace(string(r[start:end])))
			if end == len(r) {
				break
			}
		}
	}

	var chunks []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		if s := strings.TrimSpace(string(cur)); s != "" {
			chunks = append(chunks, s)
		}
		if overlap > 0 && len(cur) > overlap {
			tail := make([]rune, overlap)
			copy(tail, cur[len(cur)-overlap:])
			cur = tail
		} else {
			cur = cur[:0]
		}
	}
	for _, b := range blocks {
		br := []rune(b)
		if len(cur) > 0 && len(cur)+1+len(br) > maxRunes {
			flush()
			// The overlap tail may not fit together with a large block.
			if len(cur) > 0 && len(cur)+1+len(br) > maxRunes {
				cur = cur[:0]
			}
			if len(cur) > 0 && strings.TrimSpace(string(cur)) == "" {
				cur = cur[:0]
			}
		}
		if len(cur) > 0 {
			cur = append(cur, '\n')
		}
		cur = append(cur, br...)
	}
	if len(cur) > 0 {
		// Final chunk is whatever remains after the last flush's overlap.
		if s := strings.TrimSpace(string(cur)); s != "" {
			duplicate := false
			for _, c := range chunks {
				if c == s {
					duplicate = true
					break
				}
			}
			if !duplicate {
				chunks = append(chunks, s)
			}
		}
	}
	return chunks
}
