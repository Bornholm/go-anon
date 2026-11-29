// Package xlsx anonymise les classeurs Office Open XML (.xlsx).
//
// Un classeur est une archive ZIP de parties XML. Le walker expose comme
// segments le texte que montrent les cellules : chaînes partagées
// (xl/sharedStrings.xml), chaînes en ligne, résultats texte des formules et
// nombres constants. Le reste de l'archive est recopié tel quel.
//
// Ce qu'il ne sait pas réécrire sans casser le classeur (noms de feuilles,
// en-têtes et pieds de page, texte des formules, en-têtes de tableaux, valeurs
// en cache des graphiques et des tableaux croisés), il l'expose en lecture
// seule (docprocessor.ReadOnlyTextWalker) : le pipeline y cherche les entités et
// les signale sans les retirer.
package xlsx

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/bornholm/go-anon/pkg/docprocessor"
)

// part est une entrée de l'archive. tree n'est renseigné que pour les parties
// que le walker lit ; dirty demande leur resérialisation à l'écriture.
type part struct {
	name   string
	method uint16
	data   []byte
	tree   *node
	dirty  bool
}

type sheet struct {
	name string // nom affiché, contenu potentiellement identifiant
	part *part
	// header désigne les cellules d'en-tête des tableaux (Ctrl+L) : Excel exige
	// qu'elles restent identiques au nom de colonne déclaré dans le tableau.
	// Une cellule est reconnue par sa référence @r, que les producteurs
	// courants écrivent toujours ; sans elle, l'en-tête serait réécrit et
	// Excel le réparerait, sans fuite : les noms de colonnes restent exposés
	// en lecture seule.
	header map[cellRef]bool
}

type cellRef struct{ col, row int }

// Walker implémente docprocessor.Walker pour les classeurs XLSX.
type Walker struct {
	parts  []*part // dans l'ordre de l'archive
	wb     *part
	byName map[string]*part
	sheets []*sheet
	shared *part
	sis    []*node // éléments <si> de la table des chaînes partagées
	tables []*part // parties xl/tables/*.xml rattachées aux feuilles
}

var (
	_ docprocessor.Walker             = (*Walker)(nil)
	_ docprocessor.Saver              = (*Walker)(nil)
	_ docprocessor.ReadOnlyTextWalker = (*Walker)(nil)
	_ docprocessor.Sanitizer          = (*Walker)(nil)
)

// NewWalkerFromFile ouvre un classeur XLSX.
func NewWalkerFromFile(path string) (docprocessor.Walker, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("ouverture XLSX %q : %w", path, err)
	}
	defer zr.Close()
	return newWalker(&zr.Reader)
}

func newWalker(zr *zip.Reader) (*Walker, error) {
	w := &Walker{byName: map[string]*part{}}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("lecture entrée %s : %w", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("lecture entrée %s : %w", f.Name, err)
		}
		p := &part{name: f.Name, method: f.Method, data: data}
		w.parts = append(w.parts, p)
		w.byName[f.Name] = p
	}

	wbName := "xl/workbook.xml"
	if rels, err := w.rels("_rels/.rels"); err == nil {
		for _, r := range rels {
			if strings.HasSuffix(r.typ, "/officeDocument") {
				wbName = resolve("", r.target)
			}
		}
	}
	wbPart, err := w.parsed(wbName)
	if err != nil {
		return nil, fmt.Errorf("classeur XLSX : %w", err)
	}
	w.wb = wbPart
	wb := wbPart.tree
	wbRels, err := w.rels(relsName(wbName))
	if err != nil {
		return nil, fmt.Errorf("relations du classeur : %w", err)
	}
	targets := map[string]rel{}
	for _, r := range wbRels {
		targets[r.id] = rel{typ: r.typ, target: resolve(path.Dir(wbName), r.target)}
		if strings.HasSuffix(r.typ, "/sharedStrings") {
			p, err := w.parsed(resolve(path.Dir(wbName), r.target))
			if err != nil {
				return nil, fmt.Errorf("chaînes partagées : %w", err)
			}
			w.shared = p
		}
	}
	if w.shared != nil {
		if sst := w.shared.tree.root(); sst != nil {
			w.sis = sst.elements("si")
		}
	}

	root := wb.root()
	if root == nil {
		return nil, fmt.Errorf("classeur XLSX vide")
	}
	if sheets := root.child("sheets"); sheets != nil {
		for _, s := range sheets.elements("sheet") {
			r, ok := targets[s.attr("id")]
			if !ok {
				// Une feuille sans partie serait recopiée sans être lue.
				return nil, fmt.Errorf("feuille sans relation dans le classeur (%s)", s.attr("id"))
			}
			if !strings.HasSuffix(r.typ, "/worksheet") {
				continue // feuille de graphique, de dialogue ou macro : pas de cellules
			}
			p, err := w.parsed(r.target)
			if err != nil {
				return nil, fmt.Errorf("feuille %s : %w", r.target, err)
			}
			sh := &sheet{name: s.attr("name"), part: p, header: map[cellRef]bool{}}
			if err := w.loadTables(sh); err != nil {
				return nil, err
			}
			w.sheets = append(w.sheets, sh)
		}
	}
	return w, nil
}

