package ner

import "testing"

func TestOrganizationReclassifyFilter(t *testing.T) {
	cases := []struct {
		text string
		in   EntityType
		want EntityType
	}{
		{"Menuiserie Kerjean", TypePER, TypeORG},
		{"menuiserie Kerjean", TypePER, TypeORG},
		{"Établissements Le Goff", TypePER, TypeORG},
		{"Garage Le Goff", TypePER, TypeORG},
		{"Kerjean SARL", TypePER, TypeORG},
		{"S.A.R.L. Kerjean", TypePER, TypeORG},
		{"SCI Le Goff", TypePER, TypeORG},
		// Pas de préfixe ni de forme juridique : inchangé.
		{"Erwan Kerjean", TypePER, TypePER},
		// « Sa » n'est pas la forme juridique « SA ».
		{"Paulo Sa", TypePER, TypePER},
		// Le préfixe ne compte qu'en tête.
		{"Erwan Garage", TypePER, TypePER},
		// Un seul mot : inchangé.
		{"Menuiserie", TypePER, TypePER},
		// Seules les PER sont reclassées.
		{"Garage Le Goff", TypeLOC, TypeLOC},
	}
	filter := OrganizationReclassifyFilter(DefaultOrganizationPrefixes(), DefaultLegalForms())
	for _, c := range cases {
		in := []Entity{{Text: c.text, Type: c.in, Start: 0, End: len(c.text), Confidence: 0.4}}
		got := filter(c.text, in)
		if len(got) != 1 || got[0].Type != c.want {
			t.Errorf("%q (%s) : %v, want %s", c.text, c.in, got, c.want)
			continue
		}
		if got[0].Text != c.text || got[0].Start != 0 || got[0].End != len(c.text) || got[0].Confidence != 0.4 {
			t.Errorf("%q : span, forme ou confiance modifiés : %+v", c.text, got[0])
		}
	}
}
