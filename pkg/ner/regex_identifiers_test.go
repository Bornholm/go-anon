package ner

import "testing"

// Les identifiants de ce fichier sont synthétiques : construits pour
// satisfaire leur clé de contrôle, sans correspondre à une personne, un compte
// ou une entreprise.

// found retourne le texte de la première entité du type donné, ou "".
func found(entities []Entity, typ EntityType) string {
	for _, e := range entities {
		if e.Type == typ {
			return e.Text
		}
	}
	return ""
}

// TestBuiltinPatterns_Forms vérifie, à travers le filtre complet et non
// expression par expression, les formes d'écriture d'un identifiant : c'est
// l'ordre des patterns qui faisait prendre un téléphone à points pour une
// adresse IP, ce qu'un test de l'expression seule ne voit pas.
func TestBuiltinPatterns_Forms(t *testing.T) {
	tests := []struct {
		name string
		text string
		typ  EntityType
		want string // texte attendu de l'entité ; "" : aucune entité de ce type
	}{
		{"téléphone à points", "Tél. : 06.12.34.56.78", TypePHONE, "06.12.34.56.78"},
		{"téléphone à points, pas une IP", "Tél. : 06.12.34.56.78", TypeIPV4, ""},
		{"téléphone +33 (0)6", "Tél. : +33 (0)6 12 34 56 78", TypePHONE, "+33 (0)6 12 34 56 78"},
		{"téléphone nord-américain", "Call +1 (212) 555-0142 today", TypePHONE, "+1 (212) 555-0142"},
		{"téléphone 0033", "Tél. : 0033 6 12 34 56 78", TypePHONE, "0033 6 12 34 56 78"},
		{"référence complétée de zéros", "Réf. 0012345678901", TypePHONE, ""},
		{"numéro vert", "Appelez le 0 800 123 456.", TypePHONE, "0 800 123 456"},

		{"IP dans une phrase", "Connexion depuis 192.168.1.10.", TypeIPV4, "192.168.1.10"},
		{"OID", "OID 1.2.250.1.213.1.4", TypeIPV4, ""},
		{"numéro de version", "version 4.12.0.3 installée", TypeIPV4, ""},

		{"IPv6 abrégée", "Adresse IP : 2001:db8:eac1::d41e", TypeIPV6, "2001:db8:eac1::d41e"},
		{"IPv6 abrégée, capitales", "Adresse IP : 2001:DB8:FF83::AB29", TypeIPV6, "2001:DB8:FF83::AB29"},
		{"IPv6 entre crochets", "depuis [2001:db8::1]:8443", TypeIPV6, "2001:db8::1"},
		{"IPv6 collée à son libellé", "Adresse IP:2001:db8:4d00::a2a9", TypeIPV6, "2001:db8:4d00::a2a9"},
		{"IPv6 de bouclage", "écoute sur ::1 seulement", TypeIPV6, "::1"},
		{"IPv6 complète", "2001:0db8:85a3:0000:0000:8a2e:0370:7334", TypeIPV6, "2001:0db8:85a3:0000:0000:8a2e:0370:7334"},
		{"IPv4 dans IPv6", "pair ::ffff:192.0.2.1 connecté", TypeIPV6, "::ffff:192.0.2.1"},
		{"opérateur de portée C++", "std::cout << x", TypeIPV6, ""},
		{"pseudo-élément CSS", "a::before { color: red }", TypeIPV6, ""},
		{"chemin Rust", "use crate::db::Client;", TypeIPV6, ""},
		{"adresse MAC", "MAC 00:1A:2B:3C:4D:5E", TypeIPV6, ""},

		{"courriel, tiret après le premier point", "claire.lemoine@mail.chu-dijon.fr", TypeEMAIL, "claire.lemoine@mail.chu-dijon.fr"},
		{"courriel accentué", "Courriel : hélène.benali@gmail.com", TypeEMAIL, "hélène.benali@gmail.com"},
		{"courriel en fin de phrase", "Écrire à jean@example.co.uk.", TypeEMAIL, "jean@example.co.uk"},
		{"courriel coupé après un tiret", "mél : contact@bourgogne-formation-\ninternationale.fr", TypeEMAIL, "contact@bourgogne-formation-\ninternationale.fr"},

		{"IBAN en minuscules", "iban : fr76 3000 1007 9412 3456 7890 185", TypeIBAN, "fr76 3000 1007 9412 3456 7890 185"},
		{"IBAN suivi d'un mot court", "12 BE68 5390 0754 7034 2024 validé", TypeIBAN, "BE68 5390 0754 7034"},
		{"IBAN sans espace suivi d'un nombre", "12 LU280019400644750000 2024 validé", TypeIBAN, "LU280019400644750000"},
		{"IBAN suivi du BIC", "IBAN BE68 5390 0754 7034 BIC AGRIFRPP", TypeIBAN, "BE68 5390 0754 7034"},

		{"SIREN par groupes de trois", "SIREN : 321 456 782", TypeSIREN, "321 456 782"},
		{"SIREN après RCS", "RCS Dijon B 407 123 454", TypeSIREN, "407 123 454"},
		{"SIREN à clé fausse", "SIREN : 321 456 783", TypeSIREN, ""},
		{"montant par groupes de trois", "Total : 1 321 456 782 €", TypeSIREN, ""},
		{"SIRET, pas un SIREN", "SIRET : 321 456 782 00002", TypeSIREN, ""},

		{"TVA d'un bloc", "TVA : FR44321456782", TypeVAT, "FR44321456782"},
		{"TVA espacée", "TVA FR 15 407 123 454", TypeVAT, "FR 15 407 123 454"},
		{"TVA, pas un SIREN", "TVA FR 15 407123454", TypeSIREN, ""},
		{"TVA à clé fausse", "TVA : FR45321456782", TypeVAT, ""},

		{"NIR groupé", "N° SS : 1 85 05 21 231 123 79", TypeNIR, "1 85 05 21 231 123 79"},
		{"NIR d'un bloc", "NIR 292047511504227", TypeNIR, "292047511504227"},
		{"NIR corse", "NIR 1 85 05 2A 231 123 36", TypeNIR, "1 85 05 2A 231 123 36"},
		{"NIR à clé fausse", "NIR 1 85 05 21 231 123 80", TypeNIR, ""},
		{"quinze chiffres quelconques", "Réf. 900000000000000", TypeNIR, ""},

		{"carte par groupes de quatre", "Carte n° 4970 1234 5678 9013", TypeCARD, "4970 1234 5678 9013"},
		{"carte d'un bloc", "CB 5132987654321098", TypeCARD, "5132987654321098"},
		{"carte American Express", "Amex 3782 822463 10005", TypeCARD, "3782 822463 10005"},
		{"seize chiffres dans une référence plus longue", "Réf. FR12 4970 1234 5678 9013 2204", TypeCARD, ""},
		{"carte d'un bloc entre deux nombres", "12 5132987654321098 2024", TypeCARD, "5132987654321098"},
		{"carte à clé fausse", "Carte n° 4970 1234 5678 9014", TypeCARD, ""},
		{"seize chiffres, préfixe hors carte", "Réf. 9970123456789018", TypeCARD, ""},

		{"plaque", "Véhicule AB-123-CD stationné", TypeLicensePlate, "AB-123-CD"},
		{"référence au gabarit de plaque, lettre exclue", "Lot IO-123-UU", TypeLicensePlate, ""},
	}
	f := RegexEntityFilter(BuiltinRegexPatterns)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := found(f(tt.text, nil), tt.typ); got != tt.want {
				t.Errorf("%s dans %q = %q, want %q", tt.typ, tt.text, got, tt.want)
			}
		})
	}
}

