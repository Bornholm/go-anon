package ner

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Le préfiltre ne doit jamais écarter un motif qui matche : pour chacun des
// textes ci-dessous, MightMatch est vrai dès que l'expression trouve un match,
// et faux seulement quand elle n'en trouve aucun.
func TestRegexPrefilterNeverHidesAMatch(t *testing.T) {
	patterns := []string{
		`[1-9]\d (?:janv|févr|mars|avr|mai|juin|juil|août|sept|oct|nov|déc)[a-z]* \d{4}`,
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
	// Le repli du moteur n'est pas strings.ToLower : le s long (\u017f) se
	// replie sur S, et le sigma final (\u03c2) sur \u03a3, alors que ToLower les
	// laisse tels quels. Un motif qui porte le s long matche un texte en S.
	longSPattern := RegexPattern{Re: regexp.MustCompile("(?i)\u017fhibboleth"), EntityType: "X"}
	if !longSPattern.Re.MatchString("SHIBBOLETH") {
		t.Fatal("le s long doit matcher le motif replié")
	}
	if !NewRegexPrefilter("SHIBBOLETH").MightMatch(longSPattern) {
		t.Error("le texte en majuscules doit passer le préfiltre du motif au s long")
	}
	if !NewRegexPrefilter("\u017fhibboleth").MightMatch(pat) {
		t.Error("le texte au s long doit répondre au littéral replié sur S")
	}
	sigma := RegexPattern{Re: regexp.MustCompile("(?i)\u03bf\u03b4\u03bf\u03c2"), EntityType: "X"}
	if !sigma.Re.MatchString("\u039f\u0394\u039f\u03a3") {
		t.Fatal("le motif au sigma final doit matcher le texte en majuscules")
	}
	if !NewRegexPrefilter("\u03bf\u03b4\u03bf\u03c2").MightMatch(sigma) {
		t.Error("un texte en minuscules à sigma final doit passer le préfiltre")
	}
	if !NewRegexPrefilter("\u039f\u0394\u039f\u03a3").MightMatch(sigma) {
		t.Error("un texte en majuscules à sigma doit passer le préfiltre")
	}
}

// Un préfiltre est réutilisable depuis plusieurs goroutines : le repli du
// texte n'est calculé qu'une fois et sans course.
func TestRegexPrefilterConcurrentMightMatch(t *testing.T) {
	folded := RegexPattern{Re: regexp.MustCompile(`(?i)shibboleth`), EntityType: "X"}
	plain := RegexPattern{Re: regexp.MustCompile(`AKIA[0-9A-Z]{16}`), EntityType: "X"}
	texts := []string{"un SHIBBOLETH bizarre", "la clé AKIAIOSFODNN7EXAMPLE traîne", "rien"}
	for _, text := range texts {
		prefilter := NewRegexPrefilter(text)
		want := prefilter.MightMatch(folded) && prefilter.MightMatch(plain)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					if got := prefilter.MightMatch(folded) && prefilter.MightMatch(plain); got != want {
						t.Errorf("MightMatch = %v, want %v", got, want)
						return
					}
				}
			}()
		}
		wg.Wait()
	}
}

// La garde compare la lecture Perl et la lecture POSIX de l'AST : quand les
// deux donnent des conditions différentes, le motif n'est pas filtré.
func TestRegexPrefilterUnfilteredWhenDialectsDisagree(t *testing.T) {
	// En Perl, a+? exige un « a » ; en POSIX, le ? est un opérateur à part et
	// l'analyse donne une condition vide. La garde doit laisser passer.
	re := regexp.MustCompile(`a+?`)
	if need := computeNeed(re); need.op != needAlways {
		t.Fatalf("a+? : condition %v, la garde Perl/POSIX aurait dû donner needAlways", need)
	}
	if NewRegexPrefilter("x").MightMatch(RegexPattern{Re: re, EntityType: "X"}) != true {
		t.Fatal("le motif doit toujours passer le préfiltre")
	}
	// Un motif sans échappement propre à Perl (même lecture des deux côtés)
	// reste filtré.
	if need := computeNeed(regexp.MustCompile(`a{2}`)); need.op != needLitN {
		t.Fatalf("a{2} : condition %v, attendu un littéral compté", need)
	}
}

