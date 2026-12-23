package anonymizer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/bornholm/go-anon/pkg/ner"
)

// Strategy définit le mode de remplacement d'une entité.
type Strategy int

const (
	TagReplace Strategy = iota // "John" → "[PERSON_1]"
	Redact                     // "John" → "██████" (longueur indépendante de l'entrée)
	Hash                       // "John" → "[PER_a1b2c3]"
	Consistent                 // même entity fuzzy → même placeholder
)

// Bornes par défaut de la longueur d'un bloc de caviardage (stratégie Redact).
//
// Un bloc dont la longueur reproduit celle de l'entité est un canal auxiliaire :
// « ██████ habite à ████ » divulgue le nombre de caractères de chaque forme de
// surface, ce qui suffit souvent à ré-identifier (croisement avec une liste de
// noms, un annuaire, un formulaire de longueur connue). La longueur est donc
// tirée indépendamment du texte source.
const (
	DefaultRedactMinRunes = 4
	DefaultRedactMaxRunes = 8
	// MaxRedactRunes plafonne la longueur configurable : au-delà, le caviardage
	// déforme la mise en page du document sans rien apporter.
	MaxRedactRunes = 64
)

// redactChar est le caractère de remplissage des blocs de caviardage.
const redactChar = "█"

// ErrInvalidRedactRange signale des bornes de caviardage incohérentes.
var ErrInvalidRedactRange = errors.New("anonymizer: bornes de caviardage invalides")

// AnonymizePass est une fonction de post-traitement appliquée après le
// remplacement principal des entités. Elle reçoit le texte original et le
// résultat courant, et retourne le texte mis à jour.
type AnonymizePass func(original string, result *Result) string

// Config configure l'anonymiseur.
type Config struct {
	Strategy        Strategy
	EntityTypes     []ner.EntityType // nil = toutes les entités
	ConsistentMap   bool
	CustomReplacers map[ner.EntityType]ReplacerFunc
	// Passes liste les passes de post-traitement appliquées dans l'ordre après
	// le remplacement des entités. nil déclenche les passes par défaut :
	// ConsistencyPass() puis SurnameCompletionPass().
	// Passer une slice vide désactive tout post-traitement.
	Passes []AnonymizePass

	// RedactMinRunes et RedactMaxRunes bornent la longueur d'un bloc de
	// caviardage (stratégie Redact), en caractères. Les deux à zéro = défauts
	// (DefaultRedactMinRunes..DefaultRedactMaxRunes) ; Min == Max = longueur
	// constante. La longueur ne dépend jamais de l'entité remplacée.
	RedactMinRunes int
	RedactMaxRunes int

	// MergeNameVariants donne à un nom de famille seul (« Kerjean ») le
	// placeholder du nom complet qui le porte (« Erwan Kerjean »), dans un
	// appel et dans toute une Session. Le mot ne rapproche rien s'il
	// appartient à plusieurs noms complets distincts (« Anne Kerjean »). La
	// restitution rend le nom complet. Ne s'applique qu'avec ConsistentMap et
	// les stratégies TagReplace et Consistent. Défaut : désactivé, chaque forme
	// de surface a son placeholder.
	MergeNameVariants bool
	// MergeFirstNames étend MergeNameVariants au prénom seul (« Erwan »). Un
	// prénom courant désigne plus souvent quelqu'un d'autre qu'un nom de
	// famille : l'option est distincte. Sans effet sans MergeNameVariants.
	MergeFirstNames bool
}

// ReplacerFunc permet un remplacement personnalisé.
// entity est l'entité détectée, index est le numéro séquentiel pour ce type.
type ReplacerFunc func(entity ner.Entity, index int) string

// Recognizer définit l'interface pour la reconnaissance d'entités. ctx est
// celui de l'appel : un recognizer lent (modèle à inférence coûteuse, file
// d'attente partagée) s'arrête quand l'appelant abandonne.
type Recognizer interface {
	Recognize(ctx context.Context, text string) ([]ner.Entity, error)
}

// Anonymizer anonymise les entités nommées dans un texte.
type Anonymizer struct {
	recognizer Recognizer
	config     Config
}

// Result contient le résultat de l'anonymisation.
type Result struct {
	Text                  string            // texte anonymisé
	Entities              []ner.Entity      // entités détectées
	Mapping               map[string]string // "[PERSON_1]" → "Jean Dupont"
	OriginalToPlaceholder map[string]string // "Jean Dupont" → "[PERSON_1]"
	// Verification est renseigné par WithVerification ; nil sinon. En mode
	// strict, le rapport voyage dans l'erreur, pas dans un Result.
	Verification *VerificationReport

	// secretSurfaces, le temps des passes : les formes de secret (de l'appel
	// ou de la session) que portent les entités, que ConsistencyPass ne
	// rapproche que par leur forme exacte.
	secretSurfaces map[string]bool
}

