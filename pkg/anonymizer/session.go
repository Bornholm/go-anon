package anonymizer

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/bornholm/go-anon/pkg/ner"
)

// AnonymizeOption est une option fonctionnelle pour Anonymize().
type AnonymizeOption func(*anonymizeParams)

type anonymizeParams struct {
	session *Session

	// nonce du format de placeholder, dérivé de la session ou tiré par appel.
	nonce string

	legacyPlaceholders bool
	escapeCollisions   bool
	exposeSecrets      bool
	reversibleSecrets  bool

	hashKey      HashKey
	hashScope    string
	indexKey     HashKey
	indexKeySet  bool
	insecureHash bool

	verify         bool
	strictVerify   bool
	verifyPatterns []ner.RegexPattern
	verifyCache    VerificationCache

	// extraEntities : entités détectées hors de cet appel, à unioner avec celles
	// du recognizer (cf. WithAdditionalEntities).
	extraEntities []ner.Entity
}

// Session conserve l'état partagé entre plusieurs appels à Anonymize(),
// permettant une numérotation et une cohérence cross-segments (ex. paragraphes d'un document).
//
// Une Session accumule des PII (le mapping de ré-identification) en mémoire. Sur
// un serveur long-running, deux garde-fous limitent la rétention : maxEntities
// borne la taille du mapping (cf. SetMaxEntities), et Close() rend les maps
// collectables une fois le traitement terminé.
//
// Une Session ne sert qu'une goroutine à la fois : Anonymize la modifie sans
// verrou.
type Session struct {
	counters              map[ner.EntityType]int
	consistentCache       map[string]string
	nonce                 string
	Mapping               map[string]string // placeholder → original (cumulé)
	OriginalToPlaceholder map[string]string // original → placeholder (cumulé)

	// secrets retient les formes de surface des secrets du mapping
	// (WithReversibleSecrets) : comparés octet pour octet, ils n'entrent jamais
	// au cache flou, y compris quand une session restaurée le reconstruit.
	secrets map[string]struct{}

	// names retient les personnes du mapping, que ConsistencyPass recherche
	// dans les textes suivants. Il n'en contient aucune que OriginalToPlaceholder
	// n'ait déjà : Redact n'y laisse donc rien.
	names sessionNames

	// maxEntities borne le nombre d'entrées du mapping (0 = illimité). Au-delà,
	// Anonymize échoue avec ErrSessionFull plutôt que de croître sans fin.
	maxEntities int
	// closed marque une session libérée par Close() : tout usage ultérieur
	// échoue avec ErrSessionClosed.
	closed bool
}

// hasSecret indique si text est un secret du mapping de la session. Sûr sur
// une session nil.
func (s *Session) hasSecret(text string) bool {
	if s == nil {
		return false
	}
	_, ok := s.secrets[text]
	return ok
}

// ErrSessionClosed signale l'usage d'une session déjà libérée par Close().
var ErrSessionClosed = errors.New("anonymizer: session fermée")

// ErrSessionFull signale que le mapping a atteint le plafond maxEntities.
var ErrSessionFull = errors.New("anonymizer: plafond d'entités de la session atteint")

// SetMaxEntities borne le nombre d'entrées du mapping accumulé. Passé ce seuil,
// Anonymize retourne ErrSessionFull sans rien produire. 0 (défaut) = illimité.
//
// Sur un serveur qui conserve des sessions nommées entre requêtes, ce plafond
// transforme une croissance mémoire non bornée (donc un OOM à terme) en erreur
// explicite et maîtrisable.
func (s *Session) SetMaxEntities(n int) {
	s.maxEntities = n
}

// Close libère les tables de la session : les maps sont remises à nil, rendant
// les chaînes qu'elles retenaient (formes de surface, pseudonymes) collectables
// par le GC. Toute utilisation ultérieure de la session échoue avec
// ErrSessionClosed.
//
// En Go, la zéroïsation mémoire n'est pas garantissable (GC potentiellement
// copiant, chaînes immuables) : Close accélère la collectabilité, il ne garantit
// pas l'effacement physique. Les mitigations d'infrastructure (swap chiffré ou
// désactivé, pas de core dumps) sont documentées dans docs/rgpd.md.
func (s *Session) Close() {
	s.counters = nil
	s.consistentCache = nil
	s.Mapping = nil
	s.OriginalToPlaceholder = nil
	s.secrets = nil
	s.names = sessionNames{}
	s.closed = true
}

func NewSession() *Session {
	return &Session{
		counters:              make(map[ner.EntityType]int),
		consistentCache:       make(map[string]string),
		nonce:                 newNonce(),
		Mapping:               make(map[string]string),
		OriginalToPlaceholder: make(map[string]string),
		secrets:               make(map[string]struct{}),
	}
}

