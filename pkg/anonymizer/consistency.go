package anonymizer

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// canonicalEntry is a surface form ConsistencyPass looks for in the text, and
// the placeholder that replaces it.
type canonicalEntry struct {
	substr      string // as normalizeForFuzzy gives it, unless exact
	placeholder string
	exact       bool // compared byte for byte: the form of a secret
	capital     bool // only matches a text that starts with a capital letter
}

// sortCanonical puts the longest entries first, so that a full name wins over
// one of its words, then settles a deterministic order.
func sortCanonical(entries []canonicalEntry) {
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if len(a.substr) != len(b.substr) {
			return len(a.substr) > len(b.substr)
		}
		if a.substr != b.substr {
			return a.substr < b.substr
		}
		return a.exact && !b.exact
	})
}

// matches reports whether candidate, a part of the text as long as e.substr,
// is an occurrence of e.
func (e canonicalEntry) matches(candidate string) bool {
	if e.exact {
		return candidate == e.substr
	}
	if e.capital {
		if r, _ := utf8.DecodeRuneInString(candidate); !unicode.IsUpper(r) {
			return false
		}
	}
	// normalizeForFuzzy allocates, and almost every candidate differs within
	// its first bytes. An ASCII byte lowercases to one byte: as long as only
	// those were read, the first difference settles it. A leading space is
	// left to normalizeForFuzzy, which trims it.
	if candidate != "" && !asciiSpace(candidate[0]) {
		i := 0
		for ; i < len(candidate) && candidate[i] < utf8.RuneSelf; i++ {
			c := candidate[i]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != e.substr[i] {
				return false
			}
		}
		if i == len(candidate) {
			return true
		}
	}
	return normalizeForFuzzy(candidate) == e.substr
}

func asciiSpace(c byte) bool {
	return c == ' ' || ('\t' <= c && c <= '\r')
}

// canonicalIndex gives the entries that can match at a position of the text,
// in their order.
type canonicalIndex struct {
	all []canonicalEntry
	// byRune holds the entries by the lowercase of their first rune. Nil when
	// an entry may match a text that starts otherwise: all are then tried at
	// every position.
	byRune map[rune][]canonicalEntry
}

func newCanonicalIndex(entries []canonicalEntry) canonicalIndex {
	index := canonicalIndex{all: entries, byRune: make(map[rune][]canonicalEntry)}
	for _, e := range entries {
		if !e.startsLikeItsMatches() {
			index.byRune = nil
			return index
		}
		r, _ := utf8.DecodeRuneInString(e.substr)
		r = unicode.ToLower(r)
		index.byRune[r] = append(index.byRune[r], e)
	}
	return index
}

// startsLikeItsMatches reports whether every text that matches e starts with
// the first rune of e.substr, case aside.
//
// An exact form is its own match: only half a rune at its start could be read
// as another one in the text. Otherwise a match has the length of the form
// before it is trimmed and lowercased. It can only start with a space, or with
// half a rune, if lowercasing made the rest longer: Ⱥ and Ⱦ take one more byte
// in lowercase, and an invalid byte becomes U+FFFD, which takes three. Such a
// form is rare enough not to be indexed.
func (e canonicalEntry) startsLikeItsMatches() bool {
	if e.exact {
		r, size := utf8.DecodeRuneInString(e.substr)
		return size > 0 && (r != utf8.RuneError || size > 1)
	}
	return e.substr != "" && utf8.ValidString(e.substr) && !strings.ContainsAny(e.substr, "ⱥⱦ\uFFFD")
}

// at returns the entries to try at pos.
func (x canonicalIndex) at(text string, pos int) []canonicalEntry {
	if x.byRune == nil {
		return x.all
	}
	r, _ := utf8.DecodeRuneInString(text[pos:])
	return x.byRune[unicode.ToLower(r)]
}

// findCanonical returns the occurrences of entries in text, delimited by word
// boundaries, by decreasing position. At each position the first entry that
// matches wins. It leaves alone the bytes marked in covered, and marks those of
// the occurrences it returns.
func findCanonical(text string, covered []bool, entries []canonicalEntry) []textReplacement {
	if len(entries) == 0 {
		return nil
	}
	index := newCanonicalIndex(entries)

	var repls []textReplacement
	for pos := len(text) - 1; pos >= 0; pos-- {
		// Up to the end of the text, only the start of the span is checked.
		if covered[pos] || !isWordBoundary(text, pos, len(text)) {
			continue
		}
		for _, entry := range index.at(text, pos) {
			end := pos + len(entry.substr)
			if end > len(text) || !entry.matches(text[pos:end]) ||
				!isWordBoundary(text, pos, end) || anyCovered(covered, pos+1, end) {
				continue
			}
			repls = append(repls, textReplacement{pos, end, entry.placeholder})
			for i := pos; i < end; i++ {
				covered[i] = true
			}
			break
		}
	}
	return repls
}

// anyCovered reports whether a byte of [start, end) is covered: two
// occurrences never overlap.
func anyCovered(covered []bool, start, end int) bool {
	for i := start; i < end; i++ {
		if covered[i] {
			return true
		}
	}
	return false
}
