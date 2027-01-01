package anonymizer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/ner"
)

// detecting returns a recognizer that finds the given names in text, in order,
// and misses every other occurrence.
func detecting(text string, names ...string) *mockRecognizer {
	var entities []ner.Entity
	pos := 0
	for _, name := range names {
		start := pos + strings.Index(text[pos:], name)
		pos = start + len(name)
		entities = append(entities, ner.Entity{Text: name, Type: ner.TypePER, Start: start, End: pos, Confidence: 1})
	}
	return &mockRecognizer{entities: entities}
}

func TestConsistencyPass_NameWords(t *testing.T) {
	cases := []struct {
		name, text string
		detected   []string
		want       string
		restored   string // text when empty
	}{
		{
			name:     "a surname two people share gets its own placeholder",
			text:     "Marie Dupont et Paul Dupont ont signé. Dupont rappelle, DUPONT confirme.",
			detected: []string{"Marie Dupont", "Paul Dupont"},
			want:     "[PERSON_1] et [PERSON_2] ont signé. [PERSON_3] rappelle, [PERSON_3] confirme.",
			restored: "Marie Dupont et Paul Dupont ont signé. Dupont rappelle, Dupont confirme.",
		},
		{
			name:     "a name cited twice is one person",
			text:     "Marie Dupont a signé. Marie Dupont part. Dupont rappelle.",
			detected: []string{"Marie Dupont", "Marie Dupont"},
			want:     "[PERSON_1] a signé. [PERSON_1] part. [PERSON_1] rappelle.",
			restored: "Marie Dupont a signé. Marie Dupont part. Marie Dupont rappelle.",
		},
		{
			name:     "a first name two people share",
			text:     "Marie Dupont et Marie Kerjean ont signé. Marie rappelle.",
			detected: []string{"Marie Dupont", "Marie Kerjean"},
			want:     "[PERSON_1] et [PERSON_2] ont signé. [PERSON_3] rappelle.",
		},
		{
			name:     "shared words are numbered in the order of the text",
			text:     "Marie Dupont, Paul Dupont, Anne Kerjean et Luc Kerjean. Kerjean puis Dupont.",
			detected: []string{"Marie Dupont", "Paul Dupont", "Anne Kerjean", "Luc Kerjean"},
			want:     "[PERSON_1], [PERSON_2], [PERSON_3] et [PERSON_4]. [PERSON_5] puis [PERSON_6].",
		},
		{
			name:     "a full name missed elsewhere stays in one piece",
			text:     "Marie Dupont et Paul Dupont ont signé. Marie Dupont rappelle.",
			detected: []string{"Marie Dupont", "Paul Dupont"},
			want:     "[PERSON_1] et [PERSON_2] ont signé. [PERSON_1] rappelle.",
		},
		{
			name:     "particles and initials are left alone",
			text:     "Marie Le Goff et Paul Le Goff ont vu le dossier J de J Kerjean et J Martin. Goff rappelle.",
			detected: []string{"Marie Le Goff", "Paul Le Goff", "J Kerjean", "J Martin"},
			want:     "[PERSON_1] et [PERSON_2] ont vu le dossier J de [PERSON_3] et [PERSON_4]. [PERSON_5] rappelle.",
		},
		{
			name:     "a shared word absent from the text takes no number",
			text:     "Marie Dupont et Paul Dupont ont signé.",
			detected: []string{"Marie Dupont", "Paul Dupont"},
			want:     "[PERSON_1] et [PERSON_2] ont signé.",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			anon := New(detecting(c.text, c.detected...), Config{Strategy: TagReplace, ConsistentMap: true})
			sess := NewSession()
			result, err := anon.Anonymize(context.Background(), c.text, WithSession(sess), WithStrictVerification())
			if err != nil {
				t.Fatalf("Anonymize: %v", err)
			}
			if want := expandPH(sess.Nonce(), c.want); result.Text != want {
				t.Errorf("got  %q\nwant %q", result.Text, want)
			}
			restored := c.restored
			if restored == "" {
				restored = c.text
			}
			if got, _ := Deanonymize(result.Text, sess.Mapping); got != restored {
				t.Errorf("restored %q\nwant     %q", got, restored)
			}
		})
	}
}

