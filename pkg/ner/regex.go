package ner

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// RegexPattern associe une expression régulière compilée à un type d'entité.
// Re doit être pré-compilé par l'appelant (regexp.MustCompile ou regexp.Compile).
// Confidence à 0 est interprété comme 1.0.
// Submatch indique quel groupe capturant utiliser comme span de l'entité :
// 0 (défaut) = match complet, 1 = premier groupe capturant, etc.
//
// Validate, si non nil, est appelée sur le texte du span retenu ; un retour
// false écarte le match sans qu'il occupe la zone couverte, laissant les
// patterns suivants la chance de la revendiquer. Sert aux identifiants à clé
// de contrôle (cf. pkg/checksum), dont la seule forme est très peu
// discriminante : une regex IBAN capture aussi les numéros de TVA
// intracommunautaire, une regex SIREN toute suite de neuf chiffres.
//
// Quand Validate écarte un span qui contient des espaces, le filtre le
// réessaie raccourci, en retirant un à un ses derniers groupes : une regex
// d'IBAN, dont la longueur dépend du pays, prend aussi le mot court qui suit
// (« BE68 5390 0754 7034 2024 »), et la clé n'est juste que sans lui.
//
// Accept, si non nil, reçoit le texte entier et les bornes du span retenu,
// pour juger ce qui l'entoure : le moteur d'expressions de Go n'a pas
// d'assertion avant ou arrière. Un retour false écarte le match, comme
// Validate. Sert à refuser quatre nombres pris au milieu d'une suite plus
// longue (« 06.12.34.56 » dans un téléphone, le début d'un OID).
type RegexPattern struct {
	Re         *regexp.Regexp
	EntityType EntityType
	Confidence float64
	Submatch   int
	Validate   func(string) bool
	Accept     func(text string, start, end int) bool
}

// shorten retire un à un les derniers groupes d'un span, séparés par des
// espaces, jusqu'à ce que validate l'accepte. Il retourne la nouvelle fin du
// span, ou -1 si aucun préfixe ne convient.
func shorten(text string, start, end int, validate func(string) bool) int {
	for {
		cut := strings.LastIndexFunc(text[start:end], unicode.IsSpace)
		if cut <= 0 {
			return -1
		}
		end = start + len(strings.TrimRightFunc(text[start:start+cut], unicode.IsSpace))
		if end <= start {
			return -1
		}
		if validate(text[start:end]) {
			return end
		}
	}
}

