# Anonymisation: secrets, placeholders, stratégies et vérification

L'anonymiseur fait plus que substituer les entités détectées. Il écarte par
défaut les secrets du mapping pour qu'ils ne soient pas restaurables, tire un nonce par
session pour rendre ses placeholders imprévisibles, et relit sa propre sortie
avant de la livrer. Voici comment ces mécanismes fonctionnent et comment les
régler.

Le cadrage juridique (pseudonymisation, modèle de menace, checklist RGPD) est
traité dans [`rgpd.md`](rgpd.md).

## Identifiants structurés

`WithBuiltinRegexPatterns()` ajoute au modèle les identifiants qui se
reconnaissent à leur forme. Ceux qui portent une clé de contrôle ne sont
retenus que si elle est juste : un numéro de dossier de quatorze chiffres n'est
pas un SIRET.

| Type             | Ce qui est reconnu                                                            | Contrôle                            |
| ---------------- | ----------------------------------------------------------------------------- | ----------------------------------- |
| `EMAIL`          | Adresse électronique, lettres accentuées et domaine coupé après un tiret admis | —                                   |
| `PHONE`          | `06 12 34 56 78`, `06.12.34.56.78`, `+33 (0)6…`, `0033 6…`, `0 800 123 456`   | —                                   |
| `IPV4`, `IPV6`   | Adresses IP, hors suite pointée plus longue (OID) et opérateur `::` d'un code | Ce qui entoure le span              |
| `IBAN`           | Tous pays, groupé ou non, majuscules ou minuscules                            | mod-97, longueur du pays            |
| `VAT`            | Numéro de TVA intracommunautaire français                                     | Clé de TVA, Luhn du SIREN           |
| `NIR`            | Numéro de sécurité sociale à quinze caractères, Corse comprise                | Clé mod-97, sexe, mois, département |
| `CARD`           | Carte bancaire à seize chiffres, American Express à quinze                    | Luhn, préfixe                       |
| `SIRET`, `SIREN` | D'un bloc ou groupés par trois chiffres                                       | Luhn                                |
| `LICENSE_PLATE`  | Plaque française depuis 2009 (`AB-123-CD`)                                    | Lettres admises                     |

Quatre types ne se reconnaissent qu'à leur libellé. Seule la valeur est
remplacée, le libellé reste lisible. `goanon.LabeledPatterns()` les donne seuls.

| Type          | Libellés                                                                   | Exemple                  |
| ------------- | -------------------------------------------------------------------------- | ------------------------ |
| `BIRTHDATE`   | né le, née le, date de naissance, born, date of birth, fecha de nacimiento | `né le 12/03/1980`       |
| `HEALTH_ID`   | RPPS, ADELI, FINESS, IPP, NIP, INS                                         | `RPPS 10003456789`       |
| `ID_DOCUMENT` | passeport, carte d'identité, CNI, titre de séjour, permis de conduire      | `Passeport n° 12AB34567` |
| `CASE_NUMBER` | RG, parquet, Portalis                                                      | `N° RG 23/01234`         |

Sans libellé, ces valeurs ne sont pas reconnues : une date isolée ou un numéro
de dix chiffres dans une colonne de tableur restent au modèle.

Restent des faux positifs que la forme ne permet pas d'écarter : un numéro de
version à quatre nombres est pris pour une adresse IP s'il n'est pas précédé de
« version », une référence de dix chiffres commençant par 0 pour un téléphone,
et une référence de neuf ou quatorze chiffres passe Luhn une fois sur dix.

## Secrets

Les types `API_KEY`, `JWT` et `SECRET` (jetons GitHub/Stripe/AWS, Bearer,
variables `*_PASSWORD`…) court-circuitent toute stratégie. Ils sont remplacés
par un marqueur fixe `⟦API_KEY_REDACTED⟧`, n'entrent ni dans `Mapping` ni dans
`OriginalToPlaceholder`, et ne sont pas restaurables. Leur forme de surface
n'apparaît pas non plus dans `Result.Entities`, sauf `WithExposeSecrets(true)`,
réservé au débogage local. Deux occurrences d'un même secret reçoivent un
marqueur identique et indistinct, sans corrélation possible.

