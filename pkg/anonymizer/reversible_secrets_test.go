package anonymizer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/ner"
)

// Sous WithReversibleSecrets, un secret reçoit le placeholder de la stratégie,
// entre dans le mapping et revient par Deanonymize : un agent qui réécrit le
// fichier lu y remet la valeur d'origine.
func TestReversibleSecrets_RoundTrip(t *testing.T) {
	original := "token = " + fakeGitHubToken + "\nJean Dupont le réutilise : " + fakeGitHubToken
	entities := []ner.Entity{
		spanEntity(original, fakeGitHubToken, ner.TypeAPIKey),
		spanEntity(original, "Jean Dupont", ner.TypePER),
		spanEntityAfter(original, fakeGitHubToken, strings.LastIndex(original, fakeGitHubToken), ner.TypeAPIKey),
	}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})
	session := NewSession()

	result, err := anon.Anonymize(context.Background(), original,
		WithSession(session), WithReversibleSecrets(), WithStrictVerification())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if strings.Contains(result.Text, fakeGitHubToken) {
		t.Fatalf("le secret subsiste dans le texte anonymisé : %q", result.Text)
	}
	if strings.Contains(result.Text, redactedSuffix) {
		t.Errorf("un marqueur irréversible a été posé : %q", result.Text)
	}
	placeholder := result.OriginalToPlaceholder[fakeGitHubToken]
	if placeholder == "" || !strings.Contains(placeholder, typeToLabel(ner.TypeAPIKey)) {
		t.Fatalf("placeholder du secret = %q, mapping %v", placeholder, result.OriginalToPlaceholder)
	}
	if strings.Count(result.Text, placeholder) != 2 {
		t.Errorf("les deux occurrences doivent partager le placeholder : %q", result.Text)
	}
	if session.Mapping[placeholder] != fakeGitHubToken {
		t.Errorf("le secret n'est pas dans la session : %v", session.Mapping)
	}

	restored, err := Deanonymize(result.Text, result.Mapping)
	if err != nil {
		t.Fatalf("Deanonymize: %v", err)
	}
	if restored != original {
		t.Errorf("round-trip = %q, want %q", restored, original)
	}

	// La forme de surface reste masquée dans Result.Entities.
	for _, e := range result.Entities {
		if e.Text == fakeGitHubToken {
			t.Error("la forme de surface du secret est exposée dans Result.Entities")
		}
	}
}

// Un SessionState sérialisé porte le secret et le restaure, ce qui est le prix
// de l'option ; un second appel sur la session restaurée réutilise le
// placeholder.
func TestReversibleSecrets_SurviveSessionState(t *testing.T) {
	original := "clé " + fakeGitHubToken
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})

	session := NewSession()
	first, err := anon.Anonymize(context.Background(), original, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	restored, err := NewSessionFromState(session.State())
	if err != nil {
		t.Fatalf("NewSessionFromState: %v", err)
	}
	second, err := anon.Anonymize(context.Background(), original, WithSession(restored), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if first.Text != second.Text {
		t.Errorf("placeholder instable : %q puis %q", first.Text, second.Text)
	}
}

// Sous Redact, le secret est caviardé comme le reste : l'option ne rend rien
// réversible quand la stratégie elle-même ne l'est pas.
func TestReversibleSecrets_RedactStaysIrreversible(t *testing.T) {
	original := "clé " + fakeGitHubToken + " fin."
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: Redact})

	result, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if strings.Contains(result.Text, fakeGitHubToken) {
		t.Errorf("le secret subsiste : %q", result.Text)
	}
	for placeholder, value := range result.Mapping {
		if value == fakeGitHubToken || strings.Contains(placeholder, fakeGitHubToken) {
			t.Error("le secret est entré dans le mapping sous Redact")
		}
	}
}

