// Package goanon fournit une API de haut niveau pour la reconnaissance d'entités
// nommées (NER) et l'anonymisation de texte en français, anglais et espagnol.
//
// Usage minimal :
//
//	f, _ := os.Open("model.crf.gz")
//	m, err := goanon.LoadModel(f)
//	r, err := goanon.NewRecognizer(m, goanon.WithLanguage("fr"))
//	entities, err := r.Recognize(ctx, "Jean Dupont habite à Paris.")
//
// Le Recognizer applique par défaut la configuration d'inférence validée sur
// WikiNER : ponctuation conservée dans les séquences CRF et découpage aux
// seules fins de phrase (cf. WithPunctuationTokens, WithSentenceBoundaries).
// NewRecognizer propage automatiquement le schéma de features et la fenêtre de
// contexte enregistrés dans le modèle ; Recognizer.Warnings() signale tout
// écart entre la configuration du modèle et celle de l'inférence (gazetteers
// ou Brown clusters manquants, langue différente).
//
// Chaque traitement (reconnaissance, anonymisation, documents, OCR,
// entraînement) prend un context.Context et s'arrête quand il est annulé.
//
// Anonymisation :
//
//	anon := goanon.NewAnonymizer(r, goanon.Config{Strategy: goanon.TagReplace})
//	result, err := anon.Anonymize(ctx, "Jean Dupont habite à Paris.")
//	// result.Text == "[PERSON_1] habite à [LOCATION_1]."
package goanon

import (
	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/features"
	"github.com/bornholm/go-anon/pkg/langdetect"
	"github.com/bornholm/go-anon/pkg/ner"
)

// — Types NER —

type Model = ner.Model
type Entity = ner.Entity
type EntityType = ner.EntityType
type EntityFilter = ner.EntityFilter
type RecognizerOption = ner.RecognizerOption

const (
	TypePER  = ner.TypePER
	TypeLOC  = ner.TypeLOC
	TypeORG  = ner.TypeORG
	TypeMISC = ner.TypeMISC

	TypeEMAIL = ner.TypeEMAIL
	TypeIPV4  = ner.TypeIPV4
	TypeIPV6  = ner.TypeIPV6
	TypeIBAN  = ner.TypeIBAN
	TypeSIRET = ner.TypeSIRET
	TypeSIREN = ner.TypeSIREN
	TypePHONE = ner.TypePHONE

	TypeNIR          = ner.TypeNIR
	TypeCARD         = ner.TypeCARD
	TypeVAT          = ner.TypeVAT
	TypeLicensePlate = ner.TypeLicensePlate
	TypeBirthDate    = ner.TypeBirthDate
	TypeHealthID     = ner.TypeHealthID
	TypeIDDocument   = ner.TypeIDDocument
	TypeCaseNumber   = ner.TypeCaseNumber

	TypeAPIKey = ner.TypeAPIKey
	TypeJWT    = ner.TypeJWT
	TypeSecret = ner.TypeSecret
)

var DefaultSentenceBoundaries = ner.DefaultSentenceBoundaries

// SupportedLanguages retourne les codes ISO 639-1 gérés par le pipeline (fr/en/es).
var SupportedLanguages = ner.SupportedLanguages

// — Détection de langue —

type LanguageDetector = langdetect.Detector
type LanguageResult = langdetect.Result

// NewWhatlangDetector construit un détecteur de langue basé sur whatlanggo,
// restreint aux codes ISO 639-1 fournis.
var NewWhatlangDetector = langdetect.NewWhatlangDetector

// — Types Anonymizer —

type Strategy = anonymizer.Strategy
type Config = anonymizer.Config
type ReplacerFunc = anonymizer.ReplacerFunc
type Result = anonymizer.Result
type Recognizer = anonymizer.Recognizer
type AnonymizePass = anonymizer.AnonymizePass
type AnonymizeOption = anonymizer.AnonymizeOption
type Session = anonymizer.Session
type SessionState = anonymizer.SessionState
type HashKey = anonymizer.HashKey

