package anonymizer

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/go-anon/pkg/ner"
)

// LeakKind classe les défauts détectés par Verify sur une sortie anonymisée.
type LeakKind int

const (
	// LeakKnownEntity : une forme de surface présente dans le mapping subsiste
	// dans la sortie — le remplacement a été manqué ou défait par une passe.
	LeakKnownEntity LeakKind = iota
	// LeakRegexHit : un identifiant structuré (e-mail, IBAN, jeton…) reste
	// détectable dans la sortie, hors des zones de remplacement.
	LeakRegexHit
	// LeakInvalidUTF8 : la sortie n'est pas de l'UTF-8 valide — signe d'un
	// remplacement effectué au milieu d'une séquence multi-octets.
	LeakInvalidUTF8
	// LeakResidualPlaceholderSource : le texte source contenait déjà un
	// placeholder, ce qui rend le round-trip ambigu.
	LeakResidualPlaceholderSource
	// LeakDocumentEntity : une entité redevient détectable une fois le document
	// recomposé, alors qu'elle était invisible depuis un segment isolé. Signe
	// d'une entité coupée par la segmentation du format (saut de ligne, cellule,
	// changement de run) : chaque moitié, seule, ne ressemble à rien.
	LeakDocumentEntity
	// LeakUnwritableRegion : une entité se trouve dans une portion du document
	// que le pipeline sait lire mais pas réécrire — typiquement du contenu
	// bitmap océrisé. Ce n'est pas un remplacement manqué : la donnée sortira
	// en clair quoi qu'il arrive, tant que le format ne permet pas de l'effacer.
	LeakUnwritableRegion
	// LeakVisualResidue : une entité reste lisible dans le document produit,
	// constatée en le relisant tel qu'un lecteur le voit (rendu puis océrisé).
	// Contrairement aux autres, ce défaut ne se déduit d'aucune manipulation de
	// texte : il constate ce qui subsiste réellement à l'écran ou sur le papier.
	LeakVisualResidue
)

func (k LeakKind) String() string {
	switch k {
	case LeakKnownEntity:
		return "known-entity"
	case LeakRegexHit:
		return "regex-hit"
	case LeakInvalidUTF8:
		return "invalid-utf8"
	case LeakResidualPlaceholderSource:
		return "residual-placeholder-source"
	case LeakDocumentEntity:
		return "document-entity"
	case LeakUnwritableRegion:
		return "unwritable-region"
	case LeakVisualResidue:
		return "visual-residue"
	default:
		return "unknown"
	}
}

// Leak localise un défaut dans la sortie.
//
// Invariant absolu : un Leak porte des offsets et des types, jamais le texte
// fuité. Un rapport finit dans des logs et des réponses HTTP ; s'il transportait
// le contenu, il deviendrait lui-même la fuite.
type Leak struct {
	Kind       LeakKind
	Type       ner.EntityType // vide si non applicable
	Start, End int            // offsets en octets dans la sortie
}

func (l Leak) String() string {
	if l.Type == "" {
		return fmt.Sprintf("%s [%d:%d]", l.Kind, l.Start, l.End)
	}
	return fmt.Sprintf("%s type=%s [%d:%d]", l.Kind, l.Type, l.Start, l.End)
}

// VerificationReport agrège les défauts constatés sur une sortie.
type VerificationReport struct {
	Leaks []Leak
}

// OK indique que la sortie ne présente aucun défaut détectable.
func (r *VerificationReport) OK() bool { return r == nil || len(r.Leaks) == 0 }

// CountByKind résume le rapport sans exposer d'offsets — format adapté aux logs.
func (r *VerificationReport) CountByKind() map[LeakKind]int {
	if r == nil {
		return nil
	}
	counts := make(map[LeakKind]int, len(r.Leaks))
	for _, l := range r.Leaks {
		counts[l.Kind]++
	}
	return counts
}

// ErrVerificationFailed est la sentinelle du mode fail-closed.
var ErrVerificationFailed = errors.New("anonymizer: vérification échouée")

// VerificationError enveloppe le rapport ayant provoqué l'échec en mode strict.
// Elle ne porte aucun contenu textuel.
type VerificationError struct {
	Report *VerificationReport
}

func (e *VerificationError) Error() string {
	return fmt.Sprintf("%s : %d fuite(s) détectée(s)", ErrVerificationFailed, len(e.Report.Leaks))
}

func (e *VerificationError) Unwrap() error { return ErrVerificationFailed }