// Sans l'option, rien ne change : le marqueur fixe, hors mapping.
func TestReversibleSecrets_OffByDefault(t *testing.T) {
	original := "clé " + fakeGitHubToken
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace})

	result, err := anon.Anonymize(context.Background(), original)
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if !strings.Contains(result.Text, string(ner.TypeAPIKey)+redactedSuffix) {
		t.Errorf("marqueur de caviardage attendu : %q", result.Text)
	}
	if len(result.Mapping) != 0 {
		t.Errorf("mapping = %v, want vide", result.Mapping)
	}
	if _, err := Deanonymize(result.Text, result.Mapping); errors.Is(err, ErrIncompleteMapping) {
		t.Errorf("le marqueur irréversible doit rester hors du contrôle de complétude : %v", err)
	}
}

// Le round-trip vaut sous chaque stratégie réversible, avec et sans cache de
// cohérence, avec et sans index dérivé : la valeur revient octet pour octet.
func TestReversibleSecrets_RoundTripAcrossStrategies(t *testing.T) {
	original := "token = " + fakeGitHubToken + " ; Jean Dupont ; encore " + fakeGitHubToken
	for _, tc := range []struct {
		name   string
		config Config
		opts   []AnonymizeOption
	}{
		{"TagReplace", Config{Strategy: TagReplace}, nil},
		{"TagReplace consistent", Config{Strategy: TagReplace, ConsistentMap: true}, nil},
		{"Consistent keyed", Config{Strategy: Consistent, ConsistentMap: true}, []AnonymizeOption{WithIndexKey(testHashKey)}},
		{"Hash", Config{Strategy: Hash}, []AnonymizeOption{WithHashKey(testHashKey)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := strings.Index(original, fakeGitHubToken)
			entities := []ner.Entity{
				spanEntity(original, fakeGitHubToken, ner.TypeAPIKey),
				spanEntity(original, "Jean Dupont", ner.TypePER),
				spanEntityAfter(original, fakeGitHubToken, first+1, ner.TypeAPIKey),
			}
			anon := New(&mockRecognizer{entities: entities}, tc.config)
			opts := append([]AnonymizeOption{WithSession(NewSession()), WithReversibleSecrets()}, tc.opts...)
			result, err := anon.Anonymize(context.Background(), original, opts...)
			if err != nil {
				t.Fatalf("Anonymize: %v", err)
			}
			if strings.Contains(result.Text, fakeGitHubToken) {
				t.Fatalf("le secret subsiste : %q", result.Text)
			}
			restored, err := Deanonymize(result.Text, result.Mapping)
			if err != nil {
				t.Fatalf("Deanonymize: %v", err)
			}
			if restored != original {
				t.Errorf("round-trip = %q, want %q", restored, original)
			}
			// Un seul placeholder pour les deux occurrences, et pas d'entrée
			// orpheline qui dupliquerait la valeur.
			var secretEntries int
			for _, value := range result.Mapping {
				if value == fakeGitHubToken {
					secretEntries++
				}
			}
			if secretEntries != 1 {
				t.Errorf("le secret occupe %d entrées de mapping, want 1 : %v", secretEntries, result.Mapping)
			}
		})
	}
}

// Deux secrets égaux à la casse près sont deux valeurs : chacun son
// placeholder, et chacun revient tel quel, y compris d'un appel à l'autre sur
// une session restaurée.
func TestReversibleSecrets_CaseVariantsStayDistinct(t *testing.T) {
	const upper, lower = "PASSWORD=Secret123", "PASSWORD=secret123"
	original := upper + "\n" + lower + "\n"
	for _, tc := range []struct {
		name string
		opts []AnonymizeOption
	}{
		{"sequential", nil},
		{"keyed", []AnonymizeOption{WithIndexKey(testHashKey)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entities := []ner.Entity{
				spanEntity(original, "Secret123", ner.TypeSecret),
				spanEntity(original, "secret123", ner.TypeSecret),
			}
			anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{ConsistencyPass()}})
			session := NewSession()
			opts := append([]AnonymizeOption{WithSession(session), WithReversibleSecrets()}, tc.opts...)
			result, err := anon.Anonymize(context.Background(), original, opts...)
			if err != nil {
				t.Fatalf("Anonymize: %v", err)
			}
			if result.OriginalToPlaceholder["Secret123"] == result.OriginalToPlaceholder["secret123"] {
				t.Fatalf("les deux secrets partagent un placeholder : %v", result.OriginalToPlaceholder)
			}
			restored, err := Deanonymize(result.Text, result.Mapping)
			if err != nil || restored != original {
				t.Fatalf("round-trip = %q (%v), want %q", restored, err, original)
			}

			restoredSession, err := NewSessionFromState(session.State())
			if err != nil {
				t.Fatalf("NewSessionFromState: %v", err)
			}
			opts = append([]AnonymizeOption{WithSession(restoredSession), WithReversibleSecrets()}, tc.opts...)
			again, err := anon.Anonymize(context.Background(), original, opts...)
			if err != nil {
				t.Fatalf("Anonymize: %v", err)
			}
			if again.Text != result.Text {
				t.Errorf("placeholders instables : %q puis %q", result.Text, again.Text)
			}
		})
	}
}