// TestLabeledPatterns couvre les identifiants que leur libellé seul distingue :
// la valeur est retenue, le libellé reste lisible.
func TestLabeledPatterns(t *testing.T) {
	tests := []struct {
		name string
		text string
		typ  EntityType
		want string
	}{
		{"né le", "M. Martin, né le 12/03/1980 à Dijon", TypeBirthDate, "12/03/1980"},
		{"née le, en lettres", "née le 1er mars 1980", TypeBirthDate, "1er mars 1980"},
		{"Né(e) le, formulaire", "Né(e) le : 12.03.1980", TypeBirthDate, "12.03.1980"},
		{"capitales sans accent", "NE LE 12/03/1980", TypeBirthDate, "12/03/1980"},
		{"date de naissance ISO", "Date de naissance : 1980-03-12", TypeBirthDate, "1980-03-12"},
		{"date of birth", "Date of birth: 12 March 1980", TypeBirthDate, "12 March 1980"},
		{"fecha de nacimiento", "Fecha de nacimiento: 12 de marzo de 1980", TypeBirthDate, "12 de marzo de 1980"},
		{"date sans libellé", "Rendez-vous le 12/03/2026", TypeBirthDate, ""},

		{"RPPS", "Dr Lemoine, RPPS 10003456789", TypeHealthID, "10003456789"},
		{"N° RPPS", "Identifiant RPPS : 10003456789", TypeHealthID, "10003456789"},
		{"ADELI", "ADELI n° 219301234", TypeHealthID, "219301234"},
		{"FINESS ET", "FINESS ET 602453193", TypeHealthID, "602453193"},
		{"IPP", "IPP: 8001234567", TypeHealthID, "8001234567"},
		{"numéro sans sigle", "Identifiant : 10003456789", TypeHealthID, ""},

		{"passeport", "Passeport n° 12AB34567", TypeIDDocument, "12AB34567"},
		{"carte d'identité", "carte nationale d'identité : 880692310285", TypeIDDocument, "880692310285"},
		{"titre de séjour", "titre de séjour 9912345678", TypeIDDocument, "9912345678"},
		{"mot en capitales après le libellé", "PASSEPORT BIOMETRIQUE", TypeIDDocument, ""},
		{"mot en minuscules après le libellé", "son passeport français", TypeIDDocument, ""},

		{"RG", "N° RG : 23/01234", TypeCaseNumber, "23/01234"},
		{"RG dans une phrase", "l'affaire inscrite sous le n° RG 23/01234 est renvoyée", TypeCaseNumber, "23/01234"},
		{"Portalis", "N° Portalis DBVX-V-B7H-ABCD", TypeCaseNumber, "DBVX-V-B7H-ABCD"},
		{"fraction sans libellé", "page 12/345", TypeCaseNumber, ""},
	}
	for _, f := range []struct {
		name   string
		filter EntityFilter
	}{
		{"LabeledPatterns", RegexEntityFilter(LabeledPatterns())},
		{"BuiltinRegexPatterns", RegexEntityFilter(BuiltinRegexPatterns)},
	} {
		for _, tt := range tests {
			t.Run(f.name+"/"+tt.name, func(t *testing.T) {
				if got := found(f.filter(tt.text, nil), tt.typ); got != tt.want {
					t.Errorf("%s dans %q = %q, want %q", tt.typ, tt.text, got, tt.want)
				}
			})
		}
	}
}