// Nonce retourne le nonce de session inclus dans les placeholders. Tous les
// segments d'un même document partagent ce nonce, ce qui rend leurs placeholders
// mutuellement cohérents et imprédictibles depuis l'extérieur.
func (s *Session) Nonce() string {
	if s.nonce == "" {
		s.nonce = newNonce()
	}
	return s.nonce
}

// SessionStateVersion versionne le format d'échange de SessionState. La
// version 2 ajoute Secrets ; un état qui n'en porte aucun reste en version 1,
// lisible par les versions antérieures.
const SessionStateVersion = 2

// sessionStateVersionWithoutSecrets est la version d'un état sans secret.
const sessionStateVersionWithoutSecrets = 1

// SessionState est la projection sérialisable d'une Session.
//
// Le type est distinct de Session à dessein : consistentCache n'y figure pas.
// Ce cache est intégralement reconstructible depuis OriginalToPlaceholder et ne
// contiendrait que des formes de surface normalisées redondantes — autant de
// PII écrites une seconde fois sur le support de stockage.
type SessionState struct {
	Version               int                    `json:"version"`
	Nonce                 string                 `json:"nonce"`
	Counters              map[ner.EntityType]int `json:"counters"`
	Mapping               map[string]string      `json:"mapping"`
	OriginalToPlaceholder map[string]string      `json:"original_to_placeholder"`
	// Secrets liste, triées, les formes de surface du mapping qui sont des
	// secrets (WithReversibleSecrets). Un état qui en porte est en version 2 :
	// une version antérieure le refuse plutôt que de mettre ces secrets au
	// cache flou.
	Secrets []string `json:"secrets,omitempty"`
	// Names liste, triées, les formes de surface du mapping qui sont des
	// personnes, recherchées dans les textes suivants. Une version antérieure
	// ignore le champ, et ne les recherche pas : le format ne change pas de
	// version pour autant.
	Names []string `json:"names,omitempty"`
}

// State projette la session dans sa forme sérialisable. Les maps sont copiées :
// l'état retourné ne suit pas les mutations ultérieures de la session.
func (s *Session) State() SessionState {
	st := SessionState{
		Version:               SessionStateVersion,
		Nonce:                 s.nonce,
		Counters:              make(map[ner.EntityType]int, len(s.counters)),
		Mapping:               make(map[string]string, len(s.Mapping)),
		OriginalToPlaceholder: make(map[string]string, len(s.OriginalToPlaceholder)),
	}
	maps.Copy(st.Counters, s.counters)
	maps.Copy(st.Mapping, s.Mapping)
	maps.Copy(st.OriginalToPlaceholder, s.OriginalToPlaceholder)
	st.Names = s.names.surfaces()
	if len(s.secrets) > 0 {
		st.Secrets = slices.Sorted(maps.Keys(s.secrets))
	} else {
		st.Version = sessionStateVersionWithoutSecrets
	}
	return st
}

// ErrUnsupportedSessionState signale un état produit par une version ultérieure.
var ErrUnsupportedSessionState = errors.New("anonymizer: version de SessionState non supportée")

// NewSessionFromState reconstruit une Session à partir d'un état sérialisé.
// Le cache de cohérence est régénéré depuis OriginalToPlaceholder.
func NewSessionFromState(st SessionState) (*Session, error) {
	if st.Version > SessionStateVersion {
		return nil, fmt.Errorf("%w : %d > %d", ErrUnsupportedSessionState, st.Version, SessionStateVersion)
	}

	s := NewSession()
	if st.Nonce != "" {
		s.nonce = st.Nonce
	}
	maps.Copy(s.counters, st.Counters)
	maps.Copy(s.Mapping, st.Mapping)
	maps.Copy(s.OriginalToPlaceholder, st.OriginalToPlaceholder)
	for _, secret := range st.Secrets {
		s.secrets[secret] = struct{}{}
	}
	for original, placeholder := range st.OriginalToPlaceholder {
		// Un secret (WithReversibleSecrets) n'entre pas au cache flou :
		// Anonymize le retrouve par sa forme exacte dans OriginalToPlaceholder.
		if _, secret := s.secrets[original]; secret {
			continue
		}
		s.consistentCache[normalizeForFuzzy(original)] = placeholder
	}
	for _, name := range st.Names {
		if _, ok := s.OriginalToPlaceholder[name]; ok && !s.hasSecret(name) {
			s.names.add(name)
		}
	}
	return s, nil
}

// WithSession injecte une session partagée dans Anonymize(), permettant
// de conserver les compteurs et le cache de cohérence entre plusieurs appels.
func WithSession(s *Session) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.session = s
	}
}