`WithReversibleSecrets()` lève ce court-circuit, pour le cas où le texte
anonymisé doit revenir porteur de la valeur d'origine. C'est le cas d'un agent
qui lit un fichier de configuration puis le réécrit : sans l'option, le
marqueur remplace la clé dans le fichier. Le secret reçoit alors le
placeholder de la stratégie (`⟦API_KEY_1_nonce⟧` sous `tag`), entre dans
`Mapping` et `OriginalToPlaceholder`, et `Deanonymize` le restaure.

- **Ce qui ne change pas.** Le destinataire du texte anonymisé ne voit pas le
  secret, et `Result.Entities` masque toujours sa forme de surface, y compris
  dans une entité ordinaire de même forme.
- **Ce qui change.** La valeur du secret vit en clair dans le mapping : dans
  `Result.Mapping` et `Result.OriginalToPlaceholder`, dans la `Session`, dans
  tout `SessionState` sérialisé, et dans tout ce que l'appelant en sérialise
  ou en journalise. Une table de
  ré-identification conservée devient un coffre à secrets, à protéger comme
  tel. Deux occurrences d'un même secret partagent aussi un placeholder, donc
  se laissent relier.
- **Comparaison exacte.** Un secret est comparé octet pour octet, jamais par
  le rapprochement flou des autres entités (casse, espaces de bord) : deux
  mots de passe égaux à la casse près reçoivent deux placeholders et
  reviennent chacun tel quel. La passe de cohérence rattrape, dans le texte de
  l'appel, une occurrence exacte d'un secret de cet appel, jamais une
  variante. Une forme détectée comme secret le reste pour toute la session,
  même quand une entité ordinaire la porte aussi : cette entité reprend le
  placeholder du secret par la forme exacte, et sa forme est masquée dans
  `Result.Entities`. Une `Session` retient lesquelles de ses
  entrées sont des secrets, et son `SessionState` les liste dans `Secrets` :
  un état qui en porte passe en version 2, qu'une version antérieure de la
  bibliothèque refuse au lieu de mêler ces secrets au rapprochement flou. Un
  état sans secret reste en version 1.
- **Selon la stratégie.** Sous `redact`, l'option est sans effet : un secret
  garde le marqueur fixe, hors du mapping, sauf si son type a un
  `CustomReplacer` : `redact` conserve alors son entrée de mapping, comme pour
  tout type à `CustomReplacer`. Sous `hash`, il reçoit un digest HMAC
  comme toute entité.

## Placeholders

Format : `⟦TYPE_N_nonce⟧`. Les délimiteurs U+27E6/U+27E7 sont quasi inexistants
en texte naturel, et le nonce (3 octets, tiré par session) rend le format
imprédictible. Un placeholder ne peut donc pas être pré-injecté dans le texte
source. Si le texte source en contient un malgré tout, `Anonymize` retourne
`ErrPlaceholderCollision` au lieu de corrompre silencieusement le round-trip
(`WithEscapeCollisions()` échappe plutôt que d'échouer).

`Deanonymize` remplace en un scan unique et déterministe, et retourne
`ErrIncompleteMapping` si un placeholder subsiste en sortie.

Par défaut, `N` suit l'ordre d'apparition : la première personne d'un texte
est `PERSON_1`. Avec `WithIndexKey(clé)`, `N` est dérivé de l'entité elle-même,
par HMAC-SHA-256 de son type et de sa forme normalisée, entre 1 et 999 999. Une
même entité garde alors son index d'un appel à l'autre sans qu'aucune
correspondance ne soit conservée, et un placeholder recopié d'un texte anonymisé
plus tôt ne désigne plus, par un hasard de numérotation, une autre entité du
texte courant : hors session, seule une collision d'index le permettrait encore,
une chance sur un million environ par entité du même type. Le placeholder entier n'est stable que si son nonce l'est :
sans session, il est tiré à chaque appel ; une session restaurée à chaque appel
par `NewSessionFromState` avec le même nonce, sans correspondance, suffit. Deux entités qui tombent sur le même index le départagent, la
seconde prenant le suivant libre : son placeholder dépend alors des entités
présentes, et seule une session le garantit d'un appel à l'autre. La clé suit
les règles de celle de la stratégie `hash` : sans elle, un index se vérifierait
contre un dictionnaire de noms, et une clé vide ou trop courte fait échouer
l'appel. Une même clé relie une entité d'un texte à l'autre par son index :
dériver une clé par client ou par dossier pour compartimenter. L'option ne vaut
que pour les stratégies `tag` et `consistent`, hors remplaçants personnalisés.

L'ancien format `[TYPE_N]` reste accessible via `WithLegacyPlaceholders()`.
Attention, c'est un changement incompatible : les consommateurs qui parsent
`[PERSON_1]` doivent migrer ou activer cette option.

## Variantes d'un même nom

Par défaut, chaque forme de surface a son placeholder : « Erwan Kerjean » et
« Kerjean » en reçoivent deux, et le modèle ne peut pas relier une question sur
« Kerjean » à la ligne d'un tableau qui cite « Erwan Kerjean ».
`Config.MergeNameVariants` donne au nom de famille seul le placeholder du nom
complet, à la casse près (« Kerjean », « KERJEAN », « kerjean »).
`Config.MergeFirstNames` étend la règle au prénom seul (« Erwan ») : un prénom
courant désigne plus souvent quelqu'un d'autre, d'où une option distincte.

```go
anon := goanon.NewAnonymizer(rec, goanon.Config{
	Strategy:          goanon.TagReplace,
	ConsistentMap:     true,
	MergeNameVariants: true,
})
```

Ce qui est rapproché :

- une PER d'un seul mot, quand ce mot est le dernier mot (ou, avec
  `MergeFirstNames`, un autre mot à majuscule) d'**un seul** nom complet connu ;
