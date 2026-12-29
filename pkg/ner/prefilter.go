package ner

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// La vérification d'une sortie anonymisée repasse tous les motifs intégrés sur
// le texte entier. La plupart ne peuvent pas trouver de match dans un texte
// qui ne contient aucun de leurs littéraux : « AKIA » pour une clé AWS,
// « RPPS » pour un identifiant de santé. Le préfiltre lit l'AST du motif une
// fois et en tire la condition nécessaire qu'un texte doit remplir pour qu'il
// vaille la peine de lancer l'automate. Il ne décide jamais qu'un motif ne
// matche pas : il ne l'écarte que lorsqu'un match est impossible, de sorte que
// le rapport de vérification est identique, dans l'ordre et dans les offsets.
//
// Le préfiltre ne fait aucune hypothèse sur les expressions qu'il connaît : la
// condition est dérivée de l'AST, et toute construction qu'il n'interprète pas
// sûrement (classe de caractères, assertion, répétition optionnelle) donne la
// condition vide, qui laisse le motif s'exécuter.
//
// Une expression qui exige deux fois le même littéral — une concaténation qui
// répète une chaîne, une répétition qui la déroule — demande deux occurrences
// de ce littéral dans le texte : une seule présence ne la satisfait pas, et
// les compte.

// foldRune renvoie la plus petite rune de l'orbite de repli simple de r.
// C'est la forme que retient regexp/syntax pour un littéral en mode (?i). Ce
// n'est pas strings.ToLower : ToLower(ſ) = ſ et ToLower(ς) = ς, alors que le
// moteur les tient pour équivalentes à s et σ.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	return m
}

// foldString applique foldRune à chaque rune de s. Un texte qui contient un
// match d'un littéral replié contient le littéral replié dans son image.
func foldString(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToUpper(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(foldRune(r))
	}
	return b.String()
}

type needOp uint8

const (
	needAlways needOp = iota // rien d'exigé
	needNever                // le motif ne matche jamais
	needLit                  // le texte (ou son repli) contient lit
	needAnd                  // tous les enfants
	needOr                   // au moins un enfant
	needLitN                 // le texte contient lit au moins count fois
)

// needNode est la condition nécessaire associée à un motif : une formule
// positive sur des « le texte contient ce littéral ».
type needNode struct {
	op     needOp
	lit    string
	count  int  // occurrences exigées pour needLitN
	folded bool // littéral replié : chercher dans le texte replié
	subs   []needNode
}

// needCache associe à un motif sa condition nécessaire, calculée une fois. La
// clé est la source du motif et non le *regexp.Regexp : un appelant qui
// recompile ses motifs (règles par tenant, rechargement de configuration)
// n'ajoute pas d'entrée par pointeur, et un motif éphémère ne laisse pas son
// programme compilé retenu par le cache.
//
// Les motifs intégrés sont épinglés : ils restent servis par le cache quelle
// que soit la charge. Les motifs fournis par l'appelant sont bornés à
// needCacheLimit entrées, la plus ancienne cédant la place à une nouvelle, si
// bien qu'un appelant aux motifs éphémères ne peut pas en priver les motifs
// intégrés.
const needCacheLimit = 1024

// builtinNeedSources contient la source des motifs intégrés et des motifs de
// secrets, épinglés dans le cache.
//
// Invariant : chaque liste de motifs fournie par la bibliothèque doit y être
// ajoutée. Une liste oubliée n'est pas une erreur de correction — ses motifs
// restent servis par le cache borné, comme ceux d'un appelant — seulement une
// protection perdue : un appelant aux motifs éphémères peut les en évincer.
var builtinNeedSources = func() map[string]struct{} {
	sources := make(map[string]struct{})
	add := func(patterns []RegexPattern) {
		for _, p := range patterns {
			if p.Re != nil {
				sources[p.Re.String()] = struct{}{}
			}
		}
	}
	add(BuiltinRegexPatterns)
	add(SecretPatterns())
	return sources
}()

type needStore struct {
	mu      sync.RWMutex
	entries map[string]needNode
	ring    []string // sources des motifs d'appelant, dans l'ordre d'insertion
	next    int      // prochaine entrée du ring à céder
}

func newNeedStore() *needStore {
	return &needStore{entries: make(map[string]needNode)}
}

// reset vide le cache. Réservé aux tests : un motif épinglé y est recalculé au
// prochain appel. La méthode prend le verrou plutôt que de réassigner la
// variable, qu'un autre test pourrait lire en parallèle.
func (s *needStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = make(map[string]needNode)
	s.ring = nil
	s.next = 0
}

var needCache = newNeedStore()