// legacyRedactedPattern reconnaît les marqueurs de caviardage au format legacy.
// Les autres remplacements legacy sont couverts exactement par les valeurs de
// OriginalToPlaceholder ; seuls les marqueurs de secret en sont absents.
var legacyRedactedPattern = regexp.MustCompile(`\[[A-Z][A-Z0-9_]*` + redactedSuffix + `\]`)

// DefaultVerifyPatterns retourne les patterns re-passés sur la sortie : tous les
// identifiants structurés et tous les jetons d'authentification intégrés.
//
// Ce jeu est indépendant de la configuration du Recognizer : si le pipeline n'a
// pas été construit avec WithBuiltinRegexPatterns, la vérification signalera les
// e-mails et IBAN restés en clair. C'est voulu — ils sont bien présents dans la
// sortie. Utiliser WithVerifyPatterns pour restreindre ce jeu en connaissance de
// cause.
func DefaultVerifyPatterns() []ner.RegexPattern {
	patterns := make([]ner.RegexPattern, 0, len(ner.BuiltinRegexPatterns)+8)
	patterns = append(patterns, ner.BuiltinRegexPatterns...)
	patterns = append(patterns, ner.SecretPatterns()...)
	return patterns
}

// VerificationCache remembers the report produced for one verification
// material, so that a caller who replays the same texts (an agent sends its
// whole history back on every turn) does not verify them again.
//
// The key is a digest of everything the verification reads, computed with a
// key that never leaves this package: a cache sees no text and learns nothing
// about the texts that were verified. NewVerificationCache returns an in-memory
// implementation; a caller can supply its own, keeping the reports where it
// likes.
//
// The key depends on a secret drawn when the process starts: a cache that
// outlives the process (persisted, or shared between replicas) never matches
// and must not be relied on to hit.
//
// Lookup hands out a report the caller owns: editing it, or keeping it after
// the call, must not change what the cache gives back next. Store is given a
// report the caller keeps using (the caller of the verification receives it
// too): the cache must keep its own snapshot of it, not the value pointed at.
// NewVerificationCache does both by copying the report.
//
// Implementations must be safe for concurrent use: several requests consult
// the same cache at once, and a Lookup may run while another request Stores.
type VerificationCache interface {
	Lookup(key VerificationKey) (*VerificationReport, bool)
	Store(key VerificationKey, report *VerificationReport)
}

// Verify recontrôle une sortie anonymisée avec les patterns par défaut.
func Verify(original string, res *Result) *VerificationReport {
	return VerifyWithPatterns(original, res, DefaultVerifyPatterns())
}

// VerifyWithPatterns recontrôle une sortie anonymisée.
func VerifyWithPatterns(original string, res *Result, patterns []ner.RegexPattern) *VerificationReport {
	return VerifyWithCache(original, res, patterns, nil)
}

// VerifyWithCache is VerifyWithPatterns, answering from cache when the very
// same input was already verified.
//
// The cache is optional: nil verifies as VerifyWithPatterns does. It is
// trusted to give back, for a key, the report stored under that key and
// nothing else; regarding a different input, a cache therefore needs the key
// of everything the verification reads, which is what VerificationKey is.
// A nil res verifies nothing and reports no leak, as VerifyWithPatterns does.
func VerifyWithCache(original string, res *Result, patterns []ner.RegexPattern, cache VerificationCache) *VerificationReport {
	return verifyWithCache(original, res, patterns, cache)
}

// verifyWithCache runs the verification, answering from cache if it can.
func verifyWithCache(original string, res *Result, patterns []ner.RegexPattern, cache VerificationCache) *VerificationReport {
	if res == nil {
		return &VerificationReport{}
	}
	var key VerificationKey
	if cache != nil {
		key = digestVerifyMaterial(original, res, patterns)
		if report, ok := cache.Lookup(key); ok && report != nil {
			// The cache hands out a copy of its own report, which is the
			// caller's; the contract requires it (see VerificationCache).
			return report
		}
	}
	report := verifyReport(original, res, patterns)
	if cache != nil {
		cache.Store(key, report)
	}
	return report
}

// clone returns a copy of the report that shares no slice with it: a caller
// editing its report cannot rewrite what the cache stored or handed out. It
// copies every field of the report; a field added to VerificationReport that
// holds a reference (slice, map, pointer) must be copied here as well, or the
// cache would share it with its caller.
func (r *VerificationReport) clone() *VerificationReport {
	if r == nil {
		return nil
	}
	clone := *r
	if len(r.Leaks) > 0 {
		clone.Leaks = append([]Leak(nil), r.Leaks...)
	} else {
		clone.Leaks = nil
	}
	return &clone
}

