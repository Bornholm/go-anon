package ner

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bornholm/go-anon/pkg/checksum"
)

// Types d'entités pour les patterns intégrés.
const (
	TypeEMAIL EntityType = "EMAIL"
	TypeIPV4  EntityType = "IPV4"
	TypeIPV6  EntityType = "IPV6"
	TypeIBAN  EntityType = "IBAN"
	TypeSIRET EntityType = "SIRET"
	TypeSIREN EntityType = "SIREN"
	TypePHONE EntityType = "PHONE"

	// TypeNIR est le numéro de sécurité sociale français.
	TypeNIR EntityType = "NIR"
	// TypeCARD est un numéro de carte bancaire.
	TypeCARD EntityType = "CARD"
	// TypeVAT est un numéro de TVA intracommunautaire.
	TypeVAT EntityType = "VAT"
	// TypeLicensePlate est une plaque d'immatriculation.
	TypeLicensePlate EntityType = "LICENSE_PLATE"

	// Types des identifiants reconnus à leur libellé (cf. LabeledPatterns).
	TypeBirthDate  EntityType = "BIRTHDATE"
	TypeHealthID   EntityType = "HEALTH_ID"
	TypeIDDocument EntityType = "ID_DOCUMENT"
	TypeCaseNumber EntityType = "CASE_NUMBER"
)

// SecretPatterns retourne les patterns prédéfinis pour les jetons d'authentification,
// clés d'API et mots de passe en format clé-valeur.
// L'ordre est significatif : patterns vendeurs spécifiques en premier, puis KV générique en dernier.
func SecretPatterns() []RegexPattern {
	return []RegexPattern{
		{Re: reJWT, EntityType: TypeJWT, Confidence: 0.99},
		{Re: reOpenAIKey, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reAWSKeyID, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reGitHubToken, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reSlackToken, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reStripeKey, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reGoogleKey, EntityType: TypeAPIKey, Confidence: 0.99},
		{Re: reGitLabToken, EntityType: TypeAPIKey, Confidence: 0.99},
		// Bearer : Submatch=1 pour n'anonymiser que le jeton, pas le mot "Bearer".
		{Re: reBearerToken, EntityType: TypeAPIKey, Confidence: 0.99, Submatch: 1},
		// Mot de passe d'une URL de connexion (postgres://app:secret@hôte).
		{Re: reURLPassword, EntityType: TypeSecret, Confidence: 0.95, Submatch: 1},
		// Mots de passe et secrets en format KV : ancré en début de ligne, Submatch=1
		// pour n'anonymiser que la valeur, jamais le nom de la variable. La
		// variante entre guillemets passe d'abord, pour laisser les guillemets
		// d'un fichier JSON ou YAML en place.
		{Re: reSecretKVQuoted, EntityType: TypeSecret, Confidence: 0.95, Submatch: 1},
		{Re: reSecretKV, EntityType: TypeSecret, Confidence: 0.95, Submatch: 1},
	}
}

// WithBuiltinSecretPatterns active la détection des jetons d'authentification
// et clés d'API courants (JWT, OpenAI, AWS, GitHub, Slack, Stripe, Google,
// GitLab, Bearer), et des mots de passe en format clé-valeur ou dans une URL.
func WithBuiltinSecretPatterns() RecognizerOption {
	return WithRegexPatterns(SecretPatterns()...)
}

// BuiltinRegexPatterns contient les patterns prédéfinis, dans l'ordre de priorité.
// L'ordre est significatif : un span retenu n'est plus disputé par les patterns
// suivants. Les identifiants à libellé passent avant ceux reconnus à leur seule
// forme (« RPPS 10003456789 » n'est pas un téléphone), IPV6 avant IPV4, le
// numéro de TVA avant le SIREN qu'il contient, SIRET avant SIREN.
//
// IBAN, numéro de TVA, NIR, carte bancaire, SIRET et SIREN sont validés par
// leur clé de contrôle (pkg/checksum) : leur forme seule est trop peu
// discriminante sur les documents administratifs, où abondent les références
// de dossier et identifiants sectoriels de même gabarit.
var BuiltinRegexPatterns = slices.Concat(
	[]RegexPattern{{Re: reEmail, EntityType: TypeEMAIL, Confidence: 1.0}},
	labeledPatterns,
	formPatterns,
)

