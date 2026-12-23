package ner

import (
	"slices"
	"strings"
	"unicode"
)

// DefaultOrganizationPrefixes retourne une copie de la liste des mots qui, en
// tête d'une PER, en font une raison sociale : « Menuiserie Kerjean »,
// « Garage Le Goff ». Comparés sans tenir compte de la casse. Les mots qui
// sont aussi des prénoms ou des noms de famille courants en sont exclus.
//
// La liste est une copie : la modifier ne change pas le comportement par
// défaut des autres Recognizer du processus. Pour une autre liste, la passer
// à OrganizationReclassifyFilter.
func DefaultOrganizationPrefixes() []string {
	return slices.Clone(defaultOrganizationPrefixes)
}

var defaultOrganizationPrefixes = []string{
	// Commerce et artisanat
	"atelier", "boucherie", "boulangerie", "brasserie", "café", "carrosserie",
	"charcuterie", "charpente", "charpentes", "couverture", "ébénisterie",
	"ebenisterie", "électricité", "electricite", "épicerie", "epicerie",
	"ferronnerie", "fromagerie", "garage", "imprimerie", "librairie",
	"maçonnerie", "maconnerie", "menuiserie", "pâtisserie", "patisserie",
	"plomberie", "poissonnerie", "quincaillerie", "serrurerie", "taxis",
	"transports", "traiteur",
	// Services et professions
	"agence", "cabinet", "clinique", "étude", "etude", "laboratoire",
	"pharmacie", "hôtel", "hotel", "restaurant",
	// Formes génériques
	"entreprise", "établissements", "etablissements", "ets", "groupe",
	"société", "societe",
}

// DefaultLegalForms retourne une copie de la liste des formes juridiques qui,
// n'importe où dans une PER, en font une organisation : « Kerjean SARL »,
// « SCI Le Goff ». Comparées en majuscules, points retirés (« S.A.R.L. » vaut
// « SARL ») ; un mot qui n'est pas entièrement en majuscules n'est pas une
// forme juridique (« Sa » n'est pas « SA »). Copie, comme
// DefaultOrganizationPrefixes.
func DefaultLegalForms() []string {
	return slices.Clone(defaultLegalForms)
}

var defaultLegalForms = []string{
	"SARL", "SAS", "SASU", "SA", "EURL", "SCI", "SNC", "SCOP", "SCP",
	"SELARL", "SELAS", "EARL", "GAEC", "EI", "EIRL",
}

// OrganizationReclassifyFilter reclasse en ORG une PER d'au moins deux mots
// dont le premier mot est dans prefixes ou dont un mot est une forme juridique
// de legalForms.
//
// Le CRF prend volontiers une raison sociale qui contient un nom de famille
// pour une personne : « Menuiserie Kerjean » en PER. L'erreur a un coût
// au-delà du type : le rapprochement des variantes de nom
// (anonymizer.Config.MergeNameVariants) voit alors deux personnes porter
// « Kerjean », juge le mot ambigu, et ne rapproche plus « Kerjean » seul
// d'« Erwan Kerjean ».
//
// Seul le type change : le span, la forme et la confiance sont conservés, et
// l'entité reste anonymisée. Une PER d'un seul mot n'est pas touchée.
func OrganizationReclassifyFilter(prefixes, legalForms []string) EntityFilter {
	prefixSet := make(map[string]bool, len(prefixes))
	for _, p := range prefixes {
		prefixSet[strings.ToLower(p)] = true
	}
	formSet := make(map[string]bool, len(legalForms))
	for _, f := range legalForms {
		formSet[strings.ToUpper(strings.ReplaceAll(f, ".", ""))] = true
	}
	return func(_ string, entities []Entity) []Entity {
		for i, e := range entities {
			if e.Type != TypePER {
				continue
			}
			words := orgWords(e.Text)
			if len(words) < 2 {
				continue
			}
			if prefixSet[strings.ToLower(words[0])] || hasLegalForm(words, formSet) {
				entities[i].Type = TypeORG
			}
		}
		return entities
	}
}

// WithOrganizationReclassify ajoute OrganizationReclassifyFilter avec les
// listes par défaut (DefaultOrganizationPrefixes, DefaultLegalForms). À placer
// après WithMergePass, qui peut produire la PER à reclasser en fusionnant deux
// fragments.
func WithOrganizationReclassify() RecognizerOption {
	return func(rec *Recognizer) error {
		rec.postFilters = append(rec.postFilters, OrganizationReclassifyFilter(defaultOrganizationPrefixes, defaultLegalForms))
		return nil
	}
}

// orgWords découpe text en mots débarrassés de la ponctuation de bord, points
// intérieurs conservés (« S.A.R.L. » donne « S.A.R.L »).
func orgWords(text string) []string {
	var words []string
	for _, tok := range strings.Fields(text) {
		tok = strings.TrimFunc(tok, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		if tok != "" {
			words = append(words, tok)
		}
	}
	return words
}

func hasLegalForm(words []string, forms map[string]bool) bool {
	for _, w := range words {
		w = strings.ReplaceAll(w, ".", "")
		if w == strings.ToUpper(w) && forms[w] {
			return true
		}
	}
	return false
}
