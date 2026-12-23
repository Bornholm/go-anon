package ner

import (
	"strings"
	"testing"
)

func TestSeparatorSplitFilter(t *testing.T) {
	text := "| Jean Dupont\tRennes | Daoulas | 9 mars |"
	start := 2
	span := "Jean Dupont\tRennes | Daoulas"
	in := []Entity{
		{Text: span, Type: TypePER, Start: start, End: start + len(span), Confidence: 0.8},
		{Text: "mars", Type: TypeMISC, Start: strings.Index(text, "mars"), End: strings.Index(text, "mars") + 4, Confidence: 0.5},
	}
	got := SeparatorSplitFilter()(text, in)
	want := []string{"Jean Dupont", "Rennes", "Daoulas", "mars"}
	if len(got) != len(want) {
		t.Fatalf("got %d entités %v, want %v", len(got), got, want)
	}
	for i, e := range got {
		if e.Text != want[i] {
			t.Errorf("entité %d : %q, want %q", i, e.Text, want[i])
		}
		if text[e.Start:e.End] != e.Text {
			t.Errorf("entité %q mal alignée : text[%d:%d] = %q", e.Text, e.Start, e.End, text[e.Start:e.End])
		}
	}
	if got[0].Type != TypePER || got[0].Confidence != 0.8 {
		t.Errorf("type ou confiance perdus : %+v", got[0])
	}
}

func TestSeparatorSplitFilter_DropsEmptyPieces(t *testing.T) {
	text := "Brest |\t| Quimper"
	got := SeparatorSplitFilter()(text, []Entity{{Text: text, Type: TypeLOC, Start: 0, End: len(text)}})
	if len(got) != 2 || got[0].Text != "Brest" || got[1].Text != "Quimper" {
		t.Errorf("got %v", got)
	}
}

// Une entité dont la forme n'est pas à ses offsets est gardée entière : des
// morceaux aux offsets dérivés d'une base fausse seraient écartés par
// l'anonymiseur et resteraient en clair.
func TestSeparatorSplitFilter_MisalignedEntityIsKeptWhole(t *testing.T) {
	text := "Contact : Jean Dupont\tRennes"
	e := Entity{Text: "Jean Dupont\tRennes", Type: TypePER, Start: 0, End: len("Jean Dupont\tRennes"), Confidence: 0.7}
	got := SeparatorSplitFilter()(text, []Entity{e})
	if len(got) != 1 || got[0] != e {
		t.Errorf("got %v, want l'entité intacte", got)
	}
}