// labeledPatterns sont les identifiants reconnus à leur libellé.
var labeledPatterns = []RegexPattern{
	{Re: reBirthDate, EntityType: TypeBirthDate, Confidence: 1.0, Submatch: 1},
	{Re: reHealthID, EntityType: TypeHealthID, Confidence: 1.0, Submatch: 1},
	{Re: reIDDocument, EntityType: TypeIDDocument, Confidence: 1.0, Submatch: 1, Validate: hasDigits(2)},
	{Re: reCaseNumber, EntityType: TypeCaseNumber, Confidence: 1.0, Submatch: 1},
}

// LabeledPatterns retourne les patterns des identifiants que seul leur libellé
// distingue d'une référence quelconque : date de naissance (« né le »,
// « date de naissance »), identifiants de santé (RPPS, ADELI, FINESS, IPP,
// INS), pièces d'identité (passeport, carte d'identité, titre de séjour,
// permis de conduire) et numéros de rôle d'une juridiction (RG, parquet,
// Portalis). Seule la valeur est retenue, jamais le libellé.
//
// Ils font partie de BuiltinRegexPatterns ; cette fonction les donne seuls.
func LabeledPatterns() []RegexPattern {
	return slices.Clone(labeledPatterns)
}

// formPatterns sont les identifiants reconnus à leur forme.
var formPatterns = []RegexPattern{
	{Re: reIPv6, EntityType: TypeIPV6, Confidence: 1.0, Accept: standsAlone},
	{Re: reIPv4, EntityType: TypeIPV4, Confidence: 1.0, Accept: acceptIPv4},
	{Re: reIBAN, EntityType: TypeIBAN, Confidence: 1.0, Validate: checksum.IBAN},
	{Re: reVATFR, EntityType: TypeVAT, Confidence: 1.0, Validate: checksum.VATFR},
	{Re: reNIR, EntityType: TypeNIR, Confidence: 1.0, Validate: checksum.NIR},
	{Re: reCard, EntityType: TypeCARD, Confidence: 1.0, Validate: checksum.Card, Accept: notInDigitGroups},
	{Re: reSIRET, EntityType: TypeSIRET, Confidence: 1.0, Validate: checksum.SIRET},
	{Re: reSIREN, EntityType: TypeSIREN, Confidence: 1.0, Validate: checksum.SIREN},
	{Re: reSIRENSpaced, EntityType: TypeSIREN, Confidence: 1.0, Validate: checksum.SIREN, Accept: notInDigitGroups},
	{Re: rePhoneIntl, EntityType: TypePHONE, Confidence: 1.0},
	{Re: rePhoneIntl00, EntityType: TypePHONE, Confidence: 1.0},
	{Re: rePhoneFR, EntityType: TypePHONE, Confidence: 1.0},
	{Re: rePhoneFRSpecial, EntityType: TypePHONE, Confidence: 1.0},
	{Re: reLicensePlate, EntityType: TypeLicensePlate, Confidence: 1.0},
}