// Sous Redact, un secret confié à un CustomReplacer garde son entrée de
// mapping, comme tout type à CustomReplacer : le placeholder est celui de
// l'appelant.
func TestReversibleSecrets_RedactKeepsCustomReplacer(t *testing.T) {
	original := "clé " + fakeGitHubToken + " fin."
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{
		Strategy: Redact,
		CustomReplacers: map[ner.EntityType]ReplacerFunc{
			ner.TypeAPIKey: func(_ ner.Entity, i int) string { return "<CLE_" + string(rune('0'+i)) + ">" },
		},
	})
	result, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	restored, err := Deanonymize(result.Text, result.Mapping)
	if err != nil || restored != original {
		t.Errorf("round-trip = %q (%v), want %q", restored, err, original)
	}
	if result.Entities[0].Text == fakeGitHubToken {
		t.Error("la forme de surface du secret est exposée dans Result.Entities")
	}
}

// Une occurrence du secret restée en clair est qualifiée par son type.
func TestReversibleSecrets_LeakKeepsItsType(t *testing.T) {
	original := "clé " + fakeGitHubToken + " et " + fakeGitHubToken
	// Le recognizer ne voit que la première occurrence, et aucune passe ne
	// rattrape la seconde.
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, Passes: []AnonymizePass{}})
	_, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets(), WithStrictVerification())
	var verr *VerificationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want une VerificationError", err)
	}
	for _, leak := range verr.Report.Leaks {
		if leak.Kind == LeakKnownEntity && leak.Type != ner.TypeAPIKey {
			t.Errorf("fuite %+v : type %q, want %q", leak, leak.Type, ner.TypeAPIKey)
		}
	}
}

// ConsistencyPass rattrape une occurrence exacte d'un secret que le recognizer
// a manquée, jamais une variante de casse, qui est une autre valeur.
func TestReversibleSecrets_ConsistencyPassMatchesExactly(t *testing.T) {
	original := "PASSWORD=Secret123 puis Secret123 puis secret123"
	entities := []ner.Entity{spanEntity(original, "Secret123", ner.TypeSecret)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})
	result, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if strings.Contains(result.Text, "Secret123") {
		t.Errorf("l'occurrence exacte manquée subsiste : %q", result.Text)
	}
	if !strings.Contains(result.Text, "secret123") {
		t.Errorf("la variante de casse a été remplacée : %q", result.Text)
	}
	restored, err := Deanonymize(result.Text, result.Mapping)
	if err != nil || restored != original {
		t.Errorf("round-trip = %q (%v), want %q", restored, err, original)
	}
}

