package anonymizer

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/bornholm/go-anon/pkg/ner"
)

// Rapprochement des formes d'un même nom (Config.MergeNameVariants).
//
// Une personne citée « Erwan Kerjean » puis « Kerjean » porte un seul
// placeholder : le nom seul est une variante du nom complet. La règle est
// prudente : un mot de nom n'est rapproché que s'il n'appartient qu'à un seul
// nom complet connu. « Erwan Kerjean » et « Anne Kerjean » rendent « Kerjean »
// ambigu, et « Kerjean » seul garde alors son propre placeholder.

// nameOwner décrit le nom complet auquel appartient un mot de nom.
type nameOwner struct {
	// id identifie le nom complet par ses mots de nom : deux détections d'un
	// même nom qui ne diffèrent que par l'espacement (espace double ou
	// insécable, fréquents à l'extraction d'un PDF ou d'un DOCX) sont une
	// seule personne, et ne rendent pas le mot ambigu.
	id string
	// key est la forme normalisée du nom complet (clé du cache de cohérence).
	key string
	// canonical est la forme de surface du nom complet, celle que la
	// restitution rend pour toutes ses variantes.
	canonical string
	// surname : le mot est le dernier mot du nom complet.
	surname bool
	// ambiguous : le mot appartient à plusieurs noms complets distincts ; il
	// ne rapproche plus rien.
	ambiguous bool
	// carrierOnly : le mot vient d'une forme de plusieurs mots qui n'a qu'un
	// mot de nom (« Le Goff ») : elle porte le mot, et le rend ambigu face à
	// un autre nom (« Marie Le Goff »), mais n'est pas un nom complet auquel
	// rapprocher une variante.
	carrierOnly bool
}

// nameIndex associe un mot de nom normalisé au nom complet qui le porte.
type nameIndex map[string]nameOwner

// nameParticles sont les articles et particules qu'un nom porte parfois avec
// une majuscule (« Marie Le Goff », « Jean De La Fontaine », « Ludwig Van
// Beethoven »). Ce ne sont pas des mots de nom : un « Le » isolé ne désigne
// personne, et le rapprocher d'une personne, ou le remplacer partout dans le
// texte, masquerait un article.
var nameParticles = map[string]bool{
	"le": true, "la": true, "les": true, "l": true,
	"de": true, "du": true, "des": true, "d": true,
	"van": true, "von": true, "der": true, "den": true, "ter": true,
	"da": true, "di": true, "do": true, "dos": true, "das": true,
	"del": true, "della": true, "y": true,
}

// nameWords découpe un nom complet en mots de nom normalisés : ceux qui
// commencent par une majuscule, débarrassés de la ponctuation qui les entoure.
// Les particules (nameParticles), même capitalisées, et les mots en minuscules
// sont ignorés. Le dernier mot retenu est le nom de famille.
func nameWords(fullName string) []string {
	var words []string
	for _, tok := range strings.Fields(fullName) {
		tok = strings.TrimFunc(tok, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
		runes := []rune(tok)
		if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
			continue
		}
		word := normalizeForFuzzy(tok)
		if nameParticles[word] {
			continue
		}
		words = append(words, word)
	}
	return words
}

// singleNameWord retourne le mot de nom normalisé d'une PER d'un seul mot, et
// s'il en est une. La casse est libre : « kerjean » et « KERJEAN » sont des
// variantes de « Kerjean ».
func singleNameWord(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) != 1 {
		return "", false
	}
	word := strings.TrimFunc(fields[0], func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if word == "" {
		return "", false
	}
	return normalizeForFuzzy(word), true
}

// carriesName indique si text porte des mots de nom pour l'index : une forme
// de plusieurs mots avec au moins un mot de nom. Un nom complet (« Erwan
// Kerjean ») en est une, mais aussi un nom composé à particule (« Le Goff »),
// qui ne compte qu'un mot de nom une fois la particule écartée.
func carriesName(text string) bool {
	return len(strings.Fields(text)) >= 2 && len(nameWords(text)) >= 1
}