// around retourne le caractère qui précède start et celui qui suit end, ou
// utf8.RuneError au bord du texte.
func around(text string, start, end int) (before, after rune) {
	before, after = utf8.RuneError, utf8.RuneError
	if start > 0 {
		before, _ = utf8.DecodeLastRuneInString(text[:start])
	}
	if end < len(text) {
		after, _ = utf8.DecodeRuneInString(text[end:])
	}
	return before, after
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// acceptIPv4 écarte quatre nombres pris dans une suite pointée plus longue —
// un téléphone écrit « 06.12.34.56.78 », un OID « 1.2.250.1.213 » — et un
// numéro de version annoncé comme tel (« version 4.12.0.3 »).
func acceptIPv4(text string, start, end int) bool {
	if start >= 2 && text[start-1] == '.' && isDigit(rune(text[start-2])) {
		return false
	}
	if end+1 < len(text) && text[end] == '.' && isDigit(rune(text[end+1])) {
		return false
	}
	before := strings.ToLower(strings.TrimRightFunc(text[max(0, start-12):start], unicode.IsSpace))
	return !strings.HasSuffix(before, "version") && !strings.HasSuffix(before, "release")
}

// standsAlone écarte une adresse IPv6 collée à une lettre, un chiffre ou un
// deux-points : « ::c » dans « std::cout », « a::be » dans « a::before ». Le
// deux-points d'un libellé reste admis devant elle (« IP:2001:db8::1 »).
func standsAlone(text string, start, end int) bool {
	before, after := around(text, start, end)
	glued := func(r rune) bool { return r == ':' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	if glued(after) {
		return false
	}
	if before != ':' {
		return !glued(before)
	}
	// Après un deux-points : un libellé, sauf si ce qui le précède continue
	// une suite de groupes hexadécimaux.
	label, _ := around(text, start-1, start-1)
	return label != ':' && !unicode.Is(unicode.ASCII_Hex_Digit, label)
}

// notInDigitGroups écarte des groupes de chiffres pris dans une suite de
// groupes plus longue : un montant « 1 234 567 890 », seize chiffres au milieu
// d'une référence au gabarit d'un IBAN. Un span d'un seul bloc est admis.
func notInDigitGroups(text string, start, end int) bool {
	// D'un bloc, le span n'est pas un groupe parmi d'autres.
	if !strings.ContainsFunc(text[start:end], unicode.IsSpace) {
		return true
	}
	if start > 0 {
		sep, n := utf8.DecodeLastRuneInString(text[:start])
		if before, _ := around(text, start-n, start); unicode.Is(unicode.Zs, sep) && isDigit(before) {
			return false
		}
	}
	if end < len(text) {
		sep, n := utf8.DecodeRuneInString(text[end:])
		if _, after := around(text, end, end+n); unicode.Is(unicode.Zs, sep) && isDigit(after) {
			return false
		}
	}
	return true
}

// hasDigits retourne un Validate qui exige au moins n chiffres : un numéro de
// pièce d'identité en porte, le mot en capitales qui suit « PASSEPORT » non.
func hasDigits(n int) func(string) bool {
	return func(s string) bool {
		count := 0
		for _, r := range s {
			if isDigit(r) {
				count++
			}
		}
		return count >= n
	}
}

// reSIRENContext exige une mention explicite (SIREN, RCS, SIRET) avant le
// numéro, avec une raison sociale ou une ville éventuellement intercalée
// (« RCS : Dijon 321456782 »). Le groupe capturant 1 isole le numéro.
var reSIRENContext = regexp.MustCompile(
	`(?i)\b(?:SIREN|R\.?C\.?S\.?|SIRET)\b[\s:n°.-]*(?:[\p{Lu}][\p{L}'-]+\s+){0,2}(\d{9})\b`)

// SIRENContextualPattern remplace le pattern SIREN par défaut par une variante
// exigeant un marqueur textuel en amont du numéro.
//
// Motif : neuf chiffres sont intrinsèquement ambigus, et la clé de Luhn ne lève
// pas l'ambiguïté — un identifiant sectoriel a une chance sur dix de la
// satisfaire par coïncidence (constaté sur un numéro FINESS de laboratoire dans
// le corpus d'observation). Exiger le contexte échange du rappel contre de la précision : à
// n'activer que si les faux positifs SIREN sont plus coûteux que les oublis.
// Le SIREN identifie une personne morale, pas physique, sauf pour un
// entrepreneur individuel.
var SIRENContextualPattern = RegexPattern{
	Re:         reSIRENContext,
	EntityType: TypeSIREN,
	Confidence: 1.0,
	Submatch:   1,
	Validate:   checksum.SIREN,
}

var (
	// reJWT couvre les JSON Web Tokens (3 segments base64url séparés par des points).
	// Le header JWT est toujours du JSON débuté par "{", dont la forme base64url commence par "eyJ".
	reJWT = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]*`)

	// reOpenAIKey couvre les clés secrètes OpenAI (sk-, sk-proj-, etc.).
	reOpenAIKey = regexp.MustCompile(`\bsk-[a-zA-Z0-9_-]{20,}\b`)

	// reAWSKeyID couvre les identifiants de clé d'accès AWS IAM.
	reAWSKeyID = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)

	// reGitHubToken couvre les Personal Access Tokens classiques (ghp_) et fine-grained (github_pat_).
	reGitHubToken = regexp.MustCompile(`\b(?:ghp_[a-zA-Z0-9]{36}|github_pat_[a-zA-Z0-9_]{82})\b`)

	// reSlackToken couvre les tokens bot, user, app et webhook Slack (xoxb-, xoxp-, xoxa-, xoxr-, xoxs-).
	reSlackToken = regexp.MustCompile(`\bxox[baprs]-[0-9a-zA-Z-]{20,}\b`)

	// reStripeKey couvre les clés secrètes et restreintes Stripe (live et test).
	reStripeKey = regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[a-zA-Z0-9]{24,}\b`)

	// reGoogleKey couvre les clés d'API Google (AIza suivi de 35 caractères).
	reGoogleKey = regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`)

	// reGitLabToken couvre les jetons GitLab : accès personnel (glpat-), de
	// déploiement (gldt-), de runner (glrt-) et de déclencheur (glptt-).
	reGitLabToken = regexp.MustCompile(`\bgl(?:pat|dt|rt|ptt)-[0-9A-Za-z_\-]{20,}`)

	// reBearerToken couvre les jetons Bearer dans les en-têtes HTTP Authorization.
	// Submatch=1 permet d'anonymiser uniquement le jeton, sans toucher au mot "Bearer".
	reBearerToken = regexp.MustCompile(`(?i)Bearer\s+([A-Za-z0-9_\-.+/=]{20,})`)

	// reSecretKV détecte les valeurs de variables dont le nom contient un fragment sensible.
	// Fragments couverts (ordre : plus long avant plus court pour éviter les matches partiels) :
	//   password · passphrase · passwd · pass
	//   credential · cred
	//   private · secret · token
	// Exemples : DB_PASSWORD, JWT_SECRET, ACCESS_TOKEN, PRIVATE_KEY, DB_CRED, REDIS_PASS...
	// Ancré en début de ligne ((?m)^) pour éviter les faux positifs en milieu de phrase ;
	// l'indentation d'un fichier YAML, un « export » de shell et les guillemets d'une
	// clé JSON sont admis devant le nom.
	// Submatch=1 capture uniquement la valeur ; le nom de variable reste intact.
	reSecretKV = regexp.MustCompile(secretKVName + `(\S{4,})`)

	// reSecretKVQuoted est reSecretKV pour une valeur entre guillemets, qui
	// peut alors contenir des espaces.
	reSecretKVQuoted = regexp.MustCompile(secretKVName + `["']([^"'\n]{4,})["']`)

	// reURLPassword couvre le mot de passe d'une URL (schéma://utilisateur:motdepasse@hôte).
	reURLPassword = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@]+:([^\s@/]{4,})@`)

	// reEmail admet les lettres accentuées, des tirets dans tous les labels du
	// domaine (« mail.chu-dijon.fr ») et un domaine coupé par un saut de ligne
	// après un tiret, tel que l'extraction d'un PDF le restitue.
	reEmail = regexp.MustCompile(`[\p{L}\p{N}_.+\-]+@` + emailLabel + `(?:\.` + emailLabel + `)*\.[a-zA-Z]{2,}`)

	// reIPv4 couvre les adresses IPv4 valides (0-255 par octet).
	reIPv4 = regexp.MustCompile(`\b` + ipv4 + `\b`)

	// reIPv6 couvre les formes valides d'adresses IPv6 (RFC 5952), l'adresse
	// non spécifiée « :: » exceptée. Le moteur retient la première alternative
	// qui convient, pas la plus longue : celles qui admettent le plus de
	// groupes après « :: » passent donc d'abord, sans quoi « 2001:db8::d41e »
	// s'arrêtait à « 2001:db8:: ».
	reIPv6 = regexp.MustCompile(
		`::(?:[fF]{4}:)?` + ipv4 + `\b` +
			`|(?:[0-9a-fA-F]{1,4}:){7}[0-9a-fA-F]{1,4}` +
			`|[0-9a-fA-F]{1,4}:(?::[0-9a-fA-F]{1,4}){1,6}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,2}(?::[0-9a-fA-F]{1,4}){1,5}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,3}(?::[0-9a-fA-F]{1,4}){1,4}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,4}(?::[0-9a-fA-F]{1,4}){1,3}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,5}(?::[0-9a-fA-F]{1,4}){1,2}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,6}:[0-9a-fA-F]{1,4}` +
			`|:(?::[0-9a-fA-F]{1,4}){1,7}` +
			`|(?:[0-9a-fA-F]{1,4}:){1,7}:`,
	)

	// reIBAN couvre les IBAN de tous pays, avec ou sans espaces inter-groupes,
	// en majuscules ou en minuscules.
	// \p{Zs} couvre espace ordinaire, insécable (U+00A0) et autres séparateurs Unicode.
	reIBAN = regexp.MustCompile(`(?i)\b[A-Z]{2}\d{2}(?:\p{Zs}?[A-Z0-9]{4}){2,7}(?:\p{Zs}?[A-Z0-9]{1,4})?\b`)

	// reVATFR couvre le numéro de TVA intracommunautaire français : FR, une
	// clé de deux caractères, le SIREN.
	reVATFR = regexp.MustCompile(`\bFR\p{Zs}?[0-9A-HJ-NP-Z]{2}\p{Zs}?\d{3}\p{Zs}?\d{3}\p{Zs}?\d{3}\b`)

	// reNIR couvre le numéro de sécurité sociale à quinze caractères, clé
	// comprise, d'un bloc ou groupé (1 85 05 21 231 123 45), département corse
	// 2A ou 2B compris.
	reNIR = regexp.MustCompile(`\b[1-478]\p{Zs}?\d{2}\p{Zs}?\d{2}\p{Zs}?(?:\d{2}|2[ABab])\p{Zs}?\d{3}\p{Zs}?\d{3}\p{Zs}?\d{2}\b`)

	// reCard couvre les cartes à seize chiffres, d'un bloc ou par groupes de
	// quatre, et les cartes American Express à quinze chiffres (4-6-5).
	reCard = regexp.MustCompile(`\b(?:\d{4}[\p{Zs}\-]?){3}\d{4}\b|\b3[47]\d{2}[\p{Zs}\-]?\d{6}[\p{Zs}\-]?\d{5}\b`)

	// reSIRET couvre le format avec ou sans espaces (3+3+3+5 chiffres).
	reSIRET = regexp.MustCompile(`\b\d{3}\p{Zs}?\d{3}\p{Zs}?\d{3}\p{Zs}?\d{5}\b`)

	// reSIREN doit être déclaré après SIRET : le bitmap covered empêche
	// les 9 premiers chiffres d'un SIRET d'être re-détectés comme SIREN.
	reSIREN = regexp.MustCompile(`\b\d{9}\b`)

	// reSIRENSpaced couvre le SIREN par groupes de trois chiffres, la
	// présentation de l'INSEE et des mentions légales (RCS Dijon B 321 456 782).
	reSIRENSpaced = regexp.MustCompile(`\b\d{3}\p{Zs}\d{3}\p{Zs}\d{3}\b`)

	// rePhoneIntl couvre les numéros internationaux commençant par +
	// (E.164 avec séparateurs optionnels : espaces Unicode, points, tirets, parenthèses).
	// Deux séparateurs peuvent se suivre : « +33 (0)6 12 34 56 78 », « +1 (212) 555-0142 ».
	rePhoneIntl = regexp.MustCompile(`\+[1-9]\d{0,2}(?:[\p{Zs}.\-()\[\]]{0,2}\d){6,12}`)

	// rePhoneIntl00 couvre le préfixe international 00 (0033 6 12 34 56 78).
	// Un séparateur est exigé après l'indicatif : sans lui, toute référence
	// complétée de zéros à gauche serait un téléphone.
	rePhoneIntl00 = regexp.MustCompile(`\b00[1-9]\d{0,2}[\p{Zs}.\-]\(?\d(?:[\p{Zs}.\-()]{0,2}\d){5,11}\b`)

	// rePhoneFR couvre les numéros locaux français (0X XX XX XX XX).
	rePhoneFR = regexp.MustCompile(`\b0[1-9](?:[\p{Zs}.\-]?\d{2}){4}\b`)

	// rePhoneFRSpecial couvre les numéros spéciaux présentés par groupes de
	// trois chiffres (0 800 123 456, 0800 123 456).
	rePhoneFRSpecial = regexp.MustCompile(`\b0\p{Zs}?8\d{2}[\p{Zs}.\-]?\d{3}[\p{Zs}.\-]?\d{3}\b`)

	// reLicensePlate couvre les plaques d'immatriculation françaises depuis
	// 2009 (AB-123-CD) ; les lettres I, O et U n'y figurent pas.
	reLicensePlate = regexp.MustCompile(`\b[A-HJ-NP-TV-Z]{2}-\d{3}-[A-HJ-NP-TV-Z]{2}\b`)

	// reBirthDate couvre une date annoncée comme date de naissance, en
	// français, en anglais ou en espagnol. Submatch=1 : la date seule.
	reBirthDate = regexp.MustCompile(`(?i)(?:\bn[ée](?:e|\(e\))?\p{Zs}+le|\bdate\p{Zs}+de\p{Zs}+naissance|\bborn(?:\p{Zs}+on)?|\bdate\p{Zs}+of\p{Zs}+birth|\bDOB|\bfecha\p{Zs}+de\p{Zs}+nacimiento|\bnacid[oa]\p{Zs}+el)[\p{Zs}:]*` +
		`(\d{1,2}[/.\-]\d{1,2}[/.\-]\d{2,4}|\d{4}-\d{2}-\d{2}|\d{1,2}(?:er)?\p{Zs}+(?:de\p{Zs}+)?\p{L}{3,10}\.?\p{Zs}+(?:de\p{Zs}+)?\d{4})`)

	// reHealthID couvre les identifiants de santé annoncés par leur sigle :
	// professionnel (RPPS, ADELI), établissement (FINESS), patient (IPP, NIP,
	// INS). Submatch=1 : le numéro seul.
	reHealthID = regexp.MustCompile(`(?i)\b(?:RPPS|ADELI|FINESS(?:\p{Zs}+E[TJ])?|IPP|NIP|INS(?:-?[CA])?|identifiant\p{Zs}+national\p{Zs}+de\p{Zs}+santé)[\p{Zs}:n°.\-]*(\d{6,22})\b`)

	// reIDDocument couvre le numéro d'une pièce d'identité annoncée par son
	// nom. Le numéro reste sensible à la casse, pour ne pas prendre le mot
	// qui suit « passeport ». Pas de \b après le libellé : celui de Go ne
	// connaît que l'ASCII, et « identité » finit par une lettre accentuée.
	// Submatch=1 : le numéro seul.
	reIDDocument = regexp.MustCompile(`(?i:\b(?:passeport|passport|pasaporte|carte\p{Zs}+(?:nationale\p{Zs}+)?d['’]identité|CNI|titre\p{Zs}+de\p{Zs}+séjour|permis\p{Zs}+de\p{Zs}+conduire)(?:\p{Zs}+(?:n°|nº|no|numéro|number))?)[\p{Zs}:n°.\-]*([0-9A-Z]{8,15})\b`)

	// reCaseNumber couvre le numéro de rôle d'une juridiction française
	// (RG 23/01234), le numéro de parquet et le numéro Portalis.
	// Submatch=1 : le numéro seul.
	reCaseNumber = regexp.MustCompile(`(?i:\b(?:R\.G\.|RG|parquet|portalis)(?:\p{Zs}+(?:n°|nº|no|numéro))?)[\p{Zs}:n°.\-]*(\d{2}/\d{3,6}|[A-Z0-9]{4}-[A-Z0-9]-[A-Z0-9]{3}-[A-Z0-9]{3,5})`)
)

const (
	// secretKVName est le début de reSecretKV : le nom de la variable et son
	// séparateur.
	secretKVName = `(?im)^[ \t]*(?:export[ \t]+)?["']?(?:[a-zA-Z_][\w.\-]*)?(?:password|passphrase|passwd|pass|credential|cred|private|secret|token)\w*["']?[ \t]*[=:][ \t]*`

	// emailLabel est un label de nom de domaine, qu'un saut de ligne peut
	// couper après un tiret.
	emailLabel = `(?:[\p{L}\p{N}\-]*-\r?\n)?[\p{L}\p{N}\-]+`

	ipv4 = `(?:25[0-5]|2[0-4]\d|[01]?\d\d?)(?:\.(?:25[0-5]|2[0-4]\d|[01]?\d\d?)){3}`
)