// Un secret confié à un CustomReplacer, dont le placeholder ne dit pas le type,
// reste hors du cache flou d'une session restaurée : une entité ordinaire égale
// à la casse près ne reçoit pas son placeholder et n'écrase pas sa valeur.
func TestReversibleSecrets_RestoredSessionKnowsItsSecrets(t *testing.T) {
	ctx := context.Background()
	replacers := map[ner.EntityType]ReplacerFunc{
		ner.TypeSecret: func(_ ner.Entity, i int) string { return "<SECRET_" + string(rune('0'+i)) + ">" },
	}
	first := "PASSWORD=Jupiter"
	secretAnon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(first, "Jupiter", ner.TypeSecret)}},
		Config{Strategy: TagReplace, ConsistentMap: true, CustomReplacers: replacers})
	session := NewSession()
	if _, err := secretAnon.Anonymize(ctx, first, WithSession(session), WithReversibleSecrets()); err != nil {
		t.Fatalf("Anonymize: %v", err)
	}

	state := session.State()
	if state.Version != sessionStateVersionWithSecrets || len(state.Secrets) != 1 || state.Secrets[0] != "Jupiter" {
		t.Fatalf("state = version %d, secrets %v ; want version %d and the secret listed", state.Version, state.Secrets, sessionStateVersionWithSecrets)
	}
	restored, err := NewSessionFromState(state)
	if err != nil {
		t.Fatalf("NewSessionFromState: %v", err)
	}

	second := "Rendez-vous à jupiter."
	locAnon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(second, "jupiter", ner.TypeLOC)}},
		Config{Strategy: TagReplace, ConsistentMap: true})
	result, err := locAnon.Anonymize(ctx, second, WithSession(restored), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if placeholder := result.OriginalToPlaceholder["jupiter"]; strings.HasPrefix(placeholder, "<SECRET_") {
		t.Errorf("le lieu a reçu le placeholder du secret : %q", placeholder)
	}
	if restored.Mapping["<SECRET_1>"] != "Jupiter" {
		t.Errorf("la valeur du secret a été écrasée : %v", restored.Mapping)
	}
}

// Un état sans secret reste en version 1, lisible par les versions
// antérieures.
func TestReversibleSecrets_StateWithoutSecretStaysVersion1(t *testing.T) {
	original := "Jean Dupont"
	anon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(original, "Jean Dupont", ner.TypePER)}}, Config{Strategy: TagReplace})
	session := NewSession()
	if _, err := anon.Anonymize(context.Background(), original, WithSession(session)); err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if st := session.State(); st.Version != 1 || st.Secrets != nil {
		t.Errorf("state = version %d, secrets %v ; want version 1 and no secrets", st.Version, st.Secrets)
	}
}

// Une forme déjà mise au mapping par une entité ordinaire garde son
// placeholder sous un secret de même forme, et devient un secret de la session.
func TestReversibleSecrets_SecretAfterAnOrdinaryEntityOfTheSameForm(t *testing.T) {
	original := "Rendez-vous à Jupiter.\nPASSWORD=Jupiter\n"
	entities := []ner.Entity{
		spanEntity(original, "Jupiter", ner.TypeLOC),
		spanEntityAfter(original, "Jupiter", strings.Index(original, "=")+1, ner.TypeSecret),
	}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})
	session := NewSession()
	result, err := anon.Anonymize(context.Background(), original, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	restored, err := Deanonymize(result.Text, result.Mapping)
	if err != nil || restored != original {
		t.Errorf("round-trip = %q (%v), want %q", restored, err, original)
	}
	if len(result.Mapping) != 1 {
		t.Errorf("mapping = %v, want a single entry", result.Mapping)
	}
	if st := session.State(); st.Version != sessionStateVersionWithSecrets || len(st.Secrets) != 1 {
		t.Errorf("state = version %d, secrets %v ; want the surface listed as a secret", st.Version, st.Secrets)
	}
}