// New crée un nouvel Anonymizer. Si config.Passes est nil, les passes par
// défaut (ConsistencyPass + SurnameCompletionPass) sont activées.
func New(recognizer Recognizer, config Config) *Anonymizer {
	if config.Passes == nil {
		config.Passes = []AnonymizePass{ConsistencyPass(), SurnameCompletionPass()}
	}
	return &Anonymizer{
		recognizer: recognizer,
		config:     config,
	}
}

// Detect expose la détection sous-jacente, sans rien remplacer ni toucher à
// une session. Sert aux contrôles qui doivent repasser le recognizer sur une
// sortie déjà anonymisée — notamment la vérification au niveau document, qui
// recompose le texte pour retrouver les entités coupées par la segmentation.
//
// Un contexte déjà terminé renvoie son erreur sans appeler le recognizer.
func (a *Anonymizer) Detect(ctx context.Context, text string) ([]ner.Entity, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return a.recognizer.Recognize(ctx, text)
}

// Anonymize anonymise les entités dans le texte.
// Accepte des AnonymizeOption optionnelles, notamment WithSession pour partager
// l'état (compteurs, cache de cohérence) entre plusieurs appels.
//
// ctx est transmis au recognizer ; un contexte déjà terminé fait échouer
// l'appel avant la reconnaissance.
func (a *Anonymizer) Anonymize(ctx context.Context, text string, opts ...AnonymizeOption) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	params := &anonymizeParams{}
	for _, opt := range opts {
		opt(params)
	}
	if params.indexKeySet && a.indexedStrategy() {
		if err := params.indexKey.Validate(); err != nil {
			return nil, err
		}
	}

	var (
		counters        map[ner.EntityType]int
		consistentCache map[string]string
	)
	if params.session != nil {
		if params.session.closed {
			return nil, ErrSessionClosed
		}
		counters = params.session.counters
		consistentCache = params.session.consistentCache
		params.nonce = params.session.Nonce()
	} else {
		counters = make(map[ner.EntityType]int)
		consistentCache = make(map[string]string)
		params.nonce = newNonce()
	}

	if text == "" {
		return &Result{
			Text:                  text,
			Entities:              nil,
			Mapping:               make(map[string]string),
			OriginalToPlaceholder: make(map[string]string),
		}, nil
	}

	// sourceText conserve l'entrée telle que reçue : la vérification doit
	// pouvoir constater qu'elle contenait déjà un placeholder, y compris quand
	// WithEscapeCollisions vient de le neutraliser.
	sourceText := text

	// Un placeholder déjà présent dans la source corromprait le round-trip :
	// Deanonymize restaurerait du texte qui n'a jamais été anonymisé.
	text, err := checkPlaceholderCollisions(text, params)
	if err != nil {
		return nil, err
	}

	entities, err := a.Detect(ctx, text)
	if err != nil {
		return nil, fmt.Errorf("recognition failed: %w", err)
	}

	if a.config.EntityTypes != nil {
		entities = filterByType(entities, a.config.EntityTypes)
	}

	entities = reconcileEntities(entities, params.extraEntities, text)

	result := &Result{
		Text:                  text,
		Entities:              entities,
		Mapping:               make(map[string]string),
		OriginalToPlaceholder: make(map[string]string),
	}

	// Sous Redact, le cache de cohérence n'a rien à stabiliser — deux blocs de
	// caviardage sont indiscernables — et retiendrait des formes de surface dans
	// la session alors même que l'appelant a demandé une stratégie sans table de
	// ré-identification.
	useConsistentCache := a.config.ConsistentMap && a.config.Strategy != Redact

	// Passe 1 : assigner les remplacements dans l'ordre type-priorité DESC puis
	// start ASC, afin que [PERSON_1] corresponde à la première mention dans le texte.
	// Les secrets d'abord (ignorés sans WithReversibleSecrets) : un secret tire
	// son placeholder par sa stratégie, CustomReplacer compris, et une entité
	// ordinaire de même forme le reprend.
	assignOrder := make([]ner.Entity, len(entities))
	copy(assignOrder, entities)
	sort.Slice(assignOrder, func(i, j int) bool {
		if si, sj := ner.IsSecretType(assignOrder[i].Type), ner.IsSecretType(assignOrder[j].Type); si != sj {
			return si
		}
		if typePriority(assignOrder[i].Type) != typePriority(assignOrder[j].Type) {
			return typePriority(assignOrder[i].Type) > typePriority(assignOrder[j].Type)
		}
		return assignOrder[i].Start < assignOrder[j].Start
	})

	// secrets retient les formes des secrets mis au mapping par cet appel. Une
	// forme détectée comme secret le reste pour la session : comparée octet
	// pour octet, hors du cache flou, masquée dans Result.Entities, listée
	// dans SessionState, même quand une entité ordinaire la porte aussi.
	secrets := make(map[string]bool)
	// sharedWithSecret retient les formes ordinaires qui ont repris le
	// placeholder d'un secret : la passe d'association les lit par leur forme
	// exacte, pas par le cache flou.
	sharedWithSecret := make(map[string]bool)
	// Formes des secrets réversibles de l'appel, connues avant la boucle : une
	// forme de secret ne touche jamais le cache flou, quel que soit l'ordre
	// d'assignation.
	for _, ent := range entities {
		if ner.IsSecretType(ent.Type) && a.reversibleSecret(ent, params) {
			secrets[ent.Text] = true
		}
	}
	isSecretSurface := func(text string) bool {
		return secrets[text] || params.session.hasSecret(text)
	}
	// variants : forme normalisée d'une PER d'un seul mot → nom complet dont
	// elle prend le placeholder (MergeNameVariants). Calculé avant la boucle,
	// sans changer l'ordre d'attribution : un texte sans variante garde
	// exactement ses placeholders.
	variants := a.nameVariants(entities, isSecretSurface, consistentCache, params)
	// variantPlaceholders : placeholder attribué à chaque variante de l'appel.
	variantPlaceholders := make(map[string]string)
	for _, ent := range assignOrder {
		// Les secrets court-circuitent toute stratégie : ni mapping, ni cache de
		// cohérence, ni pseudonyme stable. Ils sont caviardés et perdus, sauf
		// WithReversibleSecrets (cf. reversibleSecret).
		secret := ner.IsSecretType(ent.Type)
		if secret && !a.reversibleSecret(ent, params) {
			continue
		}

		var replacement string
		// exact : la forme est celle d'un secret, ni lue ni écrite au cache
		// flou.
		exact := secret
		switch {
		case secret:
			// Un secret est comparé octet pour octet, jamais par le
			// rapprochement flou du cache : deux mots de passe égaux à la casse
			// près sont deux valeurs à restituer chacune. Retrouvé par sa forme
			// exacte quel que soit ConsistentMap : une seconde entrée de mapping
			// dupliquerait sa valeur sous un placeholder absent du texte.
			//
			// Une forme qu'une entité ordinaire a déjà mise au mapping garde
			// son placeholder : une forme n'en porte qu'un.
			replacement, _ = knownPlaceholder(ent.Text, result, params)
			secrets[ent.Text] = true
		default:
			// Une forme d'un secret, de cet appel ou de la session, reste
			// exacte : l'entité ordinaire reprend le placeholder de la forme
			// exacte, ou en tire un que le secret reprendra, sans lire ni
			// écrire le cache flou, qu'une variante de casse a pu remplir et
			// qui ferait restituer la variante.
			if secrets[ent.Text] || params.session.hasSecret(ent.Text) {
				replacement, _ = knownPlaceholder(ent.Text, result, params)
				sharedWithSecret[ent.Text] = true
				exact = true
				break
			}
			// Seule une PER est une variante : un lieu ou une organisation
			// de même forme (« Kerjean » classé LOC) garde son placeholder,
			// sans quoi la restitution lui rendrait le nom de la personne.
			if owner, ok := variants[normalizeForFuzzy(ent.Text)]; ok && ent.Type == ner.TypePER {
				placeholder, err := a.variantReplacement(ent, owner, counters, consistentCache, secrets, result, params)
				if err != nil {
					return nil, err
				}
				if placeholder != "" {
					variantPlaceholders[normalizeForFuzzy(ent.Text)] = placeholder
					// Le mapping reçoit le nom complet, jamais la variante : le
					// placeholder restitue le nom complet. Une valeur déjà
					// présente (appel ou session) est gardée, pour que la forme
					// restituée ne change pas de casse d'un appel à l'autre.
					if _, ok := result.Mapping[placeholder]; !ok {
						value, known := params.session.mapping()[placeholder]
						if !known {
							value = owner.canonical
						}
						result.Mapping[placeholder] = value
					}
					// Le nom complet est inscrit à son placeholder s'il ne l'est
					// pas encore : une session restaurée reconstruit le cache
					// depuis OriginalToPlaceholder.
					if _, ok := result.OriginalToPlaceholder[owner.canonical]; !ok {
						if _, ok := params.session.originalToPlaceholder()[owner.canonical]; !ok {
							result.OriginalToPlaceholder[owner.canonical] = placeholder
						}
					}
					result.OriginalToPlaceholder[ent.Text] = placeholder
					continue
				}
			}
			if useConsistentCache {
				// Jamais le placeholder d'un secret par rapprochement flou : une
				// entrée écrite avant que sa forme ne devienne secrète ferait
				// écraser la valeur du secret par la variante.
				if cached, ok := consistentCache[normalizeForFuzzy(ent.Text)]; ok && !a.holdsSecret(cached, secrets, result, params) {
					replacement = cached
				}
			}
		}
		if replacement == "" {
			if a.keyedIndexes(ent, params) {
				replacement, err = a.keyedReplacement(ent, params, result.Mapping)
			} else {
				replacement, err = a.sequentialReplacement(ent, counters, params, result.Mapping)
			}
			if err != nil {
				return nil, err
			}
			if useConsistentCache && !exact {
				// Clé clonée : normalizeForFuzzy peut renvoyer une sous-chaîne du
				// texte source (via TrimSpace), à ne pas retenir dans la session.
				consistentCache[strings.Clone(normalizeForFuzzy(ent.Text))] = replacement
			}
		}
		result.Mapping[replacement] = ent.Text
		result.OriginalToPlaceholder[ent.Text] = replacement
	}

	// Associer chaque entité à son replacement.
	entityReplacements := make([]string, len(entities))
	for i, ent := range entities {
		switch {
		case ner.IsSecretType(ent.Type) && !a.reversibleSecret(ent, params):
			entityReplacements[i] = params.secretPlaceholder(ent.Type)
		case a.config.Strategy == Redact && a.config.CustomReplacers[ent.Type] == nil:
			// Un bloc tiré par occurrence : deux spans caviardés ne doivent pas se
			// laisser relier par une longueur commune.
			block, err := redactBlock(a.config.RedactMinRunes, a.config.RedactMaxRunes)
			if err != nil {
				return nil, err
			}
			entityReplacements[i] = block
		case ent.Type == ner.TypePER && !sharedWithSecret[ent.Text] && variantPlaceholders[normalizeForFuzzy(ent.Text)] != "":
			entityReplacements[i] = variantPlaceholders[normalizeForFuzzy(ent.Text)]
		case useConsistentCache && !ner.IsSecretType(ent.Type) && !sharedWithSecret[ent.Text]:
			entityReplacements[i] = consistentCache[normalizeForFuzzy(ent.Text)]
		default:
			entityReplacements[i] = result.OriginalToPlaceholder[ent.Text]
		}
	}

	// Passe 2 : remplacer de droite à gauche (start décroissant) sans décalage cumulatif.
	// Chaque remplacement ne modifie que le texte après la position courante,
	// ce qui préserve la validité des offsets des entités précédentes.
	type indexedEntity struct {
		ent         ner.Entity
		replacement string
	}
	ordered := make([]indexedEntity, len(entities))
	for i, ent := range entities {
		ordered[i] = indexedEntity{ent, entityReplacements[i]}
	}
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].ent.Start > ordered[j].ent.Start
	})

	for _, ie := range ordered {
		repl := ie.replacement
		if repl == "" {
			continue
		}
		start, end := ie.ent.Start, ie.ent.End
		if start >= 0 && end <= len(result.Text) && result.Text[start:end] == ie.ent.Text {
			result.Text = result.Text[:start] + repl + result.Text[end:]
		}
	}

	for _, e := range result.Entities {
		if secrets[e.Text] || params.session.hasSecret(e.Text) {
			if result.secretSurfaces == nil {
				result.secretSurfaces = make(map[string]bool)
			}
			result.secretSurfaces[e.Text] = true
		}
	}
	for _, pass := range a.config.Passes {
		result.Text = pass(text, result)
	}
	result.secretSurfaces = nil

	if params.verify {
		patterns := params.verifyPatterns
		if patterns == nil {
			patterns = DefaultVerifyPatterns()
		}
		report := VerifyWithPatterns(sourceText, result, patterns)
		if params.strictVerify && !report.OK() {
			// Fail-closed : ni Result, ni texte partiellement anonymisé.
			// L'erreur ne porte que des offsets et des types.
			return nil, &VerificationError{Report: report}
		}
		result.Verification = report
	}

	// Redact est irréversible par construction : la longueur du bloc est tirée
	// indépendamment de l'entité, donc plusieurs entités distinctes produisent le
	// même bloc. Publier un mapping dont les clés collisionnent inviterait un
	// Deanonymize qui restaurerait du texte faux — et ferait vivre une table de
	// ré-identification là où l'appelant a précisément demandé à ne pas en avoir.
	// Le mapping est donc vidé, après les passes de post-traitement et la
	// vérification, qui s'en servent pour traquer les occurrences résiduelles.
	// Les types confiés à un CustomReplacer sont conservés : leur placeholder est
	// sous le contrôle de l'appelant, pas de la stratégie.
	if a.config.Strategy == Redact {
		a.dropRedactedMappings(result)
	}

	// La forme de surface d'un secret ne doit pas ressortir dans
	// Result.Entities : l'appelant la sérialiserait dans une réponse HTTP ou un
	// log. Masquée en dernier : la vérification qualifie une fuite par le type
	// de l'entité retrouvée, et dropRedactedMappings retient les entités d'un
	// CustomReplacer par leur forme de surface.
	if !params.exposeSecrets {
		result.Entities = redactSecretEntities(result.Entities, params.session.hasSecret)
	}

	if params.session != nil {
		// Plafond de rétention : projeter la taille finale du mapping avant
		// d'écrire, pour refuser plutôt que de dépasser (croissance bornée).
		if params.session.maxEntities > 0 {
			projected := len(params.session.Mapping)
			for k := range result.Mapping {
				if _, ok := params.session.Mapping[k]; !ok {
					projected++
				}
			}
			if projected > params.session.maxEntities {
				return nil, fmt.Errorf("%w : %d > %d", ErrSessionFull, projected, params.session.maxEntities)
			}
		}
		// La table des noms (MergeNameVariants) est bornée au même plafond.
		var names []string
		if a.mergeNames() {
			for _, ent := range entities {
				if ent.Type == ner.TypePER && !isSecretSurface(ent.Text) && carriesName(ent.Text) {
					names = append(names, ent.Text)
				}
			}
			if err := params.session.checkNamesCap(names); err != nil {
				return nil, err
			}
		}
		// strings.Clone coupe le lien avec le tableau d'octets du texte source :
		// une forme de surface est une sous-chaîne du document, la conserver telle
		// quelle retiendrait tout le document en mémoire tant que la session vit.
		for k, v := range result.Mapping {
			params.session.Mapping[k] = strings.Clone(v)
		}
		for k, v := range result.OriginalToPlaceholder {
			params.session.OriginalToPlaceholder[strings.Clone(k)] = v
		}
		for secret := range secrets {
			// Sous Redact, dropRedactedMappings a pu retirer l'entrée.
			if _, kept := result.OriginalToPlaceholder[secret]; kept {
				params.session.secrets[strings.Clone(secret)] = struct{}{}
			}
		}
		for _, name := range names {
			params.session.addName(name)
		}
	}

	return result, nil
}