// add inscrit dans l'index les mots de nom d'une forme de plusieurs mots
// (carriesName). Un mot déjà porté par un autre nom (mots de nom différents)
// devient ambigu. Une forme qui n'a qu'un mot de nom (« Le Goff ») le porte
// sans en être le nom complet : elle compte pour l'ambiguïté, mais aucune
// variante ne lui est rapprochée.
func (ix nameIndex) add(fullName string) {
	if !carriesName(fullName) {
		return
	}
	words := nameWords(fullName)
	id := strings.Join(words, " ")
	key := normalizeForFuzzy(fullName)
	carrierOnly := len(words) < 2
	for i, w := range words {
		surname := i == len(words)-1
		owner, seen := ix[w]
		switch {
		case !seen:
			ix[w] = nameOwner{id: id, key: key, canonical: fullName, surname: surname, carrierOnly: carrierOnly}
		case owner.ambiguous:
		case owner.id != id:
			ix[w] = nameOwner{ambiguous: true}
		case surname && !owner.surname:
			// « Martin Martin » : le mot est aussi nom de famille.
			owner.surname = true
			ix[w] = owner
		}
	}
}

// lookup retourne le nom complet dont word est une variante rapprochable :
// non ambigu, et nom de famille sauf si firstNames.
func (ix nameIndex) lookup(word string, firstNames bool) (nameOwner, bool) {
	owner, ok := ix[word]
	if !ok || owner.ambiguous || owner.carrierOnly {
		return nameOwner{}, false
	}
	if !owner.surname && !firstNames {
		return nameOwner{}, false
	}
	return owner, true
}

// perNameIndex construit l'index des mots de nom à partir des PER de plusieurs
// mots de entities. skip écarte une forme de surface (secret).
func perNameIndex(entities []ner.Entity, skip func(string) bool) nameIndex {
	ix := make(nameIndex)
	for _, ent := range entities {
		if ent.Type != ner.TypePER || (skip != nil && skip(ent.Text)) {
			continue
		}
		ix.add(ent.Text)
	}
	return ix
}

// mergeNames indique si l'appel rapproche les variantes de nom : l'option, et
// une stratégie à placeholder indexé dont le cache de cohérence est actif.
// Sous Hash, le pseudonyme est une empreinte de la forme de surface : le
// rapprochement en changerait la valeur, il n'y est donc pas appliqué.
func (a *Anonymizer) mergeNames() bool {
	return a.config.MergeNameVariants &&
		a.config.ConsistentMap &&
		(a.config.Strategy == TagReplace || a.config.Strategy == Consistent)
}

// PrimeNames inscrit dans la session les noms complets (PER de plusieurs mots)
// de entities, sans leur attribuer de placeholder. Un appelant qui anonymise
// plusieurs segments les détecte d'abord tous (Anonymizer.Detect), amorce la
// session, puis anonymise : un nom seul rencontré avant son nom complet est
// alors rapproché lui aussi.
//
// La session ne connaît pas la configuration de l'anonymiseur : PrimeNames
// retient toujours les noms, et seul le rapprochement dépend de
// Config.MergeNameVariants. Les noms retenus sont des données personnelles :
// ils restent dans la session jusqu'à Close() et figurent dans son
// SessionState, qui passe alors en version 3. N'amorcer donc que la session
// d'un anonymiseur qui rapproche les noms. Les formes de surface qui sont des
// secrets de la session sont ignorées.
//
// Avec SetMaxEntities, la table des noms est bornée au même plafond que le
// mapping : si les nouveaux noms le dépassaient, PrimeNames retourne
// ErrSessionFull sans en retenir aucun.
func (s *Session) PrimeNames(entities []ner.Entity) error {
	if s.closed {
		return ErrSessionClosed
	}
	var fresh []string
	for _, ent := range entities {
		if ent.Type != ner.TypePER || s.hasSecret(ent.Text) || !carriesName(ent.Text) {
			continue
		}
		fresh = append(fresh, ent.Text)
	}
	if err := s.checkNamesCap(fresh); err != nil {
		return err
	}
	for _, name := range fresh {
		s.addName(name)
	}
	return nil
}

// nameKey est la clé d'un nom complet dans la table de la session : ses mots
// de nom, pour qu'un espacement différent ne le compte pas deux fois.
func nameKey(fullName string) string {
	return strings.Join(nameWords(fullName), " ")
}

// newNames compte les noms de names que la session ne retient pas encore,
// chacun une fois.
func (s *Session) newNames(names []string) int {
	seen := make(map[string]bool, len(names))
	n := 0
	for _, name := range names {
		key := nameKey(name)
		if _, ok := s.names[key]; ok || seen[key] {
			continue
		}
		seen[key] = true
		n++
	}
	return n
}