// — Vérification de la sortie —

type Leak = anonymizer.Leak
type LeakKind = anonymizer.LeakKind
type VerificationReport = anonymizer.VerificationReport
type VerificationError = anonymizer.VerificationError
type VerificationCache = anonymizer.VerificationCache
type VerificationKey = anonymizer.VerificationKey

const (
	LeakKnownEntity               = anonymizer.LeakKnownEntity
	LeakRegexHit                  = anonymizer.LeakRegexHit
	LeakInvalidUTF8               = anonymizer.LeakInvalidUTF8
	LeakResidualPlaceholderSource = anonymizer.LeakResidualPlaceholderSource
)

const (
	TagReplace = anonymizer.TagReplace
	Redact     = anonymizer.Redact
	Hash       = anonymizer.Hash
	Consistent = anonymizer.Consistent
)

// Bornes de la longueur des blocs de caviardage (cf. Config.RedactMinRunes).
const (
	DefaultRedactMinRunes = anonymizer.DefaultRedactMinRunes
	DefaultRedactMaxRunes = anonymizer.DefaultRedactMaxRunes
	MaxRedactRunes        = anonymizer.MaxRedactRunes
)

// IsSecretType identifie les types dont la valeur n'est pas conservée dans un
// mapping ni ré-identifiable (clés d'API, JWT, mots de passe), sauf
// WithReversibleSecrets.
var IsSecretType = ner.IsSecretType

// — Options d'anonymisation —

var NewSession = anonymizer.NewSession
var WithSession = anonymizer.WithSession
var WithLegacyPlaceholders = anonymizer.WithLegacyPlaceholders
var WithEscapeCollisions = anonymizer.WithEscapeCollisions
var WithExposeSecrets = anonymizer.WithExposeSecrets
var WithReversibleSecrets = anonymizer.WithReversibleSecrets
var WithHashKey = anonymizer.WithHashKey
var WithHashScope = anonymizer.WithHashScope
var WithIndexKey = anonymizer.WithIndexKey
var WithInsecureHash = anonymizer.WithInsecureHash
var WithVerification = anonymizer.WithVerification
var WithStrictVerification = anonymizer.WithStrictVerification
var WithVerifyPatterns = anonymizer.WithVerifyPatterns
var WithVerificationCache = anonymizer.WithVerificationCache
var NewVerificationCache = anonymizer.NewVerificationCache

// Verify recontrôle une sortie anonymisée : formes de surface résiduelles,
// identifiants structurés re-détectables, corruption d'encodage.
var Verify = anonymizer.Verify

// VerifyWithCache est Verify, répondant depuis le cache quand le même matériau
// a déjà été vérifié.
var VerifyWithCache = anonymizer.VerifyWithCache

// DefaultVerifyPatterns liste les expressions régulières re-passées sur la
// sortie par défaut lors de la vérification.
var DefaultVerifyPatterns = anonymizer.DefaultVerifyPatterns

// NewSessionFromState reconstruit une Session depuis son état sérialisé.
var NewSessionFromState = anonymizer.NewSessionFromState

// — Ré-identification —

// Deanonymize restaure le texte original depuis un mapping placeholder → original.
var Deanonymize = anonymizer.Deanonymize

// ParseHashKey décode une clé HMAC hexadécimale ou base64 (≥ 32 octets).
var ParseHashKey = anonymizer.ParseHashKey

// HashKeyFromEnv charge la clé HMAC depuis GOANON_HASH_KEY.
var HashKeyFromEnv = anonymizer.HashKeyFromEnv

// HashKeyEnvVar nomme la variable d'environnement portant la clé HMAC.
const HashKeyEnvVar = anonymizer.HashKeyEnvVar