// loadTables relève les cellules d'en-tête des tableaux d'une feuille.
func (w *Walker) loadTables(sh *sheet) error {
	rels, err := w.rels(relsName(sh.part.name))
	if err != nil {
		return nil // feuille sans relation
	}
	for _, r := range rels {
		if !strings.HasSuffix(r.typ, "/table") {
			continue
		}
		p, err := w.parsed(resolve(path.Dir(sh.part.name), r.target))
		if err != nil {
			return fmt.Errorf("tableau %s : %w", r.target, err)
		}
		w.tables = append(w.tables, p)
		t := p.tree.root()
		if t == nil {
			continue
		}
		rows := 1
		if v := t.attr("headerRowCount"); v != "" {
			rows, _ = strconv.Atoi(v)
		}
		from, to, ok := parseRange(t.attr("ref"))
		if !ok {
			continue
		}
		for row := from.row; row < from.row+rows && row <= to.row; row++ {
			for col := from.col; col <= to.col; col++ {
				sh.header[cellRef{col, row}] = true
			}
		}
	}
	return nil
}

// Walk parcourt les cellules feuille par feuille, ligne par ligne : le modèle
// lit ainsi les valeurs d'une ligne à la suite. Une chaîne partagée n'est
// rendue qu'une fois, à sa première cellule : la réécrire change toutes les
// cellules qui la citent. Les chaînes partagées qu'aucune cellule ne cite
// viennent en dernier : invisibles dans Excel, elles restent dans le fichier.
//
// Une chaîne partagée citée par un en-tête de tableau ne se réécrit pas : elle
// changerait l'en-tête. Chaque cellule de données qui la cite est rendue à
// part, et remplacée en chaîne en ligne, sans toucher à la chaîne partagée.
func (w *Walker) Walk(fn func(docprocessor.Segment) error) error {
	seen := make([]bool, len(w.sis))
	header := w.headerStrings()
	for _, sh := range w.sheets {
		data := sh.part.tree.root().child("sheetData")
		if data == nil {
			continue
		}
		for _, row := range data.elements("row") {
			for _, c := range row.elements("c") {
				if ref, ok := parseRef(c.attr("r")); ok && sh.header[ref] {
					continue
				}
				if err := w.walkCell(sh, c, seen, header, fn); err != nil {
					return err
				}
			}
		}
	}
	for i, si := range w.sis {
		if !seen[i] && !header[i] {
			if err := w.yieldRich(si, w.shared, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// headerStrings marque les chaînes partagées citées par une cellule d'en-tête
// de tableau.
func (w *Walker) headerStrings() []bool {
	header := make([]bool, len(w.sis))
	for _, sh := range w.sheets {
		if len(sh.header) == 0 {
			continue
		}
		for _, row := range sh.part.tree.root().child("sheetData").elements("row") {
			for _, c := range row.elements("c") {
				if ref, ok := parseRef(c.attr("r")); ok && sh.header[ref] {
					if i, ok := w.sharedIndex(c); ok {
						header[i] = true
					}
				}
			}
		}
	}
	return header
}

func (w *Walker) walkCell(sh *sheet, c *node, seen, header []bool, fn func(docprocessor.Segment) error) error {
	v := c.child("v")
	switch c.attr("t") {
	case "s":
		i, ok := w.sharedIndex(c)
		if !ok {
			return nil
		}
		if header[i] {
			return yield(fn, richText(w.sis[i]), func(text string) {
				toInlineString(c, text)
				sh.part.dirty = true
			})
		}
		if seen[i] {
			return nil
		}
		seen[i] = true
		return w.yieldRich(w.sis[i], w.shared, fn)
	case "inlineStr":
		if is := c.child("is"); is != nil {
			return w.yieldRich(is, sh.part, fn)
		}
	case "str":
		// Résultat texte d'une formule. La formule elle-même reste : elle est
		// exposée en lecture seule.
		if v == nil {
			return nil
		}
		// <v> ne prend pas xml:space : les blancs de bord y sont gardés.
		return yield(fn, v.textContent(), func(text string) {
			v.children = []*node{{kind: kindText, text: text}}
			sh.part.dirty = true
		})
	case "", "n":
		// Un nombre constant peut être un téléphone, un code postal, un
		// identifiant. Remplacé, il devient une chaîne en ligne. Le résultat
		// numérique d'une formule est laissé : il se recalcule.
		if v == nil || c.child("f") != nil {
			return nil
		}
		return yield(fn, v.textContent(), func(text string) {
			toInlineString(c, text)
			sh.part.dirty = true
		})
	}
	return nil
}

// Rows parcourt les lignes de chaque feuille, en lecture seule, avec le
// texte de chaque cellule rangé à l'index de sa colonne (0 pour A), "" pour
// une cellule vide ou absente. sheet est le rang de la feuille (0 pour la
// première).
//
// Walk rend chaque texte seul ; Rows donne sa place dans le tableau, pour
// qu'un appelant puisse le faire lire au modèle avec sa ligne et l'en-tête de
// sa colonne, comme une ligne de CSV. Les cellules d'en-tête des tableaux sont
// rendues aussi : elles nomment les colonnes.
func (w *Walker) Rows(fn func(sheet int, cells []string) error) error {
	for i, sh := range w.sheets {
		data := sh.part.tree.root().child("sheetData")
		for _, row := range data.elements("row") {
			var cells []string
			next := 0
			for _, c := range row.elements("c") {
				col := next
				if ref, ok := parseRef(c.attr("r")); ok {
					col = ref.col - 1
				}
				// Une référence absurde ne doit pas allouer une ligne géante.
				if col < next || col > maxColumns {
					col = next
				}
				for len(cells) < col {
					cells = append(cells, "")
				}
				cells = append(cells, w.cellText(c))
				next = col + 1
			}
			if err := fn(i, cells); err != nil {
				return err
			}
		}
	}
	return nil
}

// maxColumns est le nombre de colonnes d'une feuille Excel (XFD).
const maxColumns = 16384

// cellText retourne le texte affiché d'une cellule : sa chaîne, partagée ou
// en ligne, ou sa valeur brute.
func (w *Walker) cellText(c *node) string {
	switch c.attr("t") {
	case "s":
		if i, ok := w.sharedIndex(c); ok {
			return richText(w.sis[i])
		}
		return ""
	case "inlineStr":
		if is := c.child("is"); is != nil {
			return richText(is)
		}
		return ""
	}
	if v := c.child("v"); v != nil {
		return v.textContent()
	}
	return ""
}

// sharedIndex retourne le rang de la chaîne partagée d'une cellule t="s".
func (w *Walker) sharedIndex(c *node) (int, bool) {
	v := c.child("v")
	if c.attr("t") != "s" || v == nil {
		return 0, false
	}
	i, err := strconv.Atoi(strings.TrimSpace(v.textContent()))
	if err != nil || i < 0 || i >= len(w.sis) {
		return 0, false
	}
	return i, true
}

// yield rend un segment s'il porte du texte.
func yield(fn func(docprocessor.Segment) error, text string, replace func(string)) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	return fn(docprocessor.Segment{Text: text, Replace: replace})
}

// yieldRich rend le texte d'un <si> ou d'un <is> : un <t> seul, ou des runs
// <r><t> de mises en forme différentes. Les lectures phonétiques (<rPh>) ne
// sont pas affichées ; elles sont retirées au remplacement.
func (w *Walker) yieldRich(n *node, owner *part, fn func(docprocessor.Segment) error) error {
	return yield(fn, richText(n), func(text string) {
		setRich(n, text)
		owner.dirty = true
	})
}

// richText concatène le texte affiché d'un <si> ou d'un <is>.
func richText(n *node) string {
	var b strings.Builder
	for _, c := range n.children {
		switch {
		case c.is("t"):
			b.WriteString(c.textContent())
		case c.is("r"):
			if t := c.child("t"); t != nil {
				b.WriteString(t.textContent())
			}
		}
	}
	return b.String()
}

// setRich remplace le texte d'un <si> ou d'un <is>. Avec plusieurs runs, le
// texte va au premier, qui garde sa mise en forme ; les autres sont retirés :
// une entité peut chevaucher deux runs, et le remplacement ne se répartit pas.
func setRich(n *node, text string) {
	var first *node
	kept := n.children[:0]
	for _, c := range n.children {
		switch {
		case c.is("rPh"):
			continue
		case c.is("t") || c.is("r"):
			if first != nil {
				continue
			}
			first = c
		}
		kept = append(kept, c)
	}
	n.children = kept
	if first == nil {
		first = &node{kind: kindElement, name: prefix(n.name) + "t"}
		n.children = append([]*node{first}, n.children...)
	}
	if first.is("r") {
		t := first.child("t")
		if t == nil {
			t = &node{kind: kindElement, name: prefix(first.name) + "t"}
			first.children = append(first.children, t)
		}
		t.setText(text)
		return
	}
	first.setText(text)
}

// toInlineString change une cellule numérique en chaîne en ligne : <v> laisse
// sa place à <is><t>, à la même position (l'ordre des enfants de <c> est fixé
// par le schéma).
func toInlineString(c *node, text string) {
	p := prefix(c.name)
	t := &node{kind: kindElement, name: p + "t"}
	t.setText(text)
	is := &node{kind: kindElement, name: p + "is", children: []*node{t}}
	for i, ch := range c.children {
		if ch.is("v") {
			c.children[i] = is
			c.setAttr("", "t", "inlineStr")
			return
		}
	}
	c.children = append(c.children, is)
	c.setAttr("", "t", "inlineStr")
}

// SaveTo écrit le classeur, les parties modifiées resérialisées, les autres
// recopiées octet pour octet, dans l'ordre de l'archive d'origine.
func (w *Walker) SaveTo(ctx context.Context, outputPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.dropStaleResults()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range w.parts {
		data := p.data
		if p.dirty && p.tree != nil {
			var err error
			if data, err = serialize(p.tree); err != nil {
				return fmt.Errorf("sérialisation %s : %w", p.name, err)
			}
		}
		if err := writeEntry(zw, p.name, p.method, data); err != nil {
			return fmt.Errorf("écriture %s : %w", p.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return os.WriteFile(outputPath, buf.Bytes(), 0o600)
}

// dropStaleResults retire, dans un classeur dont des cellules ont été
// réécrites, le résultat en cache des formules à résultat non textuel, et
// demande un recalcul à l'ouverture (calcPr fullCalcOnLoad). Sans cela, =B2
// afficherait encore le téléphone que B2 portait avant d'être remplacé, tant
// que le tableur ne recalcule pas. Les résultats texte (t="str") sont des
// segments : ils ont déjà été anonymisés.
func (w *Walker) dropStaleResults() {
	modified := w.shared != nil && w.shared.dirty
	for _, sh := range w.sheets {
		modified = modified || sh.part.dirty
	}
	if !modified {
		return
	}
	for _, sh := range w.sheets {
		rows := sh.part.tree.root().child("sheetData").elements("row")
		// Une formule matricielle ou une table de données n'est portée que par
		// la cellule maîtresse (<f t="array" ref="A1:B3">, t="dataTable") : les
		// autres cellules de la plage n'ont que leur résultat. Elles sont
		// situées par leur référence @r, que les producteurs courants (Excel,
		// LibreOffice, openpyxl, OpenXML SDK) écrivent toujours.
		var arrays [][2]cellRef
		for _, row := range rows {
			for _, c := range row.elements("c") {
				if f := c.child("f"); f != nil && (f.attr("t") == "array" || f.attr("t") == "dataTable") {
					if from, to, ok := parseRange(f.attr("ref")); ok {
						arrays = append(arrays, [2]cellRef{from, to})
					}
				}
			}
		}
		inArray := func(c *node) bool {
			ref, ok := parseRef(c.attr("r"))
			if !ok {
				return false
			}
			for _, a := range arrays {
				if ref.col >= a[0].col && ref.col <= a[1].col && ref.row >= a[0].row && ref.row <= a[1].row {
					return true
				}
			}
			return false
		}
		for _, row := range rows {
			for _, c := range row.elements("c") {
				t := c.attr("t")
				if t == "str" || t == "inlineStr" || t == "s" || (c.child("f") == nil && !inArray(c)) {
					continue
				}
				kept := c.children[:0]
				for _, ch := range c.children {
					if !ch.is("v") {
						kept = append(kept, ch)
					}
				}
				if len(kept) != len(c.children) {
					c.children = kept
					// Sans valeur, un type booléen, erreur ou date ne
					// désigne plus rien.
					c.removeAttr("t")
					sh.part.dirty = true
				}
			}
		}
	}
	wb := w.workbook().root()
	if wb == nil {
		return
	}
	calc := wb.child("calcPr")
	if calc == nil {
		// calcPr suit definedNames dans l'ordre du schéma, et précède
		// oleSize, customWorkbookViews, pivotCaches…
		calc = &node{kind: kindElement, name: prefix(wb.name) + "calcPr"}
		at := len(wb.children)
		after := map[string]bool{"oleSize": true, "customWorkbookViews": true, "pivotCaches": true, "smartTagPr": true,
			"smartTagTypes": true, "webPublishing": true, "fileRecoveryPr": true, "webPublishObjects": true, "extLst": true}
		for i, ch := range wb.children {
			if ch.kind == kindElement && after[localName(ch.name)] {
				at = i
				break
			}
		}
		wb.children = append(wb.children[:at], append([]*node{calc}, wb.children[at:]...)...)
	}
	calc.setAttr("", "fullCalcOnLoad", "1")
	w.wb.dirty = true
}

// writeEntry écrit une entrée avec son CRC et ses tailles dans l'en-tête
// local, sans data descriptor, que des lecteurs stricts refusent (cf. le
// walker ODT). Une méthode autre que Store est écrite en Deflate.
func writeEntry(zw *zip.Writer, name string, method uint16, data []byte) error {
	payload := data
	if method != zip.Store {
		method = zip.Deflate
		var buf bytes.Buffer
		fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			return err
		}
		if _, err := fw.Write(data); err != nil {
			return err
		}
		if err := fw.Close(); err != nil {
			return err
		}
		payload = buf.Bytes()
	}
	fw, err := zw.CreateRaw(&zip.FileHeader{
		Name:               name,
		Method:             method,
		CompressedSize64:   uint64(len(payload)),
		UncompressedSize64: uint64(len(data)),
		CRC32:              crc32.ChecksumIEEE(data),
	})
	if err != nil {
		return err
	}
	_, err = fw.Write(payload)
	return err
}

// --- parties et relations ---

func (w *Walker) workbook() *node {
	if w.wb == nil {
		return nil
	}
	return w.wb.tree
}

type rel struct{ id, typ, target string }

// tree retourne l'arbre d'une partie, chargé à la première demande.
func (w *Walker) tree(name string) (*node, error) {
	p, err := w.parsed(name)
	if err != nil {
		return nil, err
	}
	return p.tree, nil
}

func (w *Walker) parsed(name string) (*part, error) {
	p, ok := w.byName[name]
	if !ok {
		return nil, fmt.Errorf("partie %s absente", name)
	}
	if p.tree == nil {
		t, err := parseXML(p.data)
		if err != nil {
			return nil, fmt.Errorf("analyse %s : %w", name, err)
		}
		p.tree = t
	}
	return p, nil
}

// rels lit une partie de relations. Les relations externes (liens hypertexte)
// gardent leur cible brute.
func (w *Walker) rels(name string) ([]rel, error) {
	t, err := w.tree(name)
	if err != nil {
		return nil, err
	}
	root := t.root()
	if root == nil {
		return nil, nil
	}
	var out []rel
	for _, r := range root.elements("Relationship") {
		out = append(out, rel{id: r.attr("Id"), typ: r.attr("Type"), target: r.attr("Target")})
	}
	return out, nil
}

// relsName donne la partie de relations d'une partie : xl/workbook.xml →
// xl/_rels/workbook.xml.rels.
func relsName(name string) string {
	return path.Join(path.Dir(name), "_rels", path.Base(name)+".rels")
}

// resolve résout la cible d'une relation, relative au dossier de la partie
// source, ou absolue depuis la racine du paquet.
func resolve(dir, target string) string {
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(path.Clean(target), "/")
	}
	return strings.TrimPrefix(path.Join(dir, target), "/")
}

// --- références de cellules ---

// parseRef lit une référence de cellule « AB12 », sans les $ éventuels.
func parseRef(s string) (cellRef, bool) {
	s = strings.ReplaceAll(s, "$", "")
	i := 0
	col := 0
	for i < len(s) && s[i] >= 'A' && s[i] <= 'Z' {
		col = col*26 + int(s[i]-'A'+1)
		i++
	}
	if i == 0 || i == len(s) {
		return cellRef{}, false
	}
	row, err := strconv.Atoi(s[i:])
	if err != nil || row <= 0 {
		return cellRef{}, false
	}
	return cellRef{col, row}, true
}

func parseRange(s string) (cellRef, cellRef, bool) {
	a, b, found := strings.Cut(s, ":")
	from, ok := parseRef(a)
	if !ok {
		return cellRef{}, cellRef{}, false
	}
	if !found {
		return from, from, true
	}
	to, ok := parseRef(b)
	return from, to, ok
}

// --- texte non réécrivable ---

// ReadOnlyText expose le texte que le walker ne réécrit pas. Les libellés
// désignent la feuille par son rang : son nom est du contenu.
func (w *Walker) ReadOnlyText() []docprocessor.ReadOnlyRegion {
	var regions []docprocessor.ReadOnlyRegion
	add := func(label string, texts []string) {
		var kept []string
		for _, t := range texts {
			if t = strings.TrimSpace(t); t != "" {
				kept = append(kept, t)
			}
		}
		if len(kept) > 0 {
			regions = append(regions, docprocessor.ReadOnlyRegion{Label: label, Text: strings.Join(kept, "\n")})
		}
	}

	var names []string
	for _, sh := range w.sheets {
		names = append(names, sh.name)
	}
	add("noms des feuilles", names)

	// Noms définis : leur formule peut porter une chaîne littérale.
	if wb := w.workbook(); wb != nil {
		var defined []string
		for _, d := range wb.findAll("definedName") {
			defined = append(defined, formulaLiterals(d.textContent())...)
		}
		add("noms définis", defined)
	}

	for i, sh := range w.sheets {
		root := sh.part.tree.root()
		var hf []string
		if h := root.child("headerFooter"); h != nil {
			for _, c := range h.children {
				if c.kind == kindElement {
					hf = append(hf, headerFooterText(c.textContent()))
				}
			}
		}
		add(fmt.Sprintf("feuille %d : en-têtes et pieds de page", i+1), hf)

		// Formules des cellules, de la validation des données et de la mise
		// en forme conditionnelle.
		var formulas []string
		for _, name := range []string{"f", "formula", "formula1", "formula2"} {
			for _, f := range root.findAll(name) {
				formulas = append(formulas, formulaLiterals(f.textContent())...)
			}
		}
		add(fmt.Sprintf("feuille %d : texte des formules", i+1), formulas)

		// Liens hypertexte : texte affiché, info-bulle, cible interne.
		var links []string
		for _, h := range root.findAll("hyperlink") {
			links = append(links, h.attr("display"), h.attr("tooltip"), h.attr("location"))
		}
		add(fmt.Sprintf("feuille %d : liens hypertexte", i+1), links)
	}

	var headers []string
	for _, t := range w.tables {
		for _, c := range t.tree.findAll("tableColumn") {
			headers = append(headers, c.attr("name"))
		}
	}
	add("en-têtes des tableaux", headers)

	for _, p := range w.parts {
		if !strings.HasSuffix(p.name, ".xml") {
			continue
		}
		switch rootLocalName(p.data) {
		case "chartSpace":
			add("graphique "+path.Base(p.name)+" (valeurs en cache)", cachedStrings(p, "strCache"))
			add("graphique "+path.Base(p.name)+" (titres et étiquettes)", textRuns(p))
		case "wsDr":
			add("dessin "+path.Base(p.name)+" (zones de texte et formes)", textRuns(p))
		case "pivotCacheDefinition", "pivotCacheRecords":
			add("tableau croisé "+path.Base(p.name)+" (valeurs en cache)", pivotStrings(p))
		case "externalLink":
			add("liaison externe "+path.Base(p.name)+" (valeurs en cache)", cachedStrings(p, "sheetData"))
		}
	}
	return regions
}

// cachedStrings relève le texte des éléments <v> sous un conteneur donné.
func cachedStrings(p *part, container string) []string {
	t, err := parseXML(p.data)
	if err != nil {
		return nil
	}
	var out []string
	for _, c := range t.findAll(container) {
		for _, v := range c.findAll("v") {
			out = append(out, v.textContent())
		}
	}
	return out
}

// textRuns relève le texte des runs DrawingML (<a:t>) d'une partie : zones
// de texte, formes, titres et étiquettes de graphiques.
func textRuns(p *part) []string {
	t, err := parseXML(p.data)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range t.findAll("t") {
		out = append(out, r.textContent())
	}
	return out
}

// pivotStrings relève les valeurs texte d'un cache de tableau croisé : les
// éléments <s v="…"> des sharedItems et des enregistrements.
func pivotStrings(p *part) []string {
	t, err := parseXML(p.data)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range t.findAll("s") {
		out = append(out, s.attr("v"))
	}
	for _, f := range t.findAll("cacheField") {
		out = append(out, f.attr("name"))
	}
	return out
}

// hfCode reconnaît les codes de mise en forme d'un en-tête Excel : section
// (&L, &C, &R), champ (&P, &N, &D, &T, &F, &A, &Z, &G), police (&"Arial,Gras"),
// taille (&12), couleur (&K00FF00), styles (&B, &I, &U, &E, &S, &X, &Y).
var hfCode = regexp.MustCompile(`&(?:"[^"]*"|K[0-9A-Fa-f]{6}|K\d{2}[+-]\d{3}|\d+|[A-Za-z])`)

func headerFooterText(s string) string {
	s = strings.ReplaceAll(s, "&&", "\x00")
	s = hfCode.ReplaceAllString(s, " ")
	return strings.ReplaceAll(s, "\x00", "&")
}

// formulaLiterals extrait les chaînes littérales d'une formule (« "Dupont" »,
// guillemets doublés pour s'échapper) : le reste n'est que références et
// fonctions.
func formulaLiterals(f string) []string {
	var out []string
	for i := 0; i < len(f); i++ {
		if f[i] != '"' {
			continue
		}
		var b strings.Builder
		j := i + 1
		for ; j < len(f); j++ {
			if f[j] == '"' {
				if j+1 < len(f) && f[j+1] == '"' {
					b.WriteByte('"')
					j++
					continue
				}
				break
			}
			b.WriteByte(f[j])
		}
		out = append(out, b.String())
		i = j
	}
	return out
}