// Un secret qui précède une entité ordinaire de même forme et de même priorité
// (EMAIL) partage son placeholder, sans seconde entrée de mapping, et la forme
// reste un secret de la session.
func TestReversibleSecrets_SecretBeforeAnOrdinaryEntityOfTheSameForm(t *testing.T) {
	const email = "jean@example.com"
	original := "PASSWORD=" + email + "\nÉcrire à " + email + "\n"
	entities := []ner.Entity{
		spanEntity(original, email, ner.TypeSecret),
		spanEntityAfter(original, email, strings.Index(original, "\n"), ner.TypeEMAIL),
	}
	// Sans passe : la passe de cohérence rattraperait l'occurrence et
	// masquerait un remplacement manqué.
	for _, consistent := range []bool{true, false} {
		anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: consistent, Passes: []AnonymizePass{}})
		session := NewSession()
		result, err := anon.Anonymize(context.Background(), original, WithSession(session), WithReversibleSecrets())
		if err != nil {
			t.Fatalf("Anonymize: %v", err)
		}
		if strings.Contains(result.Text, email) {
			t.Errorf("consistent=%v: une occurrence subsiste en clair : %q", consistent, result.Text)
		}
		restored, err := Deanonymize(result.Text, result.Mapping)
		if err != nil || restored != original {
			t.Errorf("consistent=%v: round-trip = %q (%v), want %q", consistent, restored, err, original)
		}
		if _, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets(), WithStrictVerification()); err != nil {
			t.Errorf("consistent=%v: vérification stricte : %v", consistent, err)
		}
		if len(result.Mapping) != 1 {
			t.Errorf("consistent=%v: mapping = %v, want a single entry", consistent, result.Mapping)
		}
		for _, e := range result.Entities {
			if e.Text == email {
				t.Errorf("consistent=%v: l'entité %s porte la valeur du secret dans Result.Entities", consistent, e.Type)
			}
		}
		if st := session.State(); st.Version != sessionStateVersionWithSecrets || len(st.Secrets) != 1 {
			t.Errorf("consistent=%v: state = version %d, secrets %v ; want the surface listed as a secret", consistent, st.Version, st.Secrets)
		}
	}
}

// D'un appel à l'autre : une entité ordinaire égale à un secret d'un appel
// antérieur reprend son placeholder, et la forme reste un secret.
func TestReversibleSecrets_OrdinaryEntityAfterASecretOfThePreviousCall(t *testing.T) {
	const email = "jean@example.com"
	ctx := context.Background()
	first := "PASSWORD=" + email
	second := "Écrire à " + email
	session := NewSession()
	secretAnon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(first, email, ner.TypeSecret)}}, Config{Strategy: TagReplace, ConsistentMap: true})
	firstResult, err := secretAnon.Anonymize(ctx, first, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	emailAnon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(second, email, ner.TypeEMAIL)}}, Config{Strategy: TagReplace, ConsistentMap: true})
	secondResult, err := emailAnon.Anonymize(ctx, second, WithSession(session), WithReversibleSecrets(), WithStrictVerification())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if strings.Contains(secondResult.Text, email) {
		t.Errorf("l'adresse subsiste en clair : %q", secondResult.Text)
	}
	// La forme reste un secret : Result.Entities la masque.
	for _, e := range secondResult.Entities {
		if e.Text == email {
			t.Errorf("l'entité %s porte la valeur du secret", e.Type)
		}
	}
	if firstResult.OriginalToPlaceholder[email] != secondResult.OriginalToPlaceholder[email] {
		t.Errorf("placeholders = %q puis %q, want le même", firstResult.OriginalToPlaceholder[email], secondResult.OriginalToPlaceholder[email])
	}
	if len(session.Mapping) != 1 {
		t.Errorf("mapping de session = %v, want une seule entrée", session.Mapping)
	}
	if st := session.State(); st.Version != sessionStateVersionWithSecrets || len(st.Secrets) != 1 {
		t.Errorf("state = version %d, secrets %v ; want la forme toujours secrète", st.Version, st.Secrets)
	}
}

