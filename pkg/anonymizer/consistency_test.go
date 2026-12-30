package anonymizer

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// findCanonicalReference tries every entry at every position, normalizing the
// candidate each time: what findCanonical must give, without its shortcuts.
func findCanonicalReference(text string, covered []bool, entries []canonicalEntry) []textReplacement {
	var repls []textReplacement
	for pos := len(text) - 1; pos >= 0; pos-- {
		if covered[pos] {
			continue
		}
		for _, entry := range entries {
			end := pos + len(entry.substr)
			if end > len(text) || anyCovered(covered, pos+1, end) {
				continue
			}
			candidate := text[pos:end]
			if entry.exact {
				if candidate != entry.substr {
					continue
				}
			} else if normalizeForFuzzy(candidate) != entry.substr {
				continue
			}
			if !isWordBoundary(text, pos, end) {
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

// testEntries builds the entries of forms as ConsistencyPass sorts them, one in
// four compared exactly.
func testEntries(forms []string) []canonicalEntry {
	entries := make([]canonicalEntry, 0, len(forms))
	for i, form := range forms {
		e := canonicalEntry{substr: normalizeForFuzzy(form), placeholder: fmt.Sprintf("<%d>", i)}
		if i%4 == 3 {
			e.substr, e.exact = form, true
		}
		entries = append(entries, e)
	}
	sortCanonical(entries)
	return entries
}

func assertSameAsReference(t *testing.T, text string, covered []bool, entries []canonicalEntry) int {
	t.Helper()
	wantCovered := slices.Clone(covered)
	want := findCanonicalReference(text, wantCovered, entries)
	got := findCanonical(text, covered, entries)
	if !slices.Equal(got, want) || !slices.Equal(covered, wantCovered) {
		t.Fatalf("text %q\nentries %+v\n got %v\nwant %v", text, entries, got, want)
	}
	return len(got)
}

func TestFindCanonical_KeepsTheUnusualMatches(t *testing.T) {
	for _, tc := range []struct {
		name, form, text string
		want             int
	}{
		{"case", "Jean Dupont", "JEAN DUPONT, jean dupont et Jeanne Dupont", 2},
		{"accents", "Élodie Lefèvre", "élodie lefèvre, ÉLODIE LEFÈVRE", 2},
		{"accented neighbour", "lodie", "Élodie", 0},
		{"kelvin sign, shorter in lowercase", "k", "K k", 1},
		{"space made up by a longer lowercase", "Ⱥ", "x, Ⱥ", 1},
		{"invalid byte read as U+FFFD", "�", "a. \xff  b", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := testEntries([]string{tc.form})
			if got := assertSameAsReference(t, tc.text, make([]bool, len(tc.text)), entries); got != tc.want {
				t.Errorf("%d occurrences, want %d", got, tc.want)
			}
		})
	}
}

// A secret and an ordinary value of the same form: the exact one is tried
// first, the other one takes the case variants.
func TestFindCanonical_ExactFormFirst(t *testing.T) {
	entries := []canonicalEntry{{substr: "azerty", placeholder: "<other>"}, {substr: "azerty", placeholder: "<secret>", exact: true}}
	sortCanonical(entries)
	text := "azerty Azerty"
	assertSameAsReference(t, text, make([]bool, len(text)), entries)
	got := applyReplacements(text, findCanonical(text, make([]bool, len(text)), entries))
	if want := "<secret> <other>"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An exact form is indexed whatever it holds, unless it starts with an invalid
// byte: that byte can be the first half of a rune of the text.
func TestCanonicalIndex_ExactForms(t *testing.T) {
	for form, indexed := range map[string]bool{"pass\xff": true, "\u023ab": true, "\ufffd": true, "\xc3": false, "": false} {
		entries := []canonicalEntry{{substr: form, placeholder: "<secret>", exact: true}}
		if got := newCanonicalIndex(entries).byRune != nil; got != indexed {
			t.Errorf("%q indexed = %t, want %t", form, got, indexed)
		}
		text := "é " + form + " \u023ab"
		assertSameAsReference(t, text, make([]bool, len(text)), entries)
	}
}

// Random texts and forms made of the pieces that lowercase, trim or decode in
// an unusual way, some of the text being covered already.
func TestFindCanonical_MatchesTheReference(t *testing.T) {
	pieces := []string{
		"a", "A", "b", "B", "k", "K", "K", "é", "É", "İ", "i", "Ⱥ", "ⱥ", "Ⱦ", "ß", "ẞ",
		"1", "-", "'", ".", " ", " ", "\n", " ", "　", "\u0085", "\xff", "\xc3", "\xa9", "�", "日", "Σ", "ς",
	}
	plain := pieces[:20]
	rng := rand.New(rand.NewPCG(1, 2))
	build := func(from []string, n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(from[rng.IntN(len(from))])
		}
		return b.String()
	}
	found := 0
	for i := range 60_000 {
		from := pieces
		if i%2 == 0 {
			from = plain // forms the index accepts, more often
		}
		text := build(from, 1+rng.IntN(30))
		forms := make([]string, 1+rng.IntN(5))
		for j := range forms {
			forms[j] = build(from, 1+rng.IntN(3))
		}
		covered := make([]bool, len(text))
		for j := range covered {
			covered[j] = rng.IntN(12) == 0
		}
		found += assertSameAsReference(t, text, covered, testEntries(forms))
	}
	if found == 0 {
		t.Fatal("the random texts held no occurrence")
	}
}

// startsLikeItsMatches names the runes that take more bytes in lowercase: a
// new version of Unicode may add some.
func TestStartsLikeItsMatches_KnowsTheRunesThatGrow(t *testing.T) {
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		lower := unicode.ToLower(r)
		if utf8.RuneLen(lower) > utf8.RuneLen(r) && (canonicalEntry{substr: string(lower)}).startsLikeItsMatches() {
			t.Errorf("%U takes more bytes in lowercase, %U", r, lower)
		}
		// The index reads the lowercase of a form already in lowercase.
		if unicode.ToLower(lower) != lower {
			t.Errorf("%U lowercases to %U, which lowercases again", r, lower)
		}
	}
}

func FuzzFindCanonical(f *testing.F) {
	f.Add("Marie Martin, MARIE et marie martin", "Marie Martin", "Marie", uint64(0))
	f.Add("Marie Martin, MARIE et marie martin", "Marie Martin", "Marie", uint64(1<<8))
	f.Add("x, \u023a\xff \u212a", "\u2c65", "k", uint64(1<<40))
	f.Fuzz(func(t *testing.T, text, a, b string, mask uint64) {
		// The mask covers some bytes of the text, as placeholders do.
		covered := make([]bool, len(text))
		for i := range covered {
			covered[i] = mask>>(i%64)&1 == 1
		}
		assertSameAsReference(t, text, covered, testEntries([]string{a, b, a + " " + b, b}))
	})
}

func BenchmarkFindCanonical(b *testing.B) {
	text := strings.Repeat("Étape suivante : écrire à Marie Martin, à Grenoble, au sujet du dossier de Jean Dupont.\n\tif err != nil { return err }\n", 60)
	for _, n := range []int{5, 200} {
		forms := []string{"Marie Martin", "Jean Dupont", "Grenoble", "Marie", "Jean"}
		for i := len(forms); i < n; i++ {
			forms = append(forms, fmt.Sprintf("%c%c Société %d", 'A'+i%26, 'a'+i/26, i))
		}
		entries := testEntries(forms)
		for name, find := range map[string]func(string, []bool, []canonicalEntry) []textReplacement{
			"reference": findCanonicalReference, "indexed": findCanonical,
		} {
			b.Run(fmt.Sprintf("forms=%d/%s", n, name), func(b *testing.B) {
				b.SetBytes(int64(len(text)))
				for b.Loop() {
					find(text, make([]bool, len(text)), entries)
				}
			})
		}
	}
}