// checkNamesCap retourne ErrSessionFull si retenir names ferait dépasser à la
// table des noms le plafond de la session (SetMaxEntities).
func (s *Session) checkNamesCap(names []string) error {
	if s.maxEntities <= 0 {
		return nil
	}
	if projected := len(s.names) + s.newNames(names); projected > s.maxEntities {
		return fmt.Errorf("%w : %d noms > %d", ErrSessionFull, projected, s.maxEntities)
	}
	return nil
}

// addName retient un nom complet dans la session, une fois par nom (nameKey).
func (s *Session) addName(fullName string) {
	key := nameKey(fullName)
	if _, ok := s.names[key]; ok {
		return
	}
	// Clonée : la forme est une sous-chaîne du texte source.
	s.names[key] = strings.Clone(fullName)
}

// nameVariants retourne, pour chaque PER d'un seul mot de entities qui est une
// variante rapprochable, le nom complet dont elle prend le placeholder, indexé
// par sa forme normalisée. nil sans MergeNameVariants.
//
// L'index réunit les noms complets de la session (vus ou amorcés) et ceux de
// l'appel : un homonyme d'un segment précédent rend le mot ambigu ici aussi.
// Une forme que la session a déjà placée pour elle-même (présente au cache
// de cohérence) garde son placeholder : le texte déjà rendu ne change pas.
func (a *Anonymizer) nameVariants(entities []ner.Entity, isSecret func(string) bool, cache map[string]string, params *anonymizeParams) map[string]nameOwner {
	if !a.mergeNames() {
		return nil
	}
	ix := make(nameIndex)
	if params.session != nil {
		for _, name := range params.session.names {
			if !isSecret(name) {
				ix.add(name)
			}
		}
	}
	for _, ent := range entities {
		if ent.Type == ner.TypePER && !isSecret(ent.Text) {
			ix.add(ent.Text)
		}
	}
	var variants map[string]nameOwner
	for _, ent := range entities {
		if ent.Type != ner.TypePER || isSecret(ent.Text) {
			continue
		}
		word, ok := singleNameWord(ent.Text)
		if !ok {
			continue
		}
		key := normalizeForFuzzy(ent.Text)
		if _, placed := cache[key]; placed {
			continue
		}
		owner, ok := ix.lookup(word, a.config.MergeFirstNames)
		if !ok || isSecret(owner.canonical) {
			continue
		}
		if variants == nil {
			variants = make(map[string]nameOwner)
		}
		variants[key] = owner
	}
	return variants
}

// variantReplacement retourne le placeholder du nom complet owner, pour sa
// variante ent : celui du cache de cohérence, ou un nouveau, tiré comme pour
// le nom complet lui-même (même index sous WithIndexKey). "" si le placeholder
// du nom complet est celui d'un secret : la variante n'est alors pas
// rapprochée.
func (a *Anonymizer) variantReplacement(ent ner.Entity, owner nameOwner, counters map[ner.EntityType]int, cache map[string]string, secrets map[string]bool, result *Result, params *anonymizeParams) (string, error) {
	if placeholder, ok := cache[owner.key]; ok {
		if a.holdsSecret(placeholder, secrets, result, params) {
			return "", nil
		}
		return placeholder, nil
	}
	canonical := ent
	canonical.Text = owner.canonical
	var (
		placeholder string
		err         error
	)
	if a.keyedIndexes(canonical, params) {
		placeholder, err = a.keyedReplacement(canonical, params, result.Mapping)
	} else {
		placeholder, err = a.sequentialReplacement(canonical, counters, params, result.Mapping)
	}
	if err != nil {
		return "", err
	}
	// Clé clonée : elle peut être une sous-chaîne du texte source.
	cache[strings.Clone(owner.key)] = placeholder
	return placeholder, nil
}

// mapping retourne la table placeholder → valeur de la session. Sûr sur une
// session nil.
func (s *Session) mapping() map[string]string {
	if s == nil {
		return nil
	}
	return s.Mapping
}

// originalToPlaceholder retourne la table forme → placeholder de la session.
// Sûr sur une session nil.
func (s *Session) originalToPlaceholder() map[string]string {
	if s == nil {
		return nil
	}
	return s.OriginalToPlaceholder
}
