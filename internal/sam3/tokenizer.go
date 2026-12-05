package sam3

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	clipBOSID     int64 = 49406
	clipEOSID     int64 = 49407
	clipPadID     int64 = 49407
	clipMaxLength       = 32
)

// clipSplitRE matches the Split pre-tokenizer pattern in SAM3's tokenizer.json.
// Because the normalizer collapses every Unicode whitespace run to ASCII space
// first, RE2's \s matches identically to Rust's Unicode \s here.
var clipSplitRE = regexp.MustCompile(`<\|startoftext\|>|<\|endoftext\|>|'s|'t|'re|'ve|'m|'ll|'d|[\p{L}]+|[\p{N}]|[^\s\p{L}\p{N}]+`)

// byteToUnicode maps each raw byte 0..255 to its GPT-2 / CLIP byte-level rune.
var byteToUnicode = func() [256]rune {
	var table [256]rune
	var assigned [256]bool
	addRange := func(lo, hi int) {
		for b := lo; b <= hi; b++ {
			table[b] = rune(b)
			assigned[b] = true
		}
	}
	addRange('!', '~')
	addRange(0xA1, 0xAC)
	addRange(0xAE, 0xFF)
	next := rune(256)
	for b := 0; b < 256; b++ {
		if !assigned[b] {
			table[b] = next
			next++
		}
	}
	return table
}()

type bpePair struct {
	a, b string
}

// Tokenizer implements the CLIP byte-level BPE tokenizer used by SAM3.
type Tokenizer struct {
	vocab  map[string]int64
	merges map[bpePair]int

	mu    sync.RWMutex
	cache map[string][]string
}

// LoadTokenizer reads vocab.json and merges.txt from disk.
func LoadTokenizer(vocabPath, mergesPath string) (*Tokenizer, error) {
	vocabBytes, err := os.ReadFile(vocabPath)
	if err != nil {
		return nil, fmt.Errorf("read vocab.json: %w", err)
	}
	mergesBytes, err := os.ReadFile(mergesPath)
	if err != nil {
		return nil, fmt.Errorf("read merges.txt: %w", err)
	}
	return LoadTokenizerFromBytes(vocabBytes, mergesBytes)
}

// LoadTokenizerFromBytes constructs a Tokenizer from raw vocab.json and merges.txt bytes.
func LoadTokenizerFromBytes(vocabBytes, mergesBytes []byte) (*Tokenizer, error) {
	var vocab map[string]int64
	if err := json.Unmarshal(vocabBytes, &vocab); err != nil {
		return nil, fmt.Errorf("parse vocab.json: %w", err)
	}
	merges := make(map[bpePair]int, 50000)
	sc := bufio.NewScanner(bytes.NewReader(mergesBytes))
	rank := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#version:") {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		merges[bpePair{a: parts[0], b: parts[1]}] = rank
		rank++
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan merges.txt: %w", err)
	}
	return &Tokenizer{
		vocab:  vocab,
		merges: merges,
		cache: map[string][]string{
			"<|startoftext|>": {"<|startoftext|>"},
			"<|endoftext|>":   {"<|endoftext|>"},
		},
	}, nil
}

// Encode tokenizes text into fixed-length [32] input_ids and attention_mask
// arrays matching SAM3's text-encoder contract (BOS=49406, EOS=49407, padded
// with 49407 and mask 0).
func (t *Tokenizer) Encode(text string) (ids []int64, mask []int64) {
	normed := normalizeCLIP(text)
	pieces := clipSplitRE.FindAllString(normed, -1)

	tokens := make([]int64, 0, clipMaxLength)
	tokens = append(tokens, clipBOSID)
	for _, piece := range pieces {
		if piece == "<|startoftext|>" {
			tokens = append(tokens, clipBOSID)
			continue
		}
		if piece == "<|endoftext|>" {
			tokens = append(tokens, clipEOSID)
			continue
		}
		enc := encodeBytes(piece)
		for _, sym := range t.bpe(enc) {
			if id, ok := t.vocab[sym]; ok {
				tokens = append(tokens, id)
			} else {
				tokens = append(tokens, clipEOSID)
			}
		}
	}
	// Truncate to maxLength-1 before appending EOS so EOS is always present.
	if len(tokens) >= clipMaxLength {
		tokens = tokens[:clipMaxLength-1]
	}
	tokens = append(tokens, clipEOSID)

	ids = make([]int64, clipMaxLength)
	mask = make([]int64, clipMaxLength)
	for i := 0; i < len(tokens); i++ {
		ids[i] = tokens[i]
		mask[i] = 1
	}
	for i := len(tokens); i < clipMaxLength; i++ {
		ids[i] = clipPadID
		mask[i] = 0
	}
	return ids, mask
}

// normalizeCLIP applies NFC, collapses runs of Unicode whitespace to a single
// ASCII space, and lowercases (matching tokenizer.json's normalizer sequence).
func normalizeCLIP(s string) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
		} else {
			inSpace = false
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func encodeBytes(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for i := 0; i < len(s); i++ {
		b.WriteRune(byteToUnicode[s[i]])
	}
	return b.String()
}

func (t *Tokenizer) bpe(token string) []string {
	t.mu.RLock()
	if cached, ok := t.cache[token]; ok {
		t.mu.RUnlock()
		return cached
	}
	t.mu.RUnlock()

	runes := []rune(token)
	if len(runes) == 0 {
		return nil
	}
	word := make([]string, len(runes))
	for i, r := range runes {
		word[i] = string(r)
	}
	word[len(word)-1] += "</w>"

	for len(word) > 1 {
		bestRank := -1
		var best bpePair
		for i := 0; i < len(word)-1; i++ {
			p := bpePair{a: word[i], b: word[i+1]}
			if rank, ok := t.merges[p]; ok {
				if bestRank < 0 || rank < bestRank {
					bestRank = rank
					best = p
				}
			}
		}
		if bestRank < 0 {
			break
		}
		merged := best.a + best.b
		next := make([]string, 0, len(word))
		for i := 0; i < len(word); {
			if i < len(word)-1 && word[i] == best.a && word[i+1] == best.b {
				next = append(next, merged)
				i += 2
			} else {
				next = append(next, word[i])
				i++
			}
		}
		word = next
	}

	t.mu.Lock()
	t.cache[token] = word
	t.mu.Unlock()
	return word
}