// Sous Redact sans CustomReplacer, l'option est sans effet : le marqueur fixe,
// un mapping vide, et la passe de cohérence ne pose pas de placeholder typé
// sur une occurrence manquée.
func TestReversibleSecrets_RedactWithoutCustomReplacerIsInert(t *testing.T) {
	original := "clé " + fakeGitHubToken + " et " + fakeGitHubToken
	entities := []ner.Entity{spanEntity(original, fakeGitHubToken, ner.TypeAPIKey)}
	anon := New(&mockRecognizer{entities: entities}, Config{Strategy: Redact})
	result, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if !strings.HasPrefix(result.Text, "clé "+phOpen+string(ner.TypeAPIKey)+redactedSuffix+phClose) {
		t.Errorf("marqueur fixe attendu : %q", result.Text)
	}
	if strings.Contains(result.Text, typeToLabel(ner.TypeAPIKey)+"_1") {
		t.Errorf("un placeholder typé a été posé : %q", result.Text)
	}
	if len(result.Mapping) != 0 {
		t.Errorf("mapping = %v, want vide", result.Mapping)
	}
}

// Sous Redact, une entité ordinaire dont l'entrée est retirée ne fait pas
// perdre son statut à un secret de la session que représente encore le
// placeholder d'un appel antérieur.
func TestReversibleSecrets_RedactDroppedOrdinaryKeepsTheSecret(t *testing.T) {
	ctx := context.Background()
	replacers := map[ner.EntityType]ReplacerFunc{
		ner.TypeSecret: func(_ ner.Entity, i int) string { return "<SECRET_" + string(rune('0'+i)) + ">" },
	}
	session := NewSession()
	first := "PASSWORD=Jupiter"
	anon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(first, "Jupiter", ner.TypeSecret)}},
		Config{Strategy: Redact, CustomReplacers: replacers})
	if _, err := anon.Anonymize(ctx, first, WithSession(session), WithReversibleSecrets()); err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	second := "Rendez-vous à Jupiter."
	locAnon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(second, "Jupiter", ner.TypeLOC)}},
		Config{Strategy: Redact, CustomReplacers: replacers})
	result, err := locAnon.Anonymize(ctx, second, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	// Le lieu a la forme d'un secret de la session : Result.Entities la masque.
	for _, e := range result.Entities {
		if e.Text == "Jupiter" {
			t.Errorf("l'entité %s porte la valeur d'un secret de la session dans Result.Entities", e.Type)
		}
	}
	if st := session.State(); st.Version != sessionStateVersionWithSecrets || len(st.Secrets) != 1 {
		t.Errorf("state = version %d, secrets %v ; want the secret kept", st.Version, st.Secrets)
	}
}

// Sous ConsistentMap, une variante de casse ordinaire déjà au cache flou ne
// préempte pas la reprise exacte du placeholder d'un secret de même forme.
func TestReversibleSecrets_ExactSecretFormBeatsAnOrdinaryCaseVariant(t *testing.T) {
	ctx := context.Background()
	session := NewSession()
	call := func(text, surface string, typ ner.EntityType) *Result {
		t.Helper()
		anon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(text, surface, typ)}}, Config{Strategy: TagReplace, ConsistentMap: true})
		result, err := anon.Anonymize(ctx, text, WithSession(session), WithReversibleSecrets())
		if err != nil {
			t.Fatalf("Anonymize: %v", err)
		}
		return result
	}
	first := call("PASSWORD=Secret123", "Secret123", ner.TypeSecret)
	second := call("Lieu-dit secret123.", "secret123", ner.TypeLOC)
	// La forme exacte, deux fois : la reprise exacte tient d'un appel à
	// l'autre.
	for range 2 {
		again := call("Lieu-dit Secret123.", "Secret123", ner.TypeLOC)
		if again.OriginalToPlaceholder["Secret123"] != first.OriginalToPlaceholder["Secret123"] {
			t.Errorf("placeholder = %q, want celui du secret %q", again.OriginalToPlaceholder["Secret123"], first.OriginalToPlaceholder["Secret123"])
		}
		restored, err := Deanonymize(again.Text, session.Mapping)
		if err != nil || restored != "Lieu-dit Secret123." {
			t.Errorf("round-trip = %q (%v), want la forme exacte", restored, err)
		}
	}
	// La variante garde sa valeur.
	restored, err := Deanonymize(second.Text, session.Mapping)
	if err != nil || restored != "Lieu-dit secret123." {
		t.Errorf("round-trip de la variante = %q (%v), want secret123", restored, err)
	}
}