func (a *Anonymizer) replace(ent ner.Entity, index int, params *anonymizeParams) (string, error) {
	if fn, ok := a.config.CustomReplacers[ent.Type]; ok {
		return fn(ent, index), nil
	}

	switch a.config.Strategy {
	case Redact:
		return redactBlock(a.config.RedactMinRunes, a.config.RedactMaxRunes)
	case Hash:
		return a.hashReplacement(ent, params)
	default: // TagReplace, Consistent
		return params.tagPlaceholder(typeToLabel(ent.Type), index), nil
	}
}

// dropRedactedMappings retire du Result les entrées de mapping produites par le
// caviardage, en ne conservant que les types dotés d'un CustomReplacer.
func (a *Anonymizer) dropRedactedMappings(result *Result) {
	keep := make(map[string]bool)
	for _, ent := range result.Entities {
		if _, ok := a.config.CustomReplacers[ent.Type]; ok {
			keep[ent.Text] = true
		}
	}

	// Reconstruire les deux tables plutôt que d'y supprimer des entrées : les
	// blocs de caviardage collisionnent entre eux, une suppression par clé de
	// Mapping pourrait emporter l'entrée d'un type conservé.
	surfaces := make(map[string]string, len(keep))
	mapping := make(map[string]string, len(keep))
	for surface, placeholder := range result.OriginalToPlaceholder {
		if !keep[surface] {
			continue
		}
		surfaces[surface] = placeholder
		mapping[placeholder] = surface
	}
	result.OriginalToPlaceholder = surfaces
	result.Mapping = mapping
}