func TestConsistencyPass_SharedWordKeepsItsPlaceholderInTheSession(t *testing.T) {
	text := "Marie Dupont et Paul Dupont ont signé. Dupont rappelle."
	sess := NewSession()
	config := Config{Strategy: TagReplace, ConsistentMap: true}
	first, err := New(detecting(text, "Marie Dupont", "Paul Dupont"), config).Anonymize(context.Background(), text, WithSession(sess))
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(detecting("Dupont part.", "Dupont"), config).Anonymize(context.Background(), "Dupont part.", WithSession(sess))
	if err != nil {
		t.Fatal(err)
	}
	if want := expandPH(sess.Nonce(), "[PERSON_3] part."); second.Text != want {
		t.Errorf("got %q after %q, want %q", second.Text, first.Text, want)
	}
}

func TestConsistencyPass_SharedWordUnderEveryStrategy(t *testing.T) {
	text := "Marie Dupont et Paul Dupont ont signé. Dupont rappelle."
	custom := map[ner.EntityType]ReplacerFunc{
		ner.TypePER: func(_ ner.Entity, index int) string { return "<P" + strings.Repeat("+", index) + ">" },
	}
	for name, c := range map[string]struct {
		config Config
		opts   []AnonymizeOption
	}{
		"tag without consistency": {config: Config{Strategy: TagReplace}},
		"tag with an index key":   {Config{Strategy: TagReplace, ConsistentMap: true}, []AnonymizeOption{WithIndexKey(HashKey(strings.Repeat("k", 32)))}},
		"hash":                    {Config{Strategy: Hash, ConsistentMap: true}, []AnonymizeOption{WithHashKey(HashKey(strings.Repeat("k", 32)))}},
		"redact":                  {config: Config{Strategy: Redact, ConsistentMap: true}},
		"redact with a replacer":  {config: Config{Strategy: Redact, ConsistentMap: true, CustomReplacers: custom}},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := New(detecting(text, "Marie Dupont", "Paul Dupont"), c.config).Anonymize(context.Background(), text, c.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(result.Text, "Dupont") {
				t.Errorf("the surname is readable: %q", result.Text)
			}
			if c.config.Strategy == Redact && c.config.CustomReplacers == nil {
				if len(result.Mapping) != 0 {
					t.Errorf("redact kept a mapping: %v", result.Mapping)
				}
				return
			}
			if got, _ := Deanonymize(result.Text, result.Mapping); got != text {
				t.Errorf("restored %q, want %q", got, text)
			}
		})
	}
}

func TestConsistencyPass_SharedWordCountsInTheSessionCap(t *testing.T) {
	text := "Marie Dupont et Paul Dupont ont signé. Dupont rappelle."
	sess := NewSession()
	sess.SetMaxEntities(2)
	_, err := New(detecting(text, "Marie Dupont", "Paul Dupont"), Config{Strategy: TagReplace, ConsistentMap: true}).
		Anonymize(context.Background(), text, WithSession(sess))
	if !errors.Is(err, ErrSessionFull) {
		t.Fatalf("got %v, want ErrSessionFull", err)
	}
}

func TestConsistencyPass_RedactDrawsOneBlockPerOccurrence(t *testing.T) {
	const missed = 40
	for name, words := range map[string]string{
		"a shared word":           "Dupont",
		"a word of a single name": "Paul",
		"a full name":             "Marie Dupont",
	} {
		t.Run(name, func(t *testing.T) {
			text := "Marie Dupont et Paul Dupont : " + strings.Repeat(words+", ", missed)
			result, err := New(detecting(text, "Marie Dupont", "Paul Dupont"), Config{Strategy: Redact, ConsistentMap: true}).
				Anonymize(context.Background(), text)
			if err != nil {
				t.Fatal(err)
			}
			_, list, _ := strings.Cut(result.Text, " : ")
			blocks := strings.Split(strings.TrimSuffix(list, ", "), ", ")
			if len(blocks) != missed {
				t.Fatalf("got %d blocks, want %d: %q", len(blocks), missed, result.Text)
			}
			lengths := make(map[int]bool)
			for _, block := range blocks {
				if strings.Trim(block, redactChar) != "" {
					t.Fatalf("not a block: %q", block)
				}
				lengths[len(block)] = true
			}
			// Five lengths are possible: forty draws give a single one with
			// probability 5^-39.
			if len(lengths) < 2 {
				t.Errorf("every occurrence has the same length: %q", result.Text)
			}
		})
	}
}