// TestSecretPatterns_Forms couvre les clés et les écritures de mot de passe
// ajoutées aux patterns de secrets.
func TestSecretPatterns_Forms(t *testing.T) {
	google := "AIza" + "SyD-9tSrke72PouQMnMX-a7eZSW0jkFMBWY"
	gitlab := "glpat-" + "x7Kq2mPz9LwRt4VbN8cY"
	tests := []struct {
		name string
		text string
		typ  EntityType
		want string
	}{
		{"clé Google", "key=" + google, TypeAPIKey, google},
		{"jeton GitLab", "Jeton : " + gitlab + ".", TypeAPIKey, gitlab},
		{"export de shell", "export API_TOKEN=a0fXjUHM3bSYN4JP", TypeSecret, "a0fXjUHM3bSYN4JP"},
		{"YAML indenté", "  password: ClToyKuqGAbFlV9", TypeSecret, "ClToyKuqGAbFlV9"},
		{"YAML entre guillemets", `  db-password: "mot de passe long"`, TypeSecret, "mot de passe long"},
		{"JSON", `"password": "0**dU0z!AoQpfD-U",`, TypeSecret, "0**dU0z!AoQpfD-U"},
		{"JSON, apostrophes", `'client_secret': 'mysecretvalue123'`, TypeSecret, "mysecretvalue123"},
		{"URL de connexion", "postgres://app:Tr0ub4dor@db.interne:5432/dossiers", TypeSecret, "Tr0ub4dor"},
		{"URL sans mot de passe", "https://example.com:8443/chemin@2x.png", TypeSecret, ""},
		{"valeur sur la ligne suivante", "password:\n  voir le coffre", TypeSecret, ""},
	}
	f := RegexEntityFilter(SecretPatterns())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := found(f(tt.text, nil), tt.typ); got != tt.want {
				t.Errorf("%s dans %q = %q, want %q", tt.typ, tt.text, got, tt.want)
			}
		})
	}
}

// TestValidateShortens vérifie qu'un span refusé par Validate est réessayé
// sans ses derniers groupes.
func TestValidateShortens(t *testing.T) {
	text := "IBAN BE68 5390 0754 7034 2024"
	got := RegexEntityFilter(BuiltinRegexPatterns)(text, nil)
	if iban := found(got, TypeIBAN); iban != "BE68 5390 0754 7034" {
		t.Errorf("IBAN = %q, want l'IBAN sans le nombre qui le suit (%+v)", iban, got)
	}
}

// TestAcceptRejectsMatch vérifie que le hook Accept écarte un match d'après ce
// qui l'entoure, sans réserver la zone.
func TestAcceptRejectsMatch(t *testing.T) {
	patterns := []RegexPattern{
		{Re: reIPv4, EntityType: "REJETE", Accept: func(string, int, int) bool { return false }},
		{Re: reIPv4, EntityType: "RETENU", Accept: func(text string, start, end int) bool { return text[start:end] == "10.0.0.1" }},
	}
	got := RegexEntityFilter(patterns)("de 10.0.0.1 vers 10.0.0.2", nil)
	if len(got) != 1 || got[0].Type != "RETENU" || got[0].Text != "10.0.0.1" {
		t.Errorf("attendu la seule adresse acceptée, got %+v", got)
	}
}