func patternNeed(re *regexp.Regexp) needNode {
	key := re.String()
	needCache.mu.RLock()
	n, ok := needCache.entries[key]
	needCache.mu.RUnlock()
	if ok {
		return n
	}
	n = computeNeed(re)
	_, pinned := builtinNeedSources[key]
	needCache.mu.Lock()
	defer needCache.mu.Unlock()
	if _, ok := needCache.entries[key]; ok {
		return needCache.entries[key]
	}
	if pinned {
		needCache.entries[key] = n
		return n
	}
	if len(needCache.ring) < needCacheLimit {
		needCache.ring = append(needCache.ring, key)
	} else {
		delete(needCache.entries, needCache.ring[needCache.next])
		needCache.ring[needCache.next] = key
		needCache.next = (needCache.next + 1) % needCacheLimit
	}
	needCache.entries[key] = n
	return n
}

// computeNeed dérive la condition nécessaire de l'AST du motif. Un motif dont
// la condition ne peut pas être établie avec certitude donne needAlways.
func computeNeed(re *regexp.Regexp) needNode {
	expr := re.String()
	perl, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		return needNode{op: needAlways}
	}
	need := needOf(perl)
	// regexp.CompilePOSIX compile le même texte dans un autre dialecte, où
	// l'AST diffère. On ne filtre que si les deux lectures s'accordent (ou si
	// le motif n'est pas du tout valide en POSIX, donc compile en Perl).
	if posix, err := syntax.Parse(expr, syntax.POSIX); err == nil {
		if !need.equal(needOf(posix)) {
			return needNode{op: needAlways}
		}
	}
	return need
}