// redactBlock construit un bloc de caviardage de longueur tirée dans
// [min, max], indépendamment de l'entité remplacée. min == max donne une
// longueur constante ; (0, 0) applique les bornes par défaut.
func redactBlock(min, max int) (string, error) {
	if min == 0 && max == 0 {
		min, max = DefaultRedactMinRunes, DefaultRedactMaxRunes
	}
	if min < 1 || max < min || max > MaxRedactRunes {
		return "", fmt.Errorf("%w : [%d, %d] hors de [1, %d]", ErrInvalidRedactRange, min, max, MaxRedactRunes)
	}

	n := min
	if max > min {
		// crypto/rand plutôt que math/rand : un PRNG prédictible rendrait la
		// suite des longueurs rejouable, donc corrélable au flux d'entités.
		d, err := rand.Int(rand.Reader, big.NewInt(int64(max-min+1)))
		if err != nil {
			return "", fmt.Errorf("anonymizer: tirage de la longueur de caviardage : %w", err)
		}
		n += int(d.Int64())
	}
	return strings.Repeat(redactChar, n), nil
}

// insecureHashWarning ne prévient qu'une fois par processus : l'avertissement
// doit être visible, pas noyer les logs d'un traitement de masse.
var insecureHashWarning sync.Once

func (a *Anonymizer) hashReplacement(ent ner.Entity, params *anonymizeParams) (string, error) {
	if len(params.hashKey) == 0 {
		if !params.insecureHash {
			return "", ErrHashKeyRequired
		}
		insecureHashWarning.Do(func() {
			log.Printf("anonymizer: AVERTISSEMENT — stratégie Hash sans clé (SHA-256 non salé, " +
				"cassable par dictionnaire). Définir " + HashKeyEnvVar + " en production.")
		})
		return params.hashPlaceholder(ent.Type, insecureHashEntity(ent.Text)), nil
	}
	if err := params.hashKey.Validate(); err != nil {
		return "", err
	}
	return params.hashPlaceholder(ent.Type, hashEntity(params.hashKey, params.hashScope, ent.Type, ent.Text)), nil
}

