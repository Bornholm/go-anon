package anonymizer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/ner"
)

// anonymizeTurns anonymizes each text in the session, the recognizer finding
// only the names of detected at the same index.
func anonymizeTurns(t *testing.T, sess *Session, config Config, texts []string, detected [][]string, opts ...AnonymizeOption) []string {
	t.Helper()
	out := make([]string, len(texts))
	for i, text := range texts {
		result, err := New(detecting(text, detected[i]...), config).
			Anonymize(context.Background(), text, append(opts, WithSession(sess))...)
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		out[i] = result.Text
	}
	return out
}

func TestSessionNames_MissedInALaterText(t *testing.T) {
	cases := []struct {
		name     string
		texts    []string
		detected [][]string
		want     []string
	}{
		{
			name:     "a surname alone is handled as if detected",
			texts:    []string{"Marie Dupont a signé.", "Il faut que Dupont rappelle.", "DUPONT confirme."},
			detected: [][]string{{"Marie Dupont"}, nil, nil},
			want:     []string{"[PERSON_1] a signé.", "Il faut que [PERSON_2] rappelle.", "[PERSON_2] confirme."},
		},
		{
			name:     "a full name takes its placeholder back whatever its case",
			texts:    []string{"Marie Dupont a signé.", "marie dupont rappelle."},
			detected: [][]string{{"Marie Dupont"}, nil},
			want:     []string{"[PERSON_1] a signé.", "[PERSON_1] rappelle."},
		},
		{
			name:     "a name of one word",
			texts:    []string{"Kerjean a signé.", "Kerjean rappelle."},
			detected: [][]string{{"Kerjean"}, nil},
			want:     []string{"[PERSON_1] a signé.", "[PERSON_1] rappelle."},
		},
		{
			name:     "a common word in lowercase stays",
			texts:    []string{"Marie Petit a signé.", "Un petit dossier, le petit."},
			detected: [][]string{{"Marie Petit"}, nil},
			want:     []string{"[PERSON_1] a signé.", "Un petit dossier, le petit."},
		},
		{
			name:     "particles stay",
			texts:    []string{"Marie Le Goff a signé.", "Le dossier est clos."},
			detected: [][]string{{"Marie Le Goff"}, nil},
			want:     []string{"[PERSON_1] a signé.", "Le dossier est clos."},
		},
		{
			name:     "a full name of the session wins over a word of the text",
			texts:    []string{"Marie Dupont a signé.", "Marie Kerjean a vu Marie Dupont."},
			detected: [][]string{{"Marie Dupont"}, {"Marie Kerjean"}},
			want:     []string{"[PERSON_1] a signé.", "[PERSON_2] a vu [PERSON_1]."},
		},
		{
			name:     "apostrophes and hyphens",
			texts:    []string{"Anne O'Brien et Jean-Luc Le-Bihan.", "O'Brien puis Le-Bihan, Jean-Luc et jean-luc le-bihan."},
			detected: [][]string{{"Anne O'Brien", "Jean-Luc Le-Bihan"}, nil},
			want:     []string{"[PERSON_1] et [PERSON_2].", "[PERSON_3] puis [PERSON_4], [PERSON_5] et [PERSON_2]."},
		},
		{
			name:     "only inside word boundaries",
			texts:    []string{"Marie Dupont a signé.", "Dupontel et Mariette passent."},
			detected: [][]string{{"Marie Dupont"}, nil},
			want:     []string{"[PERSON_1] a signé.", "Dupontel et Mariette passent."},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sess := NewSession()
			got := anonymizeTurns(t, sess, Config{Strategy: TagReplace, ConsistentMap: true}, c.texts, c.detected)
			for i := range got {
				if want := expandPH(sess.Nonce(), c.want[i]); got[i] != want {
					t.Errorf("turn %d\ngot  %q\nwant %q", i, got[i], want)
				}
			}
		})
	}
}

func TestSessionNames_RoundTrip(t *testing.T) {
	sess := NewSession()
	texts := []string{"Marie Dupont a signé.", "Il faut que Dupont rappelle Marie Dupont."}
	got := anonymizeTurns(t, sess, Config{Strategy: TagReplace, ConsistentMap: true}, texts, [][]string{{"Marie Dupont"}, nil}, WithStrictVerification())
	for i := range got {
		if back, _ := Deanonymize(got[i], sess.Mapping); back != texts[i] {
			t.Errorf("restored %q, want %q", back, texts[i])
		}
	}
}

