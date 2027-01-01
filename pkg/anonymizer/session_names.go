package anonymizer

import (
	"maps"
	"slices"
	"strings"
	"unicode"
)

// sessionNames holds the persons of a session, so that ConsistencyPass finds in
// a text the names the recognizer saw in an earlier one and misses here: a
// conversation names "Marie Dupont" once, then "Dupont".
//
// An occurrence found this way is handled as if the recognizer had returned it:
// a full name takes its placeholder back (a new one without ConsistentMap nor
// WithIndexKey, as any detected name), a word alone gets one of its own. It
// is not tied to the full name, which another text may share or contradict.
//
// A word alone, or a name of one word, is only searched with a capital letter.
// A session spans far more text than a call: without it, one "Marie Petit"
// would mask the adjective "petit" in a whole conversation.
type sessionNames struct {
	known map[string]struct{} // surface forms added
	// forms and words hold the full names and the words of names under their
	// last runs of letters and digits (cf. runKey), which any occurrence
	// contains. A text only tries the names it holds those runs of: a document
	// of many segments does not search every name in each, even when thousands
	// of them share a surname.
	forms, words nameRuns
}

// nameRuns maps a runKey to the forms that end with it, each by normalized form
// to its surface.
type nameRuns map[string]map[string]string

// add keeps the first surface of a form.
func (r nameRuns) add(surface string) {
	form := normalizeForFuzzy(surface)
	runs := wordRuns(form)
	if len(runs) == 0 {
		return
	}
	key := runKey(runs, len(runs)-1)
	if r[key] == nil {
		r[key] = make(map[string]string)
	}
	if _, ok := r[key][form]; !ok {
		r[key][form] = surface
	}
}

// runKey is the key of a form that ends with the run at last: this run and the
// one before, if the form has one.
func runKey(runs []string, last int) string {
	if last == 0 {
		return runs[0]
	}
	return runs[last-1] + " " + runs[last]
}

func (n *sessionNames) empty() bool { return n == nil || len(n.known) == 0 }

// surfaces returns the names, sorted.
func (n *sessionNames) surfaces() []string {
	if n.empty() {
		return nil
	}
	return slices.Sorted(maps.Keys(n.known))
}

// add records the surface form of a person.
func (n *sessionNames) add(surface string) {
	if _, ok := n.known[surface]; ok {
		return
	}
	// The form is a part of the source text, which it would keep in memory.
	surface = strings.Clone(surface)
	if n.known == nil {
		n.known = make(map[string]struct{})
		n.forms, n.words = make(nameRuns), make(nameRuns)
	}
	n.known[surface] = struct{}{}

	fields := strings.Fields(surface)
	if len(fields) > 1 {
		n.forms.add(surface)
	}
	for _, field := range fields {
		if isNameWord(field) {
			n.words.add(field)
		}
	}
}

// in returns the names and the words of names text may hold, by normalized
// form.
func (n *sessionNames) in(text string) (forms, words map[string]nameWord) {
	if n.empty() {
		return nil, nil
	}
	forms, words = make(map[string]nameWord), make(map[string]nameWord)
	runs := wordRuns(strings.ToLower(text))
	for i := range runs {
		// A form of one run is under this run alone, any other under two.
		for _, key := range []string{runs[i], runKey(runs, i)} {
			for form, surface := range n.forms[key] {
				forms[form] = nameWord{surface: surface}
			}
			for form, surface := range n.words[key] {
				words[form] = nameWord{surface: surface, capital: true}
			}
		}
	}
	return forms, words
}

// wordRuns splits text at every rune that is neither a letter nor a digit, as
// isWordBoundary does: an occurrence of a name holds whole runs.
func wordRuns(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
