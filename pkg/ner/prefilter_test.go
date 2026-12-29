package ner

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Le préfiltre ne doit jamais écarter un motif qui matche : pour chacun des
// textes ci-dessous, MightMatch est vrai dès que l'expression trouve un match,
// et faux seulement quand elle n'en trouve aucun.
func TestRegexPrefilterNeverHidesAMatch(t *testing.T) {
	patterns := []string{
		`AKIA[0-9A-Z]{16}`,
		`(?i)Bearer\s+([A-Za-z0-9_\-.+/=]{20,})`,
		`(?im)^[ \t]*(?:export[ \t]+)?["']?(?:[a-zA-Z_][\w.\-]*)?(?:password|passphrase)[ \t]*[=:][ \t]*(\S{4,})`,
		`:`,
		`a{7}`,
		`(?:ab:){7}x`,
		`(?:foo|BAR){3,}baz`,
		`(?i)(?:né\p{Zs}+le|date de naissance)\p{Zs}*:?\p{Zs}*\d{2}/\d{2}/\d{4}`,
		`\bFR\p{Zs}?[0-9A-HJ-NP-Z]{2}\p{Zs}?\d{3}\p{Zs}?\d{3}\p{Zs}?\d{3}\b`,
		`(?i)straße`,
		`\d{2}:\d{2}:\d{2}`,
	}
	texts := []string{
		"",
		"rien qui matche ici",
		"la clé AKIAIOSFODNN7EXAMPLE traîne",
		"Authorization: bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"PASSWORD=hunter2",
		"un seul ':' dans cette ligne",
		"sept a : aaaaaaa",
		"six a : aaaaaa",
		"ab:ab:ab:ab:ab:ab:ab:x",
		"ab:ab:ab:ab:ab:ab:x",
		"foo foo foo baz",
		"FOO foo bar foo BAR baz",
		"foo bar baz",
		"Né le 12/03/1980 à Dijon",
		"né le 1er janvier",
		"FR 12 345 678 901",
		"une adresse STRASSE et une autre straße",
		"STRASSE",
		"12:34:56",
		"12:34",
		"le dossier suit son cours. Le dossier suit son cours.",
	}
	for _, p := range patterns {
		re := regexp.MustCompile(p)
		pat := RegexPattern{Re: re, EntityType: "X"}
		for _, text := range texts {
			matches := len(re.FindAllStringSubmatchIndex(text, -1)) > 0
			got := NewRegexPrefilter(text).MightMatch(pat)
			if matches && !got {
				t.Errorf("motif %q : match caché par le préfiltre dans %q", p, text)
			}
			if !matches && got {
				t.Logf("motif %q : laissé passer sans match dans %q (permis)", p, text)
			}
		}
	}
}

// Une répétition ou une concaténation qui exige le même littéral sept fois ne
// peut pas se contenter d'une seule occurrence dans le texte.
func TestRegexPrefilterCountsRepeatedLiterals(t *testing.T) {
	re := regexp.MustCompile(`(?:a:){7}`)
	pat := RegexPattern{Re: re, EntityType: "X"}
	if NewRegexPrefilter("a:").MightMatch(pat) {
		t.Error(`(?:a:){7} : une seule occurrence de "a:" ne satisfait pas sept répétitions`)
	}
	if !NewRegexPrefilter(strings.Repeat("a:", 7)).MightMatch(pat) {
		t.Error(`(?:a:){7} : sept occurrences doivent passer le préfiltre`)
	}

	// Une alternative répétée peut mélanger ses branches : la condition d'une
	// seule branche ne peut pas être exigée min fois.
	mixed := regexp.MustCompile(`(?:foo|BAR){3}baz`)
	mixedPat := RegexPattern{Re: mixed, EntityType: "X"}
	if !NewRegexPrefilter("foo BAR foo baz").MightMatch(mixedPat) {
		t.Error(`(?:foo|BAR){3}baz : un match qui alterne les branches est caché`)
	}

	// Une répétition imbriquée additionne les comptes exigés.
	nested := regexp.MustCompile(`(?:(?:a:){2}){3}`)
	nestedPat := RegexPattern{Re: nested, EntityType: "X"}
	if NewRegexPrefilter(strings.Repeat("a:", 5)).MightMatch(nestedPat) {
		t.Error(`(?:(?:a:){2}){3} : cinq occurrences ne satisfont pas six répétitions`)
	}
	if !NewRegexPrefilter(strings.Repeat("a:", 6)).MightMatch(nestedPat) {
		t.Error(`(?:(?:a:){2}){3} : six occurrences doivent passer le préfiltre`)
	}

	// Le même littéral demandé par deux branches d'une concaténation compte
	// pour deux occurrences distinctes dans le texte.
	concat := regexp.MustCompile(`ab.*ab`)
	concatPat := RegexPattern{Re: concat, EntityType: "X"}
	if NewRegexPrefilter("xxabxx").MightMatch(concatPat) {
		t.Error(`ab.*ab : une seule occurrence de "ab" ne peut pas satisfaire deux littéraux`)
	}
	if !NewRegexPrefilter("ab et ab").MightMatch(concatPat) {
		t.Error(`ab.*ab : deux occurrences doivent passer le préfiltre`)
	}
}

