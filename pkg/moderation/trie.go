// Package moderation provides high-throughput content moderation primitives:
// a hot-reloadable Unicode Rune Trie sensitive-word filter and a composite
// media auditor covering video frame risks and audio ASR transcripts.
package moderation

import (
	"strings"
	"sync/atomic"
	"unicode"
)

// DefaultMaskReplacement is the default replacement rune used by Replace.
const DefaultMaskReplacement = "*"

// RiskLevel classifies the risk of a text or media audit result.
type RiskLevel string

const (
	// RiskNone indicates no risk was detected.
	RiskNone RiskLevel = "none"
	// RiskLow indicates low-confidence or low-severity risk.
	RiskLow RiskLevel = "low"
	// RiskMedium indicates medium-severity risk.
	RiskMedium RiskLevel = "medium"
	// RiskHigh indicates a confirmed high-risk violation.
	RiskHigh RiskLevel = "high"
)

// MatchResult is the outcome of TrieFilter.Check.
type MatchResult struct {
	// Hit reports whether at least one sensitive word matched.
	Hit bool
	// Matched reports the same value as Hit and is kept as a readable alias.
	Matched bool
	// Words holds unique configured sensitive words hit in the text, in first
	// appearance order.
	Words []string
	// Risk is RiskHigh when any sensitive word matched, otherwise RiskNone.
	Risk RiskLevel
}

type trieNode struct {
	children map[rune]*trieNode
	word     string
}

type trieSnapshot struct {
	root      *trieNode
	wordCount int
}

// TrieFilter is a concurrency-safe Unicode/Rune Trie sensitive-word filter.
// Dictionary lookups are lock-free via an atomically swapped immutable snapshot,
// and ReplaceWords hot-swaps the dictionary without blocking in-flight checks.
//
// Matching normalizes both dictionary entries and input text by lower-casing
// letters and ignoring whitespace, punctuation, symbols and hidden format
// characters, so obfuscations such as "b a d", "B*a*D" or full-width spacing
// still match the configured word.
type TrieFilter struct {
	snapshot atomic.Pointer[trieSnapshot]
}

// NewTrieFilter constructs a TrieFilter seeded with words.
func NewTrieFilter(words []string) *TrieFilter {
	f := &TrieFilter{}
	f.ReplaceWords(words)
	return f
}

// ReplaceWords atomically replaces the entire sensitive-word dictionary.
// Empty words and words whose normalized form is empty are ignored.
func (f *TrieFilter) ReplaceWords(words []string) {
	root := &trieNode{children: make(map[rune]*trieNode)}
	seen := make(map[string]struct{}, len(words))
	count := 0
	for _, raw := range words {
		word := strings.TrimSpace(raw)
		if word == "" {
			continue
		}
		norm, _ := normalizeText(word)
		if len(norm) == 0 {
			continue
		}
		key := string(norm)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		node := root
		for _, r := range norm {
			child, ok := node.children[r]
			if !ok {
				child = &trieNode{children: make(map[rune]*trieNode)}
				node.children[r] = child
			}
			node = child
		}
		if node.word == "" {
			node.word = word
			count++
		}
	}
	f.snapshot.Store(&trieSnapshot{root: root, wordCount: count})
}

// WordCount returns the number of unique dictionary entries currently loaded.
func (f *TrieFilter) WordCount() int {
	snap := f.snapshot.Load()
	if snap == nil {
		return 0
	}
	return snap.wordCount
}

// Check scans text and returns all matched sensitive words together with a risk
// determination. It is safe for concurrent use.
func (f *TrieFilter) Check(text string) MatchResult {
	result := MatchResult{Risk: RiskNone}
	snap := f.snapshot.Load()
	if snap == nil || snap.root == nil || len(snap.root.children) == 0 {
		return result
	}
	norm, _ := normalizeText(text)
	if len(norm) == 0 {
		return result
	}

	seen := make(map[string]struct{})
	for i := 0; i < len(norm); i++ {
		node := snap.root
		for j := i; j < len(norm); j++ {
			next, ok := node.children[norm[j]]
			if !ok {
				break
			}
			node = next
			if node.word != "" {
				if _, exists := seen[node.word]; !exists {
					seen[node.word] = struct{}{}
					result.Words = append(result.Words, node.word)
				}
			}
		}
	}
	if len(result.Words) > 0 {
		result.Hit = true
		result.Matched = true
		result.Risk = RiskHigh
	}
	return result
}

// Contains reports whether text hits any sensitive word.
func (f *TrieFilter) Contains(text string) bool {
	return f.Check(text).Hit
}

// FindAll returns the unique sensitive words matched in text.
func (f *TrieFilter) FindAll(text string) []string {
	return f.Check(text).Words
}

// Replace masks every non-overlapping sensitive-word match in text with
// replacement. A single-rune replacement (such as "*") is repeated for each
// original rune of the matched span; an empty replacement deletes the span.
func (f *TrieFilter) Replace(text, replacement string) string {
	snap := f.snapshot.Load()
	if snap == nil || snap.root == nil || len(snap.root.children) == 0 || text == "" {
		return text
	}
	norm, origIdx := normalizeText(text)
	if len(norm) == 0 {
		return text
	}
	orig := []rune(text)

	spans := make([]matchSpan, 0)
	i := 0
	for i < len(norm) {
		node := snap.root
		bestLen := 0
		for j := i; j < len(norm); j++ {
			next, ok := node.children[norm[j]]
			if !ok {
				break
			}
			node = next
			if node.word != "" {
				bestLen = j - i + 1
			}
		}
		if bestLen > 0 {
			spans = append(spans, matchSpan{
				start: origIdx[i],
				end:   origIdx[i+bestLen-1] + 1,
				runes: bestLen,
			})
			i += bestLen
			continue
		}
		i++
	}
	if len(spans) == 0 {
		return text
	}

	repeat := len([]rune(replacement)) == 1
	var b strings.Builder
	cursor := 0
	for _, span := range spans {
		if span.start < cursor {
			continue
		}
		b.WriteString(string(orig[cursor:span.start]))
		if replacement != "" {
			if repeat {
				b.WriteString(strings.Repeat(replacement, span.runes))
			} else {
				b.WriteString(replacement)
			}
		}
		cursor = span.end
	}
	b.WriteString(string(orig[cursor:]))
	return b.String()
}

type matchSpan struct {
	start int
	end   int
	runes int
}

// normalizeText folds text into lower-cased letters/digits/marks and returns
// the normalized runes together with the original rune index of each one.
func normalizeText(text string) ([]rune, []int) {
	orig := []rune(text)
	norm := make([]rune, 0, len(orig))
	idx := make([]int, 0, len(orig))
	for i, r := range orig {
		if !isSignificantRune(r) {
			continue
		}
		norm = append(norm, unicode.ToLower(r))
		idx = append(idx, i)
	}
	return norm, idx
}

func isSignificantRune(r rune) bool {
	if r == '\u200d' || r == '\u200b' || r == '\u200c' || r == '\ufeff' {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r)
}
