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
