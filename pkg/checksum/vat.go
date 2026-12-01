package checksum

import (
	"strings"
	"unicode"
)

// VATFR vérifie un numéro de TVA intracommunautaire français : « FR », une clé
// de deux caractères, puis le SIREN de l'entreprise.
//
// Le SIREN doit satisfaire Luhn. Une clé numérique vaut
// (12 + 3 × (SIREN mod 97)) mod 97 ; les clés alphanumériques des numéros
// attribués depuis 2019 suivent une autre règle et ne sont pas recalculées :
// le SIREN seul décide. Les séparateurs de présentation sont tolérés.
func VATFR(s string) bool {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || r == '.' || r == '-' {
			continue
		}
		b.WriteRune(r)
	}
	norm := b.String()
	if len(norm) != 13 || !strings.HasPrefix(norm, "FR") {
		return false
	}
	key, siren := norm[2:4], norm[4:]
	if !SIREN(siren) {
		return false
	}
	if !isDigit(key[0]) || !isDigit(key[1]) {
		return isKeyChar(key[0]) && isKeyChar(key[1])
	}
	rem := 0
	for i := 0; i < len(siren); i++ {
		rem = (rem*10 + int(siren[i]-'0')) % 97
	}
	return (12+3*rem)%97 == int(key[0]-'0')*10+int(key[1]-'0')
}

// isKeyChar dit si c peut figurer dans une clé de TVA : un chiffre ou une
// lettre majuscule, I et O exceptés.
func isKeyChar(c byte) bool {
	return isDigit(c) || (isUpperLetter(c) && c != 'I' && c != 'O')
}