// Chaque motif fourni par la bibliothèque garde son rapport de vérification
// complet : le préfiltre n'en cache aucun et ne change aucun littéral trouvé.
func TestRegexPrefilterPreservesBuiltinAndSecretMatches(t *testing.T) {
	patterns := append(append([]RegexPattern(nil), BuiltinRegexPatterns...), SecretPatterns()...)
	if len(patterns) == 0 {
		t.Fatal("aucun motif fourni par la bibliothèque")
	}
	texts := []string{
		"",
		"rien qui matche ici",
		"Écrire à alice@example.com ou bob@example.org",
		"Né le 12/03/1980 à Dijon, NIR 1 80 03 75 116 053 12",
		"IBAN FR76 3000 6000 0112 3456 7890 189",
		"SIRET 732 829 320 00074, TVA FR 12 345 678 901",
		"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"clé AKIAIOSFODNN7EXAMPLE et ghp_1234567890abcdef1234567890abcdef1234",
		"OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890abcdef",
		"postgres://user:hunter2secret@db.example.com/xolo",
		"password=correct horse battery staple",
		"192.168.1.10 et 2001:db8::1",
		"Carte 4111 1111 1111 1111",
		"+33 6 12 34 56 78",
		"dossier J-2023-0042 du 5 mars 2024",
	}
	for _, p := range patterns {
		if p.Re == nil {
			continue
		}
		for _, text := range texts {
			want := len(p.Re.FindAllStringSubmatchIndex(text, -1))
			prefilter := NewRegexPrefilter(text)
			got := 0
			if prefilter.MightMatch(p) {
				got = want
			}
			if got != want {
				t.Errorf("motif %q sur %q : le préfiltre écarte %d correspondance(s)", p.Re.String(), text, want)
			}
			// L'entrée du cache suit la source du motif, et les motifs de la
			// bibliothèque y restent épinglés.
			needCache.mu.RLock()
			_, cached := needCache.entries[p.Re.String()]
			needCache.mu.RUnlock()
			if !cached {
				t.Errorf("motif %q absent du cache des conditions", p.Re.String())
			}
		}
	}

	// Un préfiltre toujours vrai passerait tout le contrôle ci-dessus : on
	// fixe aussi le sens attendu, quelques motifs intégrés écartés sur un
	// texte neutre. Ce sont des conditions nécessaires dérivées de leur AST
	// (littéral requis absent), pas des heuristiques.
	neutral := NewRegexPrefilter("rien qui matche ici")
	skipped := 0
	for _, p := range patterns {
		if p.Re == nil {
			continue
		}
		switch p.Re.String() {
		case reAWSKeyID.String(), reJWT.String(), reOpenAIKey.String():
			skipped++
			if neutral.MightMatch(p) {
				t.Errorf("motif %q gardé sur un texte sans son littéral requis", p.Re.String())
			}
		}
	}
	if skipped != 3 {
		t.Fatalf("expected the three built-in secret patterns to be exercised, got %d", skipped)
	}
	// La condition dérivée n'est pas un ensemble de motifs écrits à la main :
	// un motif à littéral absent est écarté aussi.
	if neutral.MightMatch(RegexPattern{Re: regexp.MustCompile(`IBAN`), EntityType: "X"}) {
		t.Error("un motif à littéral absent doit être écarté")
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
	needCache.reset()
	t.Cleanup(needCache.reset)

	ephemeral := regexp.MustCompile(`(?i)un motif éphémère pour le cache`)
	for i := 0; i < 3; i++ {
		NewRegexPrefilter("rien").MightMatch(RegexPattern{Re: ephemeral, EntityType: "X"})
	}
	needCache.mu.RLock()
	got := len(needCache.entries)
	needCache.mu.RUnlock()
	if got != 1 {
		t.Errorf("un même motif recompilé a laissé %d entrées", got)
	}

	for i := 0; i < needCacheLimit+10; i++ {
		re := regexp.MustCompile(`motif-` + strconv.Itoa(i) + `-qui-ne-matche-rien`)
		NewRegexPrefilter("rien").MightMatch(RegexPattern{Re: re, EntityType: "X"})
	}
	needCache.mu.RLock()
	got = len(needCache.entries)
	needCache.mu.RUnlock()
	if got > needCacheLimit {
		t.Errorf("le cache dépasse sa borne : %d > %d", got, needCacheLimit)
	}

	pat := BuiltinRegexPatterns[0]
	NewRegexPrefilter("rien").MightMatch(pat)
	needCache.mu.RLock()
	_, ok := needCache.entries[pat.Re.String()]
	needCache.mu.RUnlock()
	if !ok {
		t.Error("un motif intégré n'est plus mis en cache après saturation")
	}
}