// Avec la passe de cohérence par défaut : une entité ordinaire qui porte la
// forme d'un secret ne fait pas rapprocher une variante de casse manquée, ni
// dans l'appel du secret, ni dans un appel suivant.
func TestReversibleSecrets_ConsistencyPassKeepsASharedSurfaceExact(t *testing.T) {
	ctx := context.Background()
	session := NewSession()
	check := func(text string, entities []ner.Entity) {
		t.Helper()
		anon := New(&mockRecognizer{entities: entities}, Config{Strategy: TagReplace, ConsistentMap: true})
		result, err := anon.Anonymize(ctx, text, WithSession(session), WithReversibleSecrets())
		if err != nil {
			t.Fatalf("Anonymize: %v", err)
		}
		if !strings.Contains(result.Text, "secret123") {
			t.Errorf("la variante manquée a été remplacée : %q", result.Text)
		}
		restored, err := Deanonymize(result.Text, session.Mapping)
		if err != nil || restored != text {
			t.Errorf("round-trip = %q (%v), want %q", restored, err, text)
		}
	}
	first := "PASSWORD=Secret123 au lieu-dit Secret123, pas secret123."
	check(first, []ner.Entity{
		spanEntity(first, "Secret123", ner.TypeSecret),
		spanEntityAfter(first, "Secret123", strings.Index(first, "lieu-dit"), ner.TypeLOC),
	})
	second := "Au lieu-dit Secret123, pas secret123."
	check(second, []ner.Entity{spanEntity(second, "Secret123", ner.TypeLOC)})
}

// Une entité ordinaire traitée avant le secret de même forme (typePriority)
// n'écrit pas la forme au cache flou : une variante de casse ordinaire d'un
// appel suivant reçoit son propre placeholder, et les deux valeurs reviennent.
func TestReversibleSecrets_OrdinaryBeforeItsSecretLeavesTheFuzzyCacheAlone(t *testing.T) {
	ctx := context.Background()
	session := NewSession()
	first := "Lieu-dit Secret123, PASSWORD=Secret123."
	anon := New(&mockRecognizer{entities: []ner.Entity{
		spanEntity(first, "Secret123", ner.TypeLOC),
		spanEntityAfter(first, "Secret123", strings.Index(first, "PASSWORD"), ner.TypeSecret),
	}}, Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{}})
	firstResult, err := anon.Anonymize(ctx, first, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	second := "Lieu-dit secret123."
	anon = New(&mockRecognizer{entities: []ner.Entity{spanEntity(second, "secret123", ner.TypeLOC)}},
		Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{}})
	secondResult, err := anon.Anonymize(ctx, second, WithSession(session), WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if secondResult.OriginalToPlaceholder["secret123"] == firstResult.OriginalToPlaceholder["Secret123"] {
		t.Errorf("la variante a reçu le placeholder du secret %q", firstResult.OriginalToPlaceholder["Secret123"])
	}
	for text, res := range map[string]*Result{first: firstResult, second: secondResult} {
		restored, err := Deanonymize(res.Text, session.Mapping)
		if err != nil || restored != text {
			t.Errorf("round-trip = %q (%v), want %q", restored, err, text)
		}
	}
}