// WithLegacyPlaceholders rétablit l'ancien format `[TYPE_N]`, sans délimiteurs
// improbables ni nonce.
//
// Déprécié : ce format entre en collision avec les crochets courants des textes
// techniques, ce qui corrompt le round-trip, et il est prédictible donc
// injectable. Réservé à la compatibilité des consommateurs qui parsent `PER_1`.
func WithLegacyPlaceholders() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.legacyPlaceholders = true
	}
}

// WithEscapeCollisions échappe les délimiteurs de placeholder présents dans le
// texte source au lieu de retourner ErrPlaceholderCollision. Le texte anonymisé
// n'est alors plus bit-à-bit restaurable : ⟦ et ⟧ deviennent [[ et ]].
// Indisponible en mode legacy.
func WithEscapeCollisions() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.escapeCollisions = true
	}
}

// WithExposeSecrets rétablit l'exposition de la forme de surface des entités de
// type secret dans Result.Entities. Défaut : false — le texte est remplacé par
// un résumé sans contenu. À n'activer que pour du débogage local.
func WithExposeSecrets(expose bool) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.exposeSecrets = expose
	}
}

// WithReversibleSecrets fait traiter les secrets (API_KEY, JWT, SECRET) comme
// les autres entités : ils reçoivent le placeholder de la stratégie, entrent
// dans Mapping et OriginalToPlaceholder, et Deanonymize les restaure. Défaut :
// désactivé — un secret est remplacé par un marqueur fixe et perdu.
//
// À réserver au cas où le texte anonymisé revient sous une forme qui doit
// porter la valeur d'origine, typiquement un agent qui lit un fichier puis le
// réécrit : sans cette option, le marqueur remplace le secret dans le fichier.
//
// Le modèle de menace change : la valeur du secret vit dans le mapping, en
// clair, au même titre qu'un nom : dans Result.Mapping et
// Result.OriginalToPlaceholder, dans la Session, dans tout SessionState
// sérialisé, et dans tout ce que l'appelant en sérialise ou en journalise. Le
// destinataire du texte anonymisé ne la voit toujours pas. Un secret est
// comparé octet pour octet, jamais par le rapprochement flou des autres
// entités : deux valeurs égales à la casse près restent distinctes. Sous Redact, un
// secret garde le marqueur fixe et reste irréversible, sauf si son type a un
// CustomReplacer, dont Redact conserve le mapping ; sous Hash, il
// reçoit un digest HMAC comme toute entité. Result.Entities continue de masquer
// sa forme de surface, sauf WithExposeSecrets(true).
//
// Les passes ne voient que l'appel courant : un secret connu d'un appel
// antérieur de la session et manqué par le recognizer reste en clair. La
// vérification n'y supplée qu'en partie : elle ne relit que le mapping de
// l'appel et les motifs de DefaultVerifyPatterns. WithStrictVerification
// refuse donc l'appel pour un jeton de forme connue (GitHub, AWS, JWT…), pas
// pour un mot de passe sans forme reconnaissable. Sur un document traité en
// plusieurs segments, un recognizer qui ne manque pas ces secrets reste la
// seule garantie.
func WithReversibleSecrets() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.reversibleSecrets = true
	}
}

// WithHashKey fournit la clé secrète de la stratégie Hash. Charger la clé depuis
// HashKeyFromEnv() plutôt que depuis un flag CLI.
func WithHashKey(k HashKey) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.hashKey = k
	}
}

// WithIndexKey dérive l'index des placeholders des stratégies TagReplace et
// Consistent de l'entité elle-même, par HMAC-SHA-256 de son type et de sa forme
// normalisée, au lieu de les numéroter dans l'ordre d'apparition.
//
// Une même entité reçoit alors le même index d'un appel à l'autre, quel que
// soit l'ordre des autres entités, sans qu'aucune correspondance ne survive à
// l'appel : un placeholder recopié d'un texte anonymisé plus tôt ne désigne
// plus, par un hasard de numérotation, une autre entité du texte courant. Hors
// session, seule une collision d'index le permettrait encore : une chance sur
// un million environ par entité du même type dans le texte courant.
// Le placeholder entier n'est stable que si son nonce l'est : sans session, le
// nonce est tiré à chaque appel. Une session restaurée à chaque appel par
// NewSessionFromState avec le même nonce, sans correspondance, suffit.
// Une collision fait exception : deux entités d'un type qui tombent sur le même
// index se le départagent, la seconde prenant le suivant libre, et son
// placeholder dépend alors des entités présentes. Porter une Session quand la
// stabilité de chaque placeholder doit être garantie. Voir keyedReplacement.
//
// Une même clé donne le même index à une entité dans tous les textes qu'elle
// anonymise : l'index la relie d'un texte à l'autre. Pour compartimenter, par
// client ou par dossier, dériver une clé par compartiment.
//
// La clé est indispensable : sans elle, l'index d'un placeholder se vérifierait
// contre un dictionnaire de noms. Avec TagReplace ou Consistent, une clé vide
// ou trop courte fait échouer Anonymize en ErrHashKeyTooShort, même si aucune
// entité ne s'en sert. Charger la clé comme celle de WithHashKey.
//
// L'option est ignorée hors des stratégies TagReplace et Consistent, et pour
// les types confiés à un remplaçant personnalisé, libre d'ignorer l'index.
func WithIndexKey(k HashKey) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.indexKey = k
		p.indexKeySet = true
	}
}

