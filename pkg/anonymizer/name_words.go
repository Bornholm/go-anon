package anonymizer

import (
	"sort"
	"strings"
	"unicode"

	"github.com/bornholm/go-anon/pkg/ner"
)

// nameParticles are the articles and particles a name may carry with a capital
// letter ("Marie Le Goff", "Ludwig Van Beethoven"). Alone they name nobody, and
// replacing them would mask every article of the text.
var nameParticles = map[string]bool{
	"le": true, "la": true, "les": true, "l": true,
	"de": true, "du": true, "des": true, "d": true,
	"van": true, "von": true, "der": true, "den": true, "ter": true,
	"da": true, "di": true, "do": true, "dos": true, "das": true,
	"del": true, "della": true, "y": true,
}

// isNameWord reports whether a word of a full name can stand for the person on
// its own: capitalized, no particle, no initial.
func isNameWord(word string) bool {
	letters := 0
	for i, r := range word {
		if i == 0 && !unicode.IsUpper(r) {
			return false
		}
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters >= 2 && !nameParticles[normalizeForFuzzy(word)]
}

// nameWord is a word of a full name, which ConsistencyPass looks for alone in
// the text, or a whole name an earlier text of the session holds.
type nameWord struct {
	surface string // as the first name that carries it writes it
	// placeholder of the only full name that carries the word. Empty when
	// several do: the word may name any of them, so it gets a placeholder of
	// its own rather than one of theirs, and is never left readable. Empty too
	// for a name of the session: it is then treated as one just detected.
	placeholder string
	// capital restricts the search to the occurrences with a capital letter.
	capital bool
}

// nameWordEntries returns the words of the full names (PER of several words) of
// result, by normalized form, without those known already handles.
func nameWordEntries(result *Result, known map[string]string) map[string]nameWord {
	words := make(map[string]nameWord)
	carriers := make(map[string]string) // word → full name that carries it
	for _, ent := range result.Entities {
		if ent.Type != ner.TypePER || result.secretSurfaces[ent.Text] {
			continue
		}
		placeholder := result.OriginalToPlaceholder[ent.Text]
		fields := strings.Fields(ent.Text)
		if placeholder == "" || len(fields) < 2 {
			continue
		}
		// The same name cited twice, whatever its case or its spacing, is one
		// carrier.
		name := normalizeForFuzzy(strings.Join(fields, " "))
		for _, field := range fields {
			key := normalizeForFuzzy(field)
			if _, ok := known[key]; ok || !isNameWord(field) {
				continue
			}
			carrier, seen := carriers[key]
			switch {
			case !seen:
				carriers[key] = name
				words[key] = nameWord{surface: field, placeholder: placeholder}
			case carrier != name:
				words[key] = nameWord{surface: words[key].surface}
			}
		}
	}
	return words
}

// completeNameWords returns the replacements of the words found alone in text.
// A word several names carry only takes a placeholder, hence a number and an
// entry of the mapping, when the text holds it alone.
func completeNameWords(text string, covered []bool, words map[string]nameWord, result *Result) ([]textReplacement, error) {
	entries := make([]canonicalEntry, 0, len(words))
	for key, word := range words {
		switch {
		case word.placeholder != "":
			entries = append(entries, canonicalEntry{substr: key, placeholder: word.placeholder})
		case result.assign == nil:
			// The pass was called outside Anonymize: nothing numbers the
			// placeholders.
		case result.isSecret(word.surface):
			// The form of a secret is only ever matched byte for byte.
			entries = append(entries, canonicalEntry{substr: word.surface, exact: true})
		default:
			entries = append(entries, canonicalEntry{substr: key, capital: word.capital})
		}
	}
	sortCanonical(entries)

	repls := findCanonical(text, covered, entries)
	sort.Slice(repls, func(i, j int) bool { return repls[i].start < repls[j].start })
	for i, r := range repls {
		if r.placeholder != "" {
			continue
		}
		key := normalizeForFuzzy(text[r.start:r.end])
		word := words[key]
		if word.placeholder == "" {
			placeholder, err := result.assign(ner.Entity{Text: word.surface, Type: ner.TypePER, Confidence: 1})
			if err != nil {
				return nil, err
			}
			word.placeholder = placeholder
			words[key] = word
		}
		repls[i].placeholder = word.placeholder
	}
	return repls, nil
}
