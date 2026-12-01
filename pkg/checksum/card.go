package checksum

// Card vérifie un numéro de carte bancaire : 16 chiffres commençant par 2 à 6
// (Visa, Mastercard, CB, Discover, JCB), ou 15 chiffres commençant par 34 ou
// 37 (American Express), satisfaisant la formule de Luhn. Les séparateurs de
// présentation sont tolérés.
//
// Le préfixe est contrôlé en plus de la clé : Luhn seul laisserait passer une
// référence de seize chiffres sur dix.
func Card(s string) bool {
	digits, ok := normalizeDigits(s)
	if !ok {
		return false
	}
	switch len(digits) {
	case 16:
		if digits[0] < '2' || digits[0] > '6' {
			return false
		}
	case 15:
		if digits[0] != '3' || (digits[1] != '4' && digits[1] != '7') {
			return false
		}
	default:
		return false
	}
	return Luhn(digits)
}