func TestSessionNames_SurviveTheState(t *testing.T) {
	sess := NewSession()
	config := Config{Strategy: TagReplace, ConsistentMap: true}
	anonymizeTurns(t, sess, config, []string{"Marie Dupont a signé."}, [][]string{{"Marie Dupont"}})

	raw, err := json.Marshal(sess.State())
	if err != nil {
		t.Fatal(err)
	}
	var state SessionState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	restored, err := NewSessionFromState(state)
	if err != nil {
		t.Fatal(err)
	}
	got := anonymizeTurns(t, restored, config, []string{"Dupont rappelle."}, [][]string{nil})
	if want := expandPH(sess.Nonce(), "[PERSON_2] rappelle."); got[0] != want {
		t.Errorf("got %q, want %q", got[0], want)
	}

	// A name absent from the mapping is not one of the session.
	state.Names = append(state.Names, "Paul Kerjean")
	if restored, err = NewSessionFromState(state); err != nil {
		t.Fatal(err)
	}
	if names := restored.State().Names; len(names) != 1 {
		t.Errorf("names %q, want the one of the mapping", names)
	}
}

func TestSessionNames_RedactKeepsNone(t *testing.T) {
	sess := NewSession()
	anonymizeTurns(t, sess, Config{Strategy: Redact, ConsistentMap: true}, []string{"Marie Dupont a signé."}, [][]string{{"Marie Dupont"}})
	if names := sess.State().Names; len(names) != 0 {
		t.Errorf("redact left names in the session: %q", names)
	}
}

func TestSessionNames_NeverASecret(t *testing.T) {
	text := "Dupont Secret"
	rec := &mockRecognizer{entities: []ner.Entity{
		{Text: text, Type: ner.TypePER, Start: 0, End: len(text), Confidence: 1},
		{Text: text, Type: ner.TypeSecret, Start: 0, End: len(text), Confidence: 1},
	}}
	for _, expose := range []bool{false, true} {
		sess := NewSession()
		if _, err := New(rec, Config{Strategy: TagReplace, ConsistentMap: true}).
			Anonymize(context.Background(), text, WithSession(sess), WithReversibleSecrets(), WithExposeSecrets(expose)); err != nil {
			t.Fatal(err)
		}
		if names := sess.State().Names; len(names) != 0 {
			t.Errorf("expose=%v: a secret is a name of the session: %q", expose, names)
		}
	}
}

// A name found in a later text is numbered as one the recognizer returned,
// whatever the configuration.
func TestSessionNames_NumberedAsDetected(t *testing.T) {
	texts := []string{"Marie Dupont a signé.", "Marie Dupont rappelle."}
	key := []AnonymizeOption{WithIndexKey(HashKey(strings.Repeat("k", 32)))}
	for name, c := range map[string]struct {
		consistent bool
		opts       []AnonymizeOption
		same       bool // the second text takes the placeholder of the first
	}{
		"default config":    {},
		"consistent map":    {consistent: true, same: true},
		"with an index key": {opts: key, same: true},
	} {
		t.Run(name, func(t *testing.T) {
			config := Config{Strategy: TagReplace, ConsistentMap: c.consistent}
			state := SessionState{Version: 1, Nonce: "abcdef"}
			run := func(second []string) []string {
				sess, err := NewSessionFromState(state)
				if err != nil {
					t.Fatal(err)
				}
				got := anonymizeTurns(t, sess, config, texts, [][]string{{"Marie Dupont"}, second}, c.opts...)
				for i := range got {
					if back, _ := Deanonymize(got[i], sess.Mapping); back != texts[i] {
						t.Errorf("restored %q, want %q", back, texts[i])
					}
				}
				return got
			}
			missed, detected := run(nil), run([]string{"Marie Dupont"})
			if missed[1] != detected[1] {
				t.Errorf("missed gives %q, detected %q", missed[1], detected[1])
			}
			first, _, _ := strings.Cut(missed[0], " ")
			second, _, _ := strings.Cut(missed[1], " ")
			if (first == second) != c.same {
				t.Errorf("placeholders %q then %q, want same=%v", first, second, c.same)
			}
		})
	}
}

func BenchmarkSessionNames(b *testing.B) {
	suffix := func(i int) string {
		return string([]rune{rune('a' + i%26), rune('a' + i/26%26), rune('a' + i/676%26)})
	}
	for name, c := range map[string]struct {
		person func(i int) string
		text   string
	}{
		"distinct surnames": {func(i int) string { return "Marie Du" + suffix(i) + suffix(i/17576) }, "Il faut que Marie Duaaaaaa rappelle le service demain. "},
		"one surname":       {func(i int) string { return "Ma" + suffix(i) + suffix(i/17576) + " Martin" }, "Il faut que Maaaaaaa Martin rappelle le service demain. "},
	} {
		b.Run(name, func(b *testing.B) {
			sess := NewSession()
			for i := range 20000 {
				sess.names.add(c.person(i))
			}
			anon := New(&mockRecognizer{}, Config{Strategy: TagReplace, ConsistentMap: true})
			text := strings.Repeat(c.text, 20)
			for b.Loop() {
				if _, err := anon.Anonymize(context.Background(), text, WithSession(sess)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