// verifyMaterial renders one verification input as length-prefixed fields.
func digestVerifyMaterial(original string, res *Result, patterns []ner.RegexPattern) VerificationKey {
	fields := make([]string, 0, 8+2*len(res.OriginalToPlaceholder)+2*len(res.Entities)+3*len(patterns))
	// A version tags the material: a later change to what the verification
	// reads invalidates the entries of a running process as well.
	fields = append(fields, "verify-v1", original, res.Text)

	surfaces := make([]string, 0, len(res.OriginalToPlaceholder))
	for surface := range res.OriginalToPlaceholder {
		surfaces = append(surfaces, surface)
	}
	sort.Strings(surfaces)
	for _, surface := range surfaces {
		fields = append(fields, surface, res.OriginalToPlaceholder[surface])
	}

	// scanKnownEntities keeps the first type found for a surface, and
	// reads nothing else of an entity.
	for _, e := range res.Entities {
		fields = append(fields, e.Text, string(e.Type))
	}
	for _, p := range patterns {
		expr := ""
		if p.Re != nil {
			expr = p.Re.String()
		}
		fields = append(fields, expr, strconv.Itoa(p.Submatch), string(p.EntityType))
	}
	return digestVerifyMaterialFields(fields)
}

// verifyReport runs the verification, without any cache.
//
// La méthode raisonne par « zones sûres » : les spans occupés par un
// remplacement (placeholder, caviardage, hash) sont exclus du scan. Contrôler
// une liste de formes autorisées serait fragile ; exclure les zones que
// l'anonymiseur a lui-même écrites l'est beaucoup moins.
func verifyReport(original string, res *Result, patterns []ner.RegexPattern) *VerificationReport {
	report := &VerificationReport{}
	if res == nil {
		return report
	}
	text := res.Text

	// 1. Intégrité d'encodage : une corruption UTF-8 trahit un remplacement
	// effectué au milieu d'une séquence multi-octets.
	if !utf8.ValidString(text) {
		report.Leaks = append(report.Leaks, Leak{Kind: LeakInvalidUTF8, Start: 0, End: len(text)})
	}

	// 2. Placeholder déjà présent dans la source. Anonymize le refuse par défaut
	// (ErrPlaceholderCollision) ; ce contrôle couvre WithEscapeCollisions.
	for _, loc := range placeholderPattern.FindAllStringIndex(original, -1) {
		report.Leaks = append(report.Leaks, Leak{
			Kind: LeakResidualPlaceholderSource, Start: loc[0], End: loc[1],
		})
	}

	safe := safeZones(res)

	// 3. Formes de surface connues encore présentes hors zones sûres.
	scanKnownEntities(text, res, safe, report)

	// 4. Identifiants structurés re-détectables hors zones sûres.
	scanPatterns(text, safe, patterns, report)

	sort.Slice(report.Leaks, func(i, j int) bool {
		if report.Leaks[i].Start != report.Leaks[j].Start {
			return report.Leaks[i].Start < report.Leaks[j].Start
		}
		return report.Leaks[i].Kind < report.Leaks[j].Kind
	})
	return report
}

// safeZones marque les octets de la sortie écrits par l'anonymiseur : toutes les
// occurrences des remplacements du mapping, plus les marqueurs de caviardage
// (absents du mapping par conception, cf. chantier S1).
func safeZones(res *Result) []bool {
	replacements := make([]string, 0, len(res.OriginalToPlaceholder))
	for _, replacement := range res.OriginalToPlaceholder {
		replacements = append(replacements, replacement)
	}
	return SafeZones(res.Text, replacements)
}

// SafeZones marque, octet par octet, les portions de text écrites par
// l'anonymiseur : occurrences des remplacements fournis, placeholders et
// marqueurs de caviardage.
//
// Tout contrôle qui repasse sur une sortie anonymisée doit les exclure, sous
// peine de signaler les remplacements eux-mêmes : « [PERSONNE_1] » se laisse
// volontiers reconnaître comme un nom propre.
func SafeZones(text string, replacements []string) []bool {
	safe := make([]bool, len(text))
	mark := func(start, end int) {
		for i := start; i < end && i < len(safe); i++ {
			safe[i] = true
		}
	}

	for _, replacement := range replacements {
		if replacement == "" {
			continue
		}
		for pos := 0; ; {
			idx := strings.Index(text[pos:], replacement)
			if idx < 0 {
				break
			}
			abs := pos + idx
			mark(abs, abs+len(replacement))
			pos = abs + len(replacement)
		}
	}

	for _, pattern := range []*regexp.Regexp{placeholderPattern, legacyRedactedPattern} {
		for _, loc := range pattern.FindAllStringIndex(text, -1) {
			mark(loc[0], loc[1])
		}
	}

	return safe
}