// Les littéraux repliés (?i) sont cherchés dans le texte replié.
func TestRegexPrefilterFoldedLiterals(t *testing.T) {
	pat := RegexPattern{Re: regexp.MustCompile(`(?i)shibboleth`), EntityType: "X"}
	if NewRegexPrefilter("S H I B B O L E T H").MightMatch(pat) {
		t.Error("un texte sans le mot ne doit pas passer")
	}
	if !NewRegexPrefilter("un SHIBBOLETH bizarre").MightMatch(pat) {
		t.Error("le texte replié doit contenir le littéral")
	}
	// \u017F (s long) se replie sur S dans un motif (?i).
	if !NewRegexPrefilter("SHIBBOLETH").MightMatch(pat) {
		t.Error("un texte en majuscules doit répondre au littéral replié")
	}
}

func TestRegexPrefilterBooleanAlgebra(t *testing.T) {
	// Une classe de caractères ne se lit pas dans l'AST : le préfiltre
	// laisse toujours passer, même quand aucun chiffre n'est présent.
	always := RegexPattern{Re: regexp.MustCompile(`\d+`), EntityType: "X"}
	if !NewRegexPrefilter("aucun chiffre").MightMatch(always) {
		t.Error("un motif à classe de caractères seulement doit toujours passer")
	}
}

// Le cache des conditions est borné, et un motif éphémère recompilé n'en
// ajoute pas une entrée par pointeur : seule la source compte. Les motifs
// intégrés, eux, restent servis par le cache quelle que soit la charge.
func TestRegexPrefilterCacheIsBoundedBySource(t *testing.T) {
	previous := needCache
	needCache = newNeedStore()
	t.Cleanup(func() { needCache = previous })

	ephemeral := regexp.MustCompile(`(?i)un motif éphémère pour le cache`)
	for i := 0; i < 3; i++ {
		NewRegexPrefilter("rien").MightMatch(RegexPattern{Re: ephemeral, EntityType: "X"})
	}
	if got := len(needCache.entries); got != 1 {
		t.Errorf("un même motif recompilé a laissé %d entrées", got)
	}

	for i := 0; i < needCacheLimit+10; i++ {
		re := regexp.MustCompile(`motif-` + strconv.Itoa(i) + `-qui-ne-matche-rien`)
		NewRegexPrefilter("rien").MightMatch(RegexPattern{Re: re, EntityType: "X"})
	}
	if got := len(needCache.entries); got > needCacheLimit {
		t.Errorf("le cache dépasse sa borne : %d > %d", got, needCacheLimit)
	}

	pat := BuiltinRegexPatterns[0]
	NewRegexPrefilter("rien").MightMatch(pat)
	if _, ok := needCache.entries[pat.Re.String()]; !ok {
		t.Error("un motif intégré n'est plus mis en cache après saturation")
	}
}