- dans un appel, quel que soit l'ordre : « Kerjean… puis Erwan Kerjean » donne
  un seul placeholder, numéroté à la première mention ;
- dans une `Session`, d'un segment à l'autre : la session retient les noms
  complets vus, et les transmet par `SessionState` (version 3).

Ce qui ne l'est pas :

- un mot porté par deux noms complets distincts (« Erwan Kerjean » et « Anne
  Kerjean ») : « Kerjean » seul garde son placeholder. Un homonyme arrivé dans
  un segment ultérieur défait le rapprochement pour la suite ;
- une forme qu'un segment précédent a déjà placée pour elle-même : le texte déjà
  rendu ne change pas. Pour la rapprocher aussi, détecter d'abord tous les
  segments (`Anonymizer.Detect`), amorcer la session avec
  `Session.PrimeNames(entités)`, puis anonymiser ;
- une forme de secret réversible, une entité d'un autre type que PER, même de
  la forme d'une variante (« Kerjean » détecté en LOC garde son placeholder et
  se restitue « Kerjean »), les pronoms, surnoms et diminutifs ;
- les particules, même avec une majuscule (« Le » de « Marie Le Goff », « De »,
  « Van »…) : ce ne sont pas des mots de nom. Un nom composé à particule
  (« Le Goff ») n'est pas un nom complet : « Goff » seul ne lui est pas
  rapproché. Il porte pourtant « Goff », qu'il rend ambigu face à une autre
  personne (« Marie Le Goff ») ;
- sous les stratégies `hash` et `redact`, et sans `ConsistentMap` : l'option
  est sans effet.

La restitution rend le nom complet : le placeholder d'une variante restitue
« Erwan Kerjean » là où le texte disait « Kerjean ». C'est voulu pour une
réponse de modèle ; pour un document restauré par son mapping (`anon-doc
-save-mapping`), le texte restauré n'est plus identique à l'original, raison
pour laquelle l'option est désactivée par défaut. Avec `WithIndexKey`, une
variante prend l'index de son nom complet ; une requête qui ne cite que le nom
seul, sans le nom complet, lui donne l'index de sa propre forme.