// Overlaps rapporte si l'intervalle [start, end) touche une zone marquée par
// SafeZones.
func Overlaps(safe []bool, start, end int) bool {
	return overlapsSafe(safe, start, end)
}

func overlapsSafe(safe []bool, start, end int) bool {
	for i := start; i < end && i < len(safe); i++ {
		if safe[i] {
			return true
		}
	}
	return false
}

// scanKnownEntities recherche les formes de surface du mapping dans la sortie.
// La recherche est insensible à la casse (même normalisation que ConsistencyPass)
// et bornée aux frontières de mot, pour ne pas signaler « Paris » dans
// « parisien » — un mode strict qui crie au loup finit désactivé.
func scanKnownEntities(text string, res *Result, safe []bool, report *VerificationReport) {
	if len(res.OriginalToPlaceholder) == 0 {
		return
	}

	// typeBySurface permet de qualifier la fuite sans relire le texte.
	typeBySurface := make(map[string]ner.EntityType, len(res.Entities))
	for _, e := range res.Entities {
		if _, ok := typeBySurface[e.Text]; !ok {
			typeBySurface[e.Text] = e.Type
		}
	}

	// La recherche insensible à la casse se fait sur une copie minusculée. Elle
	// n'est utilisable que si le passage en minuscules préserve les longueurs en
	// octets — sinon les offsets ne seraient plus transposables.
	lowerText := strings.ToLower(text)
	lowerUsable := len(lowerText) == len(text)

	surfaces := make([]string, 0, len(res.OriginalToPlaceholder))
	for surface := range res.OriginalToPlaceholder {
		surfaces = append(surfaces, surface)
	}
	sort.Strings(surfaces) // rapport déterministe

	seen := make(map[[2]int]bool)
	for _, surface := range surfaces {
		if surface == "" {
			continue
		}
		haystack, needle := text, surface
		if lower := strings.ToLower(surface); lowerUsable && len(lower) == len(surface) {
			haystack, needle = lowerText, lower
		}

		for pos := 0; ; {
			idx := strings.Index(haystack[pos:], needle)
			if idx < 0 {
				break
			}
			start := pos + idx
			end := start + len(needle)
			pos = start + 1

			if overlapsSafe(safe, start, end) || !isWordBoundary(text, start, end) {
				continue
			}
			if seen[[2]int{start, end}] {
				continue
			}
			seen[[2]int{start, end}] = true
			report.Leaks = append(report.Leaks, Leak{
				Kind:  LeakKnownEntity,
				Type:  typeBySurface[surface],
				Start: start,
				End:   end,
			})
		}
	}
}

// scanPatterns re-passe les expressions régulières sur la sortie. Les matchs
// chevauchant une zone sûre sont ignorés : c'est ce qui évite qu'un digest
// hexadécimal ou un placeholder soit compté comme un identifiant résiduel.
func scanPatterns(text string, safe []bool, patterns []ner.RegexPattern, report *VerificationReport) {
	prefilter := ner.NewRegexPrefilter(text)
	for _, p := range patterns {
		if p.Re == nil || !prefilter.MightMatch(p) {
			continue
		}
		for _, m := range p.Re.FindAllStringSubmatchIndex(text, -1) {
			start, end := m[0], m[1]
			// Même convention que RegexEntityFilter : avec Submatch, seul le
			// groupe capturant est anonymisé, donc seul lui doit être vérifié.
			if p.Submatch > 0 && p.Submatch*2+1 < len(m) && m[p.Submatch*2] >= 0 {
				start, end = m[p.Submatch*2], m[p.Submatch*2+1]
			}
			if start < 0 || start >= end {
				continue
			}
			if overlapsSafe(safe, start, end) {
				continue
			}
			report.Leaks = append(report.Leaks, Leak{
				Kind:  LeakRegexHit,
				Type:  p.EntityType,
				Start: start,
				End:   end,
			})
		}
	}
}