// Erreurs sentinelles de l'anonymiseur.
var (
	ErrHashKeyRequired      = anonymizer.ErrHashKeyRequired
	ErrHashKeyTooShort      = anonymizer.ErrHashKeyTooShort
	ErrHashKeyNotSet        = anonymizer.ErrHashKeyNotSet
	ErrHashKeyFormat        = anonymizer.ErrHashKeyFormat
	ErrPlaceholderCollision = anonymizer.ErrPlaceholderCollision
	ErrIncompleteMapping    = anonymizer.ErrIncompleteMapping
	ErrVerificationFailed   = anonymizer.ErrVerificationFailed
	ErrSessionClosed        = anonymizer.ErrSessionClosed
	ErrSessionFull          = anonymizer.ErrSessionFull
	ErrIndexSpaceFull       = anonymizer.ErrIndexSpaceFull
)

// — Constructeurs —

// LoadModel charge un modèle CRF sérialisé depuis r (format gob+gzip).
var LoadModel = ner.LoadModel

// NewRecognizer construit un Recognizer NER avec le modèle m et les options fournies.
// Voir WithLanguage, WithGazetteers, WithBrownClusters, WithPostFilters.
var NewRecognizer = ner.New

// NewAnonymizer crée un Anonymizer qui s'appuie sur le Recognizer donné.
var NewAnonymizer = anonymizer.New

// — Presets précision/rappel —

// Preset nomme un compromis précision/rappel (cf. Balanced, HighRecall).
type Preset = ner.Preset

const (
	PresetBalanced   = ner.PresetBalanced
	PresetHighRecall = ner.PresetHighRecall
)

// Balanced retourne les options du preset par défaut (compromis F1).
var Balanced = ner.Balanced

// HighRecall retourne les options du preset « haut rappel » recommandé pour la
// conformité RGPD (à combiner avec WithStrictVerification).
var HighRecall = ner.HighRecall

// PresetOptions retourne les options associées à un preset nommé.
var PresetOptions = ner.PresetOptions

// — Passes de post-traitement de l'anonymiseur —

var ConsistencyPass = anonymizer.ConsistencyPass
var SurnameCompletionPass = anonymizer.SurnameCompletionPass

// — Options du Recognizer —

var WithLanguage = ner.WithLanguage
var WithGazetteers = ner.WithGazetteers
var WithSentenceBoundaries = ner.WithSentenceBoundaries
var WithPunctuationTokens = ner.WithPunctuationTokens
var WithConfidenceScores = ner.WithConfidenceScores
var WithBrownClusters = ner.WithBrownClusters
var WithPostFilters = ner.WithPostFilters
var WithFirstNameReclassify = ner.WithFirstNameReclassify
var WithFirstNameDetectionPass = ner.WithFirstNameDetectionPass
var WithMergePass = ner.WithMergePass
var WithNameCompletionPass = ner.WithNameCompletionPass

// — Filtres post-NER —

var FirstNameReclassifyFilter = ner.FirstNameReclassifyFilter
var FirstNameDetectionFilter = ner.FirstNameDetectionFilter
var MinConfidenceFilter = ner.MinConfidenceFilter
var MaxTokensFilter = ner.MaxTokensFilter
var BlocklistFilter = ner.BlocklistFilter
var MergePass = ner.MergePass
var NameCompletionPass = ner.NameCompletionPass
var RegexEntityFilter = ner.RegexEntityFilter
var WithRegexPatterns = ner.WithRegexPatterns
var WithBuiltinRegexPatterns = ner.WithBuiltinRegexPatterns
var BuiltinRegexPatterns = ner.BuiltinRegexPatterns
var LabeledPatterns = ner.LabeledPatterns
var WithBuiltinSecretPatterns = ner.WithBuiltinSecretPatterns
var SecretPatterns = ner.SecretPatterns

// RegexPattern associe une expression régulière à un type d'entité.
type RegexPattern = ner.RegexPattern

// — Features (réexports pour gazetteers / clusters) —

type Gazetteer = features.Gazetteer
type BrownClusters = features.BrownClusters

var LoadGazetteer = features.LoadGazetteer
var LoadBrownClusters = features.LoadBrownClusters