// Une entrée du cache flou écrite avant que sa forme ne devienne un secret ne
// donne pas le placeholder du secret à une variante de casse.
func TestReversibleSecrets_FuzzyEntryWrittenBeforePromotion(t *testing.T) {
	ctx := context.Background()
	session := NewSession()
	call := func(text, surface string, typ ner.EntityType) *Result {
		t.Helper()
		anon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(text, surface, typ)}},
			Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{}})
		result, err := anon.Anonymize(ctx, text, WithSession(session), WithReversibleSecrets())
		if err != nil {
			t.Fatalf("Anonymize: %v", err)
		}
		return result
	}
	call("Lieu-dit Secret123.", "Secret123", ner.TypeLOC)
	secret := call("PASSWORD=Secret123", "Secret123", ner.TypeSecret)
	variant := call("Lieu-dit secret123.", "secret123", ner.TypeLOC)

	if variant.OriginalToPlaceholder["secret123"] == secret.OriginalToPlaceholder["Secret123"] {
		t.Errorf("la variante a reçu le placeholder du secret %q", secret.OriginalToPlaceholder["Secret123"])
	}
	restored, err := Deanonymize(secret.Text, session.Mapping)
	if err != nil || restored != "PASSWORD=Secret123" {
		t.Errorf("round-trip du secret = %q (%v)", restored, err)
	}
}

// Sous Redact, un secret à CustomReplacer qui partage sa forme avec une entité
// ordinaire passe par son CustomReplacer ; l'occurrence ordinaire reste
// caviardée.
func TestReversibleSecrets_RedactCustomReplacerWithASharedSurface(t *testing.T) {
	original := "Lieu-dit Jupiter, PASSWORD=Jupiter"
	anon := New(&mockRecognizer{entities: []ner.Entity{
		spanEntity(original, "Jupiter", ner.TypeLOC),
		spanEntityAfter(original, "Jupiter", strings.Index(original, "PASSWORD"), ner.TypeSecret),
	}}, Config{Strategy: Redact, Passes: []AnonymizePass{}, CustomReplacers: map[ner.EntityType]ReplacerFunc{
		ner.TypeSecret: func(_ ner.Entity, i int) string { return "<SECRET_" + string(rune('0'+i)) + ">" },
	}})
	result, err := anon.Anonymize(context.Background(), original, WithReversibleSecrets())
	if err != nil {
		t.Fatalf("Anonymize: %v", err)
	}
	if !strings.HasSuffix(result.Text, "PASSWORD=<SECRET_1>") {
		t.Errorf("CustomReplacer attendu sur le secret : %q", result.Text)
	}
	if strings.Contains(result.Text, "Jupiter") {
		t.Errorf("la forme subsiste en clair : %q", result.Text)
	}
	if len(result.Mapping) != 1 || result.Mapping["<SECRET_1>"] != "Jupiter" {
		t.Errorf("mapping = %v, want <SECRET_1> seul", result.Mapping)
	}
}

// Deux variantes de casse ordinaires partagent un placeholder par le cache
// flou ; deux secrets de ces formes reçoivent ensuite chacun le leur.
func TestReversibleSecrets_SecretsAfterOrdinaryCaseVariants(t *testing.T) {
	ctx := context.Background()
	session := NewSession()
	call := func(text, surface string, typ ner.EntityType) *Result {
		t.Helper()
		anon := New(&mockRecognizer{entities: []ner.Entity{spanEntity(text, surface, typ)}},
			Config{Strategy: TagReplace, ConsistentMap: true, Passes: []AnonymizePass{}})
		result, err := anon.Anonymize(ctx, text, WithSession(session), WithReversibleSecrets())
		if err != nil {
			t.Fatalf("Anonymize: %v", err)
		}
		return result
	}
	call("Lieu-dit Secret123.", "Secret123", ner.TypeLOC)
	call("Lieu-dit secret123.", "secret123", ner.TypeLOC)
	lower := call("PASSWORD=secret123", "secret123", ner.TypeSecret)
	upper := call("PASSWORD=Secret123", "Secret123", ner.TypeSecret)

	if lower.OriginalToPlaceholder["secret123"] == upper.OriginalToPlaceholder["Secret123"] {
		t.Errorf("les deux secrets partagent %q", upper.OriginalToPlaceholder["Secret123"])
	}
	for _, res := range []*Result{lower, upper} {
		want := "PASSWORD=secret123"
		if res == upper {
			want = "PASSWORD=Secret123"
		}
		if restored, err := Deanonymize(res.Text, session.Mapping); err != nil || restored != want {
			t.Errorf("round-trip = %q (%v), want %q", restored, err, want)
		}
	}
}