// WithHashScope compartimente les pseudonymes de la stratégie Hash.
//
// Par défaut (scope vide), une même clé produit le même pseudonyme partout : les
// occurrences d'une personne sont corrélables entre documents, ce qui est
// parfois voulu pour l'analyse et parfois interdit. Un scope par dossier ou par
// client casse cette linkability inter-scopes.
func WithHashScope(scope string) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.hashScope = scope
	}
}

// WithInsecureHash autorise la stratégie Hash sans clé, en repassant au SHA-256
// non salé historique.
//
// Cassable par dictionnaire sur des noms propres : réservé aux jeux de tests et
// aux démonstrations. Un avertissement est émis sur la sortie de log standard.
func WithInsecureHash() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.insecureHash = true
	}
}

// WithVerification attache un VerificationReport au Result, sans bloquer.
// Mode observation : utile pour mesurer avant de basculer en strict.
// WithAdditionalEntities injecte des entités repérées en dehors de cet appel,
// à unioner avec celles que le recognizer trouvera sur le texte.
//
// Sert à la détection multi-vues : une entité coupée par la segmentation du
// document n'est visible que depuis une recomposition, jamais depuis le segment
// isolé qu'on anonymise ici. Les offsets sont relatifs à text, et les entités
// hors bornes ou en conflit sont écartées par la réconciliation — un appelant
// ne peut donc pas corrompre le remplacement en fournissant n'importe quoi.
func WithAdditionalEntities(entities []ner.Entity) AnonymizeOption {
	return func(p *anonymizeParams) { p.extraEntities = entities }
}

func WithVerification() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.verify = true
	}
}

// WithStrictVerification active le mode fail-closed : si la vérification
// détecte la moindre fuite, Anonymize retourne une erreur et **aucun texte**.
// Un texte partiellement anonymisé ne doit pas pouvoir être exploité par
// inadvertance ; c'est la garantie centrale du mode strict.
func WithStrictVerification() AnonymizeOption {
	return func(p *anonymizeParams) {
		p.verify = true
		p.strictVerify = true
	}
}

// WithVerificationCache makes the verification answer from cache when the very
// same input was already verified (see VerifyWithCache). A nil cache verifies
// every time, as without the option.
//
// It spares a caller replaying the same texts (an agent sends its whole
// history back on every turn) from re-running the verification, and changes
// nothing it reports: an entry only gives back the report a full verification
// of the same material produced. Like WithVerification it turns the
// verification on when it was off.
//
// The material includes the placeholders the call produced, so a hit needs two
// calls to produce the same ones, and a cache shared between them. Two things
// make a placeholder change from one call to the next:
//
//   - the nonce of a tag placeholder (TagReplace, Consistent) is drawn per
//     call unless a Session is shared (WithSession) or the same nonce is
//     restored with NewSessionFromState. Hash placeholders carry no nonce and
//     need no Session;
//   - the index of a tag placeholder follows the session counters unless the
//     Anonymizer has Config{ConsistentMap: true} (an exact form found in the
//     session keeps its index); WithIndexKey derives the index from the form
//     instead, except that a collision with another entity of the same type in
//     the call shifts it to the next free index.
//
// So a shared Session alone does not hit with the default Config: the second
// call moves to the next index. A hit needs stable nonce and stable index —
// for TagReplace, a shared Session and Config{ConsistentMap: true}; for Hash,
// a shared cache is enough.
func WithVerificationCache(cache VerificationCache) AnonymizeOption {
	return func(p *anonymizeParams) {
		p.verify = true
		p.verifyCache = cache
	}
}

// WithVerifyPatterns restreint (ou étend) les expressions régulières re-passées
// sur la sortie lors de la vérification. Par défaut : DefaultVerifyPatterns().
//
// À utiliser quand le pipeline n'anonymise délibérément pas certains
// identifiants structurés : sans cela, la vérification les signalera — à raison,
// mais le mode strict deviendrait inutilisable.
func WithVerifyPatterns(patterns ...ner.RegexPattern) AnonymizeOption {
	return func(p *anonymizeParams) {
		// Non-nil même vide : distingue « aucun pattern » de « valeur par défaut ».
		if patterns == nil {
			patterns = []ner.RegexPattern{}
		}
		p.verifyPatterns = patterns
	}
}