// RegexEntityFilter retourne un EntityFilter qui injecte des entités détectées
// par expressions régulières. Le texte original est fourni par le filtre.
//
// Entre deux patterns, le premier gagne : un span retenu n'est plus disputé.
//
// Face aux entités déjà présentes (celles du modèle, ou d'un filtre
// précédent), un match qu'elles couvrent en entier est écarté : il est déjà
// masqué, sous leur type. Un match qu'elles ne couvrent qu'en partie est
// retenu en entier, et ces entités lui cèdent ce qu'elles avaient en commun :
// celles qu'il contient disparaissent, celles qui débordent sont raccourcies.
// Un modèle qui ne masque qu'un groupe de chiffres d'un SIRET, ou le prénom
// d'une adresse électronique, laissait sinon le reste lisible, l'expression
// qui l'aurait masqué étant écartée pour chevauchement.
func RegexEntityFilter(patterns []RegexPattern) EntityFilter {
	return func(text string, entities []Entity) []Entity {
		if len(patterns) == 0 || text == "" {
			return entities
		}

		// existing : ce que couvrent les entités reçues ; claimed : ce que
		// les patterns de ce filtre ont déjà retenu.
		existing := make([]bool, len(text))
		for _, e := range entities {
			for i := max(e.Start, 0); i < e.End && i < len(existing); i++ {
				existing[i] = true
			}
		}
		claimed := make([]bool, len(text))
		ceded := false // une entité reçue a dû céder une partie de son span

		var newEntities []Entity
		for _, p := range patterns {
			conf := p.Confidence
			if conf == 0 {
				conf = 1.0
			}
			for _, m := range p.Re.FindAllStringSubmatchIndex(text, -1) {
				var start, end int
				if p.Submatch > 0 && p.Submatch*2+1 < len(m) && m[p.Submatch*2] >= 0 {
					start, end = m[p.Submatch*2], m[p.Submatch*2+1]
				} else {
					start, end = m[0], m[1]
				}
				if anyMarked(claimed, start, end) {
					continue
				}
				// La validation intervient après la sélection du span et avant
				// le marquage de la zone : un match rejeté ne masque pas les
				// patterns suivants (un numéro de TVA écarté par la clé IBAN
				// reste candidat pour un pattern moins spécifique).
				if p.Validate != nil && !p.Validate(text[start:end]) {
					if end = shorten(text, start, end, p.Validate); end < 0 {
						continue
					}
				}
				if p.Accept != nil && !p.Accept(text, start, end) {
					continue
				}
				if allMarked(existing, start, end) {
					continue
				}
				ceded = ceded || anyMarked(existing, start, end)
				for i := start; i < end && i < len(claimed); i++ {
					claimed[i] = true
				}
				newEntities = append(newEntities, Entity{
					Text:       text[start:end],
					Type:       p.EntityType,
					Start:      start,
					End:        end,
					Confidence: conf,
				})
			}
		}

		if len(newEntities) == 0 {
			return entities
		}
		result := make([]Entity, 0, len(entities)+len(newEntities))
		if ceded {
			for _, e := range entities {
				result = append(result, cede(text, e, claimed)...)
			}
		} else {
			result = append(result, entities...)
		}
		result = append(result, newEntities...)
		sort.Slice(result, func(i, j int) bool {
			return result[i].Start < result[j].Start
		})
		return result
	}
}

// anyMarked dit si un octet au moins de [start, end) est marqué.
func anyMarked(marks []bool, start, end int) bool {
	for i := max(start, 0); i < end && i < len(marks); i++ {
		if marks[i] {
			return true
		}
	}
	return false
}

// allMarked dit si tous les octets de [start, end) sont marqués.
func allMarked(marks []bool, start, end int) bool {
	for i := max(start, 0); i < end && i < len(marks); i++ {
		if !marks[i] {
			return false
		}
	}
	return true
}

// cede retourne ce qui reste d'une entité une fois retirés les octets retenus
// par les patterns : rien si elle y est tout entière, sinon ses morceaux,
// espaces de bord ôtés, avec son type et sa confiance.
func cede(text string, e Entity, claimed []bool) []Entity {
	if e.Start < 0 || e.End > len(text) || !anyMarked(claimed, e.Start, e.End) {
		return []Entity{e}
	}
	var parts []Entity
	for i := e.Start; i < e.End; {
		if claimed[i] {
			i++
			continue
		}
		j := i
		for j < e.End && !claimed[j] {
			j++
		}
		piece := text[i:j]
		left := len(piece) - len(strings.TrimLeftFunc(piece, unicode.IsSpace))
		piece = strings.TrimFunc(piece, unicode.IsSpace)
		if piece != "" {
			part := e
			part.Start, part.End, part.Text = i+left, i+left+len(piece), piece
			parts = append(parts, part)
		}
		i = j
	}
	return parts
}

// WithRegexPatterns ajoute une passe de détection par expressions régulières
// après les filtres NER existants. Les patterns sont appliqués dans l'ordre fourni.
func WithRegexPatterns(patterns ...RegexPattern) RecognizerOption {
	return func(rec *Recognizer) error {
		rec.postFilters = append(rec.postFilters, RegexEntityFilter(patterns))
		return nil
	}
}

// WithBuiltinRegexPatterns active les patterns intégrés (BuiltinRegexPatterns) :
// EMAIL, IPV4, IPV6, IBAN, VAT, NIR, CARD, SIRET, SIREN, PHONE, LICENSE_PLATE,
// et les identifiants à libellé BIRTHDATE, HEALTH_ID, ID_DOCUMENT, CASE_NUMBER.
func WithBuiltinRegexPatterns() RecognizerOption {
	return WithRegexPatterns(BuiltinRegexPatterns...)
}