func needOf(re *syntax.Regexp) needNode {
	switch re.Op {
	case syntax.OpNoMatch:
		return needNode{op: needNever}
	case syntax.OpEmptyMatch, syntax.OpAnyCharNotNL, syntax.OpAnyChar,
		syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return needNode{op: needAlways}
	case syntax.OpLiteral:
		if len(re.Rune) == 0 {
			return needNode{op: needAlways}
		}
		folded := re.Flags&syntax.FoldCase != 0
		runes := make([]rune, len(re.Rune))
		for i, r := range re.Rune {
			if folded {
				r = foldRune(r)
			}
			runes[i] = r
		}
		return needNode{op: needLit, lit: string(runes), folded: folded}
	case syntax.OpCharClass:
		return needNode{op: needAlways}
	case syntax.OpCapture, syntax.OpPlus:
		return needOf(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min < 1 {
			return needNode{op: needAlways}
		}
		return repeatNeed(needOf(re.Sub[0]), re.Min)
	case syntax.OpQuest, syntax.OpStar:
		return needNode{op: needAlways}
	case syntax.OpConcat:
		subs := make([]needNode, 0, len(re.Sub))
		for _, s := range re.Sub {
			subs = append(subs, needOf(s))
		}
		return needAndOf(subs)
	case syntax.OpAlternate:
		subs := make([]needNode, 0, len(re.Sub))
		for _, s := range re.Sub {
			subs = append(subs, needOf(s))
		}
		return needOrOf(subs)
	}
	return needNode{op: needAlways}
}

// repeatNeed renforce une condition répétée au moins min fois : une demande
// de littéral demande min occurrences de plus, un « et » demande chacune de
// ses exigences répétée, un compte déjà établi est multiplié. Pour un « ou »
// à k branches, min itérations se répartissent sur ces branches : l'une d'elles
// en fournit au moins ceil(min/k) (principe des tiroirs), et sa condition vaut
// avec cette multiplicité. Les itérations qui choisissent une autre branche ne
// peuvent pas compter pour elle — retenir une seule branche sans diviser
// écarterait un match mixte comme « foo BAR foo » pour (?:foo|BAR){3}.
func repeatNeed(n needNode, min int) needNode {
	if min < 2 {
		return n
	}
	switch n.op {
	case needAlways, needNever:
		return n
	case needLit:
		return needNode{op: needLitN, lit: n.lit, folded: n.folded, count: min}
	case needLitN:
		return needNode{op: needLitN, lit: n.lit, folded: n.folded, count: n.count * min}
	case needAnd:
		subs := make([]needNode, len(n.subs))
		for i, s := range n.subs {
			subs[i] = repeatNeed(s, min)
		}
		return needAndOf(subs)
	case needOr:
		k := len(n.subs)
		per := (min + k - 1) / k
		subs := make([]needNode, k)
		for i, s := range n.subs {
			subs[i] = repeatNeed(s, per)
		}
		return needOrOf(subs)
	}
	return n
}

// needAndOf construit la conjonction des conditions en comptant, pour chaque
// littéral, le total des occurrences exigées : le même littéral demandé par
// deux sous-expressions de la concaténation doit apparaître deux fois dans le
// texte.
func needAndOf(subs []needNode) needNode {
	out := make([]needNode, 0, len(subs))
	for _, s := range subs {
		switch s.op {
		case needAlways:
			continue
		case needNever:
			return needNode{op: needNever}
		case needAnd:
			out = append(out, s.subs...)
		default:
			out = append(out, s)
		}
	}
	return combineAnd(out)
}

// combineAnd regroupe les demandes de littéraux identiques en un seul
// needLitN dont le compte additionne leurs occurrences, puis simplifie.
func combineAnd(subs []needNode) needNode {
	var counts []needNode
	var rest []needNode
	for _, s := range subs {
		switch s.op {
		case needLit, needLitN:
			count := s.count
			if count == 0 {
				count = 1
			}
			merged := false
			for i := range counts {
				if counts[i].lit == s.lit && counts[i].folded == s.folded {
					counts[i].count += count
					merged = true
					break
				}
			}
			if !merged {
				counts = append(counts, needNode{op: needLitN, lit: s.lit, folded: s.folded, count: count})
			}
		default:
			rest = append(rest, s)
		}
	}
	out := make([]needNode, 0, len(counts)+len(rest))
	for _, c := range counts {
		if c.count > 1 {
			out = append(out, c)
		} else {
			out = append(out, needNode{op: needLit, lit: c.lit, folded: c.folded})
		}
	}
	out = append(out, rest...)
	switch len(out) {
	case 0:
		return needNode{op: needAlways}
	case 1:
		return out[0]
	}
	return needNode{op: needAnd, subs: out}
}

func needOrOf(subs []needNode) needNode {
	out := make([]needNode, 0, len(subs))
	for _, s := range subs {
		switch s.op {
		case needAlways:
			return needNode{op: needAlways}
		case needNever:
			continue
		case needOr:
			out = append(out, s.subs...)
		default:
			out = append(out, s)
		}
	}
	switch len(out) {
	case 0:
		return needNode{op: needNever}
	case 1:
		return out[0]
	}
	return needNode{op: needOr, subs: out}
}

// equal compare deux conditions à la lettre près : deux lectures d'un même
// motif qui n'en donnent pas exactement la même sont traitées comme douteuses.
func (n needNode) equal(o needNode) bool {
	if n.op != o.op || n.lit != o.lit || n.count != o.count || n.folded != o.folded || len(n.subs) != len(o.subs) {
		return false
	}
	for i := range n.subs {
		if !n.subs[i].equal(o.subs[i]) {
			return false
		}
	}
	return true
}

// RegexPrefilter évalue sur un texte donné si un motif peut y trouver un
// match. Le texte replié n'est calculé que si un motif en a besoin.
//
// Un RegexPrefilter est sûr en concurrence : plusieurs goroutines peuvent
// appeler MightMatch sur le même préfiltre (le repli du texte est calculé une
// fois). Il porte un compteur non copiable : créer un préfiltre par texte avec
// NewRegexPrefilter et le passer par pointeur.
type RegexPrefilter struct {
	text     string
	foldOnce sync.Once
	folded   string
}

func (f *RegexPrefilter) foldText() string {
	f.foldOnce.Do(func() { f.folded = foldString(f.text) })
	return f.folded
}

// NewRegexPrefilter prépare le préfiltre d'un texte. Plusieurs motifs peuvent
// ensuite être testés sans recalculer le repli du texte, y compris depuis
// plusieurs goroutines.
func NewRegexPrefilter(text string) *RegexPrefilter {
	return &RegexPrefilter{text: text}
}

// MightMatch rapporte si le motif peut trouver un match dans le texte. Un
// retour false garantit qu'aucun match n'existe : la condition testée est
// nécessaire, jamais seulement probable.
func (f *RegexPrefilter) MightMatch(p RegexPattern) bool {
	if p.Re == nil {
		return false
	}
	return f.eval(patternNeed(p.Re))
}

func (f *RegexPrefilter) eval(n needNode) bool {
	switch n.op {
	case needAlways:
		return true
	case needNever:
		return false
	case needLit:
		if n.folded {
			return strings.Contains(f.foldText(), n.lit)
		}
		return strings.Contains(f.text, n.lit)
	case needLitN:
		haystack := f.text
		if n.folded {
			haystack = f.foldText()
		}
		// Les occurrences sont comptées sans chevauchement : chaque tour
		// avance d'au moins la longueur du littéral, donc les positions
		// comptées sont distinctes.
		left := n.count
		for i := 0; left > 0; {
			j := strings.Index(haystack[i:], n.lit)
			if j < 0 {
				return false
			}
			i += j + len(n.lit)
			left--
		}
		return true
	case needAnd:
		for _, s := range n.subs {
			if !f.eval(s) {
				return false
			}
		}
		return true
	case needOr:
		for _, s := range n.subs {
			if f.eval(s) {
				return true
			}
		}
		return false
	}
	return true
}