// redactSecretEntities remplace la forme de surface des entités secrètes par un
// résumé sans contenu. La slice d'origine n'est copiée que si nécessaire.
//
// Toute entité dont la forme est celle d'un secret, de cet appel ou connu par
// knownSecret (la session), est masquée quel que soit son type : une entité
// ordinaire de même forme porterait sinon la valeur du secret.
func redactSecretEntities(entities []ner.Entity, knownSecret func(string) bool) []ner.Entity {
	secretSurfaces := make(map[string]bool)
	for _, e := range entities {
		if ner.IsSecretType(e.Type) || knownSecret(e.Text) {
			secretSurfaces[e.Text] = true
		}
	}
	if len(secretSurfaces) == 0 {
		return entities
	}

	out := make([]ner.Entity, len(entities))
	copy(out, entities)
	for i := range out {
		if secretSurfaces[out[i].Text] {
			out[i].Text = fmt.Sprintf("[redacted %d bytes]", len(out[i].Text))
		}
	}
	return out
}

// ConsistencyPass retourne une AnonymizePass qui remplace dans le texte anonymisé
// les occurrences résiduelles de texte d'entité connue par leur placeholder.
// Utile quand le NER n'a pas détecté toutes les occurrences d'une même entité.
func ConsistencyPass() AnonymizePass {
	return func(original string, result *Result) string {
		if len(result.Entities) == 0 {
			return result.Text
		}

		// Construire le canonical depuis les entités triées par priorité de type.
		canonicalMap := make(map[string]string)
		sortedByType := make([]ner.Entity, len(result.Entities))
		copy(sortedByType, result.Entities)
		sort.Slice(sortedByType, func(i, j int) bool {
			return typePriority(sortedByType[i].Type) > typePriority(sortedByType[j].Type)
		})
		// Un secret (WithReversibleSecrets), et toute entité ordinaire qui en
		// porte la forme, n'est rapproché que par sa forme exacte : une
		// variante de casse est une autre valeur, que le remplacer par le
		// placeholder ferait restituer fausse.
		exactMap := make(map[string]string)
		for _, ent := range sortedByType {
			if ner.IsSecretType(ent.Type) || result.secretSurfaces[ent.Text] {
				if placeholder := result.OriginalToPlaceholder[ent.Text]; placeholder != "" {
					exactMap[ent.Text] = placeholder
				}
				continue
			}
			placeholder := result.OriginalToPlaceholder[ent.Text]
			// Une entité sans placeholder (secret caviardé, entité filtrée)
			// produirait une entrée vide, donc un remplacement par chaîne vide.
			if placeholder == "" {
				continue
			}
			cacheKey := foldCase(ent.Text)
			if _, exists := canonicalMap[cacheKey]; !exists {
				canonicalMap[cacheKey] = placeholder
			}
		}

		// Pour les entités PER multi-mots, ajouter chaque token majuscule
		// séparément afin de couvrir les occurrences du prénom ou nom seul.
		// Ne pas ajouter les tokens qui apparaissent dans plusieurs noms
		// complets distincts (évite les conflits sur les noms partagés comme
		// "Dupont"). Un même nom cité plusieurs fois ne compte qu'une fois.
		names := perNameIndex(result.Entities, nil)
		for _, ent := range sortedByType {
			if ent.Type != ner.TypePER || result.secretSurfaces[ent.Text] {
				continue
			}
			placeholder := result.OriginalToPlaceholder[ent.Text]
			if placeholder == "" {
				continue
			}
			// Les mots de nom, sans les particules : « Le » de « Marie Le
			// Goff » remplacerait sinon chaque article « le » du texte.
			if len(strings.Fields(ent.Text)) <= 1 {
				continue
			}
			for _, norm := range nameWords(ent.Text) {
				if names[norm].ambiguous {
					continue
				}
				if _, exists := canonicalMap[norm]; !exists {
					canonicalMap[norm] = placeholder
				}
			}
		}

		// Convertir en slice triée : matchs longs d'abord (greedy), puis
		// lexicographique pour garantir un ordre déterministe.
		type canonicalEntry struct {
			substr      string
			placeholder string
			exact       bool
		}
		canonical := make([]canonicalEntry, 0, len(canonicalMap)+len(exactMap))
		for substr, placeholder := range canonicalMap {
			canonical = append(canonical, canonicalEntry{substr, placeholder, false})
		}
		for substr, placeholder := range exactMap {
			canonical = append(canonical, canonicalEntry{substr, placeholder, true})
		}
		sort.Slice(canonical, func(i, j int) bool {
			if len(canonical[i].substr) != len(canonical[j].substr) {
				return len(canonical[i].substr) > len(canonical[j].substr)
			}
			if canonical[i].substr != canonical[j].substr {
				return canonical[i].substr < canonical[j].substr
			}
			return canonical[i].exact && !canonical[j].exact
		})

		text := result.Text

		covered := make([]bool, len(text))
		for _, ent := range result.Entities {
			placeholder := result.OriginalToPlaceholder[ent.Text]
			if placeholder == "" {
				continue
			}
			pos := 0
			for {
				idx := strings.Index(text[pos:], placeholder)
				if idx < 0 {
					break
				}
				abs := pos + idx
				for i := abs; i < abs+len(placeholder) && i < len(covered); i++ {
					covered[i] = true
				}
				pos = abs + 1
			}
		}

		// Parcours de gauche à droite : à chaque position, la correspondance la
		// plus longue l'emporte. De droite à gauche, un mot isolé (« Dupont »)
		// serait pris avant le nom complet qui le contient (« Jean Dupont »),
		// et le nom complet rendu en deux placeholders.
		var repls []textReplacement
		for pos := 0; pos < len(text); pos++ {
			if covered[pos] {
				continue
			}

			for _, entry := range canonical {
				end := pos + len(entry.substr)
				if end > len(text) {
					continue
				}
				// Vérifie qu'aucune position du span n'est déjà couverte
				// (évite les chevauchements entre remplacements collectés)
				overlapsCovered := false
				for i := pos + 1; i < end; i++ {
					if covered[i] {
						overlapsCovered = true
						break
					}
				}
				if overlapsCovered {
					continue
				}
				candidate := text[pos:end]
				if entry.exact {
					if candidate != entry.substr {
						continue
					}
				} else if foldCase(candidate) != entry.substr {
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

		// applyReplacements attend des remplacements triés par start décroissant.
		slices.Reverse(repls)
		return applyReplacements(text, repls)
	}
}

// SurnameCompletionPass retourne une AnonymizePass qui, pour chaque placeholder
// PER dans le texte anonymisé, vérifie si le token suivant dans le texte original
// est un nom de famille non encore anonymisé, et le remplace par le même placeholder.
func SurnameCompletionPass() AnonymizePass {
	return func(original string, result *Result) string {
		if len(result.Entities) == 0 {
			return result.Text
		}

		text := result.Text

		covered := make([]bool, len(text))
		for _, e := range result.Entities {
			for i := e.Start; i < e.End && i < len(covered); i++ {
				covered[i] = true
			}
		}

		// Indexer les placeholders PER. La recherche se fait par occurrence du
		// placeholder plutôt que par scan des crochets ASCII : le format des
		// placeholders est configurable (cf. WithLegacyPlaceholders).
		placeholderToEntity := make(map[string]ner.Entity)
		for _, e := range result.Entities {
			if e.Type != ner.TypePER {
				continue
			}
			if placeholder := result.OriginalToPlaceholder[e.Text]; placeholder != "" {
				placeholderToEntity[placeholder] = e
			}
		}
		placeholders := make([]string, 0, len(placeholderToEntity))
		for placeholder := range placeholderToEntity {
			placeholders = append(placeholders, placeholder)
		}
		sort.Strings(placeholders) // ordre de parcours déterministe

		var repls []textReplacement
		for _, placeholder := range placeholders {
			ent := placeholderToEntity[placeholder]

			origEnd := ent.End
			for origEnd < len(original) && original[origEnd] == ' ' {
				origEnd++
			}
			if origEnd >= len(original) {
				continue
			}

			candidate := original[origEnd:scanNameToken(original, origEnd)]
			if utf8.RuneCountInString(candidate) < 2 {
				continue
			}

			for pos := 0; ; {
				idx := strings.Index(text[pos:], placeholder)
				if idx < 0 {
					break
				}
				candidateStart := pos + idx + len(placeholder)
				pos = candidateStart

				candidateEnd := candidateStart + len(candidate)
				if candidateEnd > len(text) || text[candidateStart:candidateEnd] != candidate {
					continue
				}

				alreadyCovered := false
				for i := candidateStart; i < candidateEnd && i < len(covered); i++ {
					if covered[i] {
						alreadyCovered = true
						break
					}
				}
				if alreadyCovered {
					continue
				}

				repls = append(repls, textReplacement{candidateStart, candidateEnd, placeholder})
				for i := candidateStart; i < candidateEnd; i++ {
					covered[i] = true
				}
			}
		}

		// applyReplacements attend des remplacements triés par start décroissant.
		sort.Slice(repls, func(i, j int) bool { return repls[i].start > repls[j].start })

		return applyReplacements(text, repls)
	}
}

// textReplacement accumule un remplacement avant application groupée via applyReplacements.
type textReplacement struct {
	start, end  int
	placeholder string
}

// applyReplacements applique une slice de remplacements (ordre décroissant de start)
// en une seule passe strings.Builder — O(S) au lieu de O(S × N).
func applyReplacements(text string, repls []textReplacement) string {
	if len(repls) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	prev := 0
	for i := len(repls) - 1; i >= 0; i-- {
		r := repls[i]
		b.WriteString(text[prev:r.start])
		b.WriteString(r.placeholder)
		prev = r.end
	}
	b.WriteString(text[prev:])
	return b.String()
}

// isNameRune signale les caractères autorisés à l'intérieur d'un nom propre :
// lettres, apostrophes (ASCII et typographique) et traits d'union
// (ASCII et typographiques) — même ensemble que pkg/ner et le tokenizer.
func isNameRune(r rune) bool {
	return unicode.IsLetter(r) || r == '\'' || r == '’' ||
		r == '-' || r == '‐' || r == '‑'
}

// scanNameToken retourne l'offset de fin (exclusif) du token de type nom
// commençant à start dans text, en décodant rune par rune (UTF-8 safe).
func scanNameToken(text string, start int) int {
	end := start
	for end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		if !isNameRune(r) {
			break
		}
		end += size
	}
	return end
}

// isWordBoundary retourne true si le span [start, end) dans text est délimité
// par des caractères non-lettre/non-chiffre (ou par les bords du texte).
func isWordBoundary(text string, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:start])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRuneInString(text[end:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// holdsSecret indique si placeholder représente une forme de secret, de cet
// appel (secrets) ou de la session.
func (a *Anonymizer) holdsSecret(placeholder string, secrets map[string]bool, result *Result, params *anonymizeParams) bool {
	original, ok := result.Mapping[placeholder]
	if !ok && params.session != nil {
		original, ok = params.session.Mapping[placeholder]
	}
	return ok && (secrets[original] || params.session.hasSecret(original))
}

// reversibleSecret indique si le secret ent entre au mapping. Il faut
// WithReversibleSecrets, et une stratégie qui le rende réversible : sous
// Redact, seul un type à CustomReplacer l'est ; les autres secrets gardent le
// marqueur fixe, et la passe de cohérence ne les voit pas.
func (a *Anonymizer) reversibleSecret(ent ner.Entity, params *anonymizeParams) bool {
	if !params.reversibleSecrets {
		return false
	}
	if a.config.Strategy != Redact {
		return true
	}
	_, custom := a.config.CustomReplacers[ent.Type]
	return custom
}

// knownPlaceholder retourne le placeholder déjà attribué à la forme de surface
// exacte text, dans cet appel ou dans la session, et s'il y en a un. Un
// placeholder que le cache flou a depuis donné à une variante de casse, dont
// la valeur au mapping n'est plus text, ne compte pas : le reprendre ferait
// partager une entrée à deux valeurs.
func knownPlaceholder(text string, result *Result, params *anonymizeParams) (string, bool) {
	placeholder, ok := result.OriginalToPlaceholder[text]
	if !ok && params.session != nil {
		placeholder, ok = params.session.OriginalToPlaceholder[text]
	}
	if !ok {
		return "", false
	}
	value, mapped := result.Mapping[placeholder]
	if !mapped && params.session != nil {
		value, mapped = params.session.Mapping[placeholder]
	}
	if !mapped || value != text {
		return "", false
	}
	return placeholder, true
}

// surfaceKey est la forme sous laquelle une entité est comparée à une autre :
// normalisée pour le rapprochement flou, exacte pour un secret.
func surfaceKey(t ner.EntityType, text string) string {
	if ner.IsSecretType(t) {
		return text
	}
	return normalizeForFuzzy(text)
}

func typeToLabel(t ner.EntityType) string {
	switch t {
	case ner.TypePER:
		return "PERSON"
	case ner.TypeLOC:
		return "LOCATION"
	case ner.TypeORG:
		return "ORGANIZATION"
	case ner.TypeMISC:
		return "MISC"
	default:
		return string(t)
	}
}

func typePriority(t ner.EntityType) int {
	switch t {
	case ner.TypePER:
		return 4
	case ner.TypeLOC:
		return 3
	case ner.TypeORG:
		return 2
	case ner.TypeMISC:
		return 1
	default:
		return 0
	}
}

// normalizeForFuzzy est la clé du rapprochement approximatif (cache de
// cohérence, index sous WithIndexKey) : en minuscules, et toute suite
// d'espaces (double, insécable, tabulation) réduite à une espace. « Erwan
// Kerjean » et « Erwan  Kerjean », fréquent à l'extraction d'un PDF ou d'un
// DOCX, sont une seule valeur.
func normalizeForFuzzy(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// foldCase met s en minuscules et retire les espaces de bord, sans toucher aux
// espaces internes. ConsistencyPass compare une forme à une tranche du texte
// de même longueur en octets : réduire les espaces internes de la forme
// l'empêcherait de retrouver une occurrence écrite avec l'espacement
// d'origine.
func foldCase(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func filterByType(entities []ner.Entity, types []ner.EntityType) []ner.Entity {
	typeSet := make(map[ner.EntityType]bool)
	for _, t := range types {
		typeSet[t] = true
	}

	result := make([]ner.Entity, 0)
	for _, e := range entities {
		if typeSet[e.Type] {
			result = append(result, e)
		}
	}
	return result
}