Le rapprochement dépend du type que le détecteur donne à chaque forme. Le CRF
`fr` prend volontiers une raison sociale pour une personne (« Menuiserie
Kerjean » en PER) : « Kerjean » est alors porté par deux PER, jugé ambigu, et
plus rien n'est rapproché. `WithOrganizationReclassify()` reclasse en ORG une
PER dont le premier mot est un nom de commerce ou de profession (« Menuiserie »,
« Garage », « Cabinet »…) ou qui contient une forme juridique (« SARL »,
« SCI »…). Les listes sont `DefaultOrganizationPrefixes()` et
`DefaultLegalForms()`, qui en rendent une copie ;
`OrganizationReclassifyFilter(préfixes, formes)` en prend d'autres. Le CRF
classe aussi parfois le nom seul en LOC (« l'atelier Kerjean ») : un LOC n'est
jamais rapproché d'une PER, et ce cas reste ouvert.

La session retient les noms complets, et les noms composés à particule, dans
une table qui contient des données personnelles : elle vit jusqu'à `Close()` et figure dans le `SessionState`.
`PrimeNames` y écrit toujours, que l'anonymiseur rapproche les noms ou non : ne
l'appeler que pour un anonymiseur qui a `MergeNameVariants`. `SetMaxEntities`
borne aussi cette table : `Anonymize` et `PrimeNames` refusent avec
`ErrSessionFull` un appel qui la ferait dépasser. Un `SessionState` de version
1 ou 2 qui porte des noms est refusé (`ErrInvalidSessionState`).

Le rapprochement approximatif, avec ou sans cette option, réduit toute suite
d'espaces à une espace : « Erwan Kerjean » écrit avec une espace double ou
insécable, fréquent à l'extraction d'un PDF ou d'un DOCX, est la même valeur et
porte le même placeholder. Sous `WithIndexKey`, l'index d'une forme qui
contient de telles espaces change donc une fois par rapport aux versions
précédentes.

`ConsistencyPass` remplace aussi les mots d'un nom complet que le détecteur a
manqués ailleurs (« Kerjean » seul après « Erwan Kerjean »), avec ou sans
`MergeNameVariants`. Deux cas restent en clair, par prudence :

- un nom de famille porté par deux noms distincts, nom composé à particule
  compris (« Marie Le Goff » et « Le Goff ») : ses occurrences seules non
  détectées pourraient désigner l'un ou l'autre. Un nom de famille courant
  (« Martin ») tombe souvent dans ce cas ; seul le détecteur, ou la
  vérification stricte, les couvre ;
- une particule (« Le », « De ») : la remplacer masquerait chaque article du
  texte.

Une forme détectée seule (« Dupont » en PER) garde, pour ses occurrences
manquées, son propre placeholder plutôt que celui du nom complet qui contient
le même mot.

Le CRF découpe ses séquences aux fins de ligne et de phrase, pas aux
tabulations : dans un tableau collé en texte, « Jean Dupont⇥Rennes » peut sortir
en une seule entité. `SeparatorSplitFilter()` (à passer à `WithPostFilters`)
coupe une entité à la tabulation, à « | » et au retour à la ligne.

## Stratégie `redact` (caviardage)

L'entité est remplacée par un bloc de `█` dont la longueur est **tirée
indépendamment du texte remplacé**, entre `DefaultRedactMinRunes` (4) et
`DefaultRedactMaxRunes` (8) caractères, via `crypto/rand`. Un bloc dont la
longueur reproduisait celle de l'entité — le comportement historique — était un
canal auxiliaire : « ██████ habite à ████ » divulgue la taille de chaque forme
de surface, ce qui suffit souvent à ré-identifier par croisement avec un
annuaire ou une liste de noms.

```go
cfg := anonymizer.Config{
    Strategy:       anonymizer.Redact,
    RedactMinRunes: 6, // Min == Max ⇒ longueur constante
    RedactMaxRunes: 6,
}
```

Bornes incohérentes (min < 1, max < min, max > `MaxRedactRunes` = 64) →
`ErrInvalidRedactRange`, plutôt qu'un caviardage silencieusement inefficace.

Le tirage a lieu **par occurrence** : deux mentions de la même personne ne se
laissent pas relier par une longueur de bloc commune.

Conséquence directe : `redact` est **irréversible**, comme les secrets. Ni
`Result.Mapping`, ni `Result.OriginalToPlaceholder`, ni la `Session` ne
conservent d'entrée pour les entités caviardées — plusieurs entités distinctes
produisent le même bloc, un mapping à clés collisionnelles ferait restaurer du
texte faux par `Deanonymize`. Le cache de cohérence (`ConsistentMap`) est
également court-circuité : il n'a rien à stabiliser et retiendrait des formes de
surface en mémoire. Seuls les types confiés à un `CustomReplacer` gardent leur
entrée de mapping, leur placeholder étant sous le contrôle de l'appelant.

Le vidage intervient **après** les passes de post-traitement et la vérification,
qui s'appuient sur le mapping pour traquer les occurrences résiduelles.

En CLI, `-strategy redact` combiné à `-save-mapping` ou `-save-mapping-insecure`
est refusé au démarrage. Le nombre d'entités traitées reste disponible via
`docprocessor.Report.TotalEntities()`.

## Stratégie `hash`

Le pseudonyme est dérivé par HMAC-SHA-256 avec une clé secrète (pepper). Un
SHA-256 non salé sur des noms propres se casse par dictionnaire en quelques
secondes. La clé se fournit par variable d'environnement, jamais par flag CLI,
car les arguments de processus sont visibles dans `ps` et les logs
d'orchestrateur :

```bash
export GOANON_HASH_KEY="$(openssl rand -hex 32)"   # 32 octets minimum
anon-doc -model auto -strategy hash -input doc.docx -output out.docx
```

Sans clé, la stratégie échoue au lieu de se dégrader silencieusement.
`-insecure-hash` rétablit l'ancien SHA-256 nu pour les démonstrations, avec
avertissement.

`-hash-scope` (ou `goanon.WithHashScope`) entre dans le HMAC. Par défaut, une
même clé produit le même pseudonyme partout : la corrélation entre documents
devient possible, parfois voulue pour l'analyse, parfois interdite. Un scope par
dossier ou par client casse ce chaînage.

## Vérification de la sortie

La sortie anonymisée est recontrôlée avant d'être rendue : formes de surface du
mapping encore présentes, identifiants structurés (e-mail, IBAN, jetons…)
re-détectables, corruption d'encodage, placeholder déjà présent dans la source.
Le contrôle raisonne par zones sûres. Les spans écrits par l'anonymiseur sont
exclus du scan, si bien qu'un pseudonyme ou un digest n'est jamais compté comme
une fuite.

```go
// Observation : rapport attaché au résultat, rien n'est bloqué.
res, _ := anon.Anonymize(ctx, texte, goanon.WithVerification())
res.Verification.OK()      // false s'il reste quelque chose
res.Verification.Leaks     // offsets et types, jamais le texte fuité

// Fail-closed : une seule fuite suffit à refuser de produire une sortie.
res, err := anon.Anonymize(ctx, texte, goanon.WithStrictVerification())
```

En ligne de commande, `-strict` sur `anon-doc`, `demo` et `server` :

```bash
anon-doc -model auto -strict -input rapport.docx -output rapport_anon.docx
```

En mode strict, `anon-doc` n'écrit aucun fichier de sortie si un segment fuit,
et le serveur répond `422` sans corps anonymisé. Sans `-strict`, le rapport part
sur stderr (comptes par nature de fuite, jamais de contenu).

Le jeu de motifs re-passé sur la sortie est indépendant de la configuration du
`Recognizer`. Si le pipeline n'a pas activé `WithBuiltinRegexPatterns()`, les
e-mails restés en clair _seront_ signalés, ils sont bien là. Pour restreindre la
vérification en connaissance de cause : `goanon.WithVerifyPatterns(...)`.

## Rappel et presets (orientation conformité)

Pour la conformité, le rappel prime sur la précision. Un faux positif est un
sur-caviardage bénin ; un faux négatif est une donnée personnelle laissée en
clair. `eval` publie donc précision et rappel séparément, par type et par
langue, et le F2 (rappel pondéré ×2) comme métrique de référence :

```bash
eval -model model_fr.crf.gz -lang fr -test corpus.conll \
  -gazetteers "firstnames:data/eu_prenoms.txt" -preset high-recall
```

Deux presets sont fournis (`goanon.Balanced` / `goanon.HighRecall`, ou
`-preset`). `balanced` est le compromis F1 par défaut ; `high-recall` injecte en
PER les prénoms du gazetteer manqués par le modèle. La recommandation RGPD est
`high-recall` plus mode strict. Le corpus
`pkg/ner/testdata/known_leaks_fr.txt` verrouille en CI la non-régression du
rappel sur des fuites historiques.
