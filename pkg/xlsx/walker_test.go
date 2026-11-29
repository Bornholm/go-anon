package xlsx

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/docprocessor"
)

const ns = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ` +
	`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

// fixture est un classeur minimal à deux feuilles : chaînes partagées (dont
// une à deux runs, une citée deux fois et une orpheline), chaîne en ligne,
// nombre, formule texte, tableau, en-tête de page, commentaire et propriétés.
func fixture() map[string]string {
	return map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
			`</Relationships>`,
		"docProps/core.xml": `<?xml version="1.0"?><cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:creator>Jeanne Martin</dc:creator></cp:coreProperties>`,
		"xl/workbook.xml": `<?xml version="1.0"?><workbook ` + ns + `><sheets>` +
			`<sheet name="Clients" sheetId="1" r:id="rId1"/><sheet name="Dossier Bernard" sheetId="2" r:id="rId2"/>` +
			`</sheets><definedNames><definedName name="contact">"Paul Durand"</definedName></definedNames></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="/xl/worksheets/sheet2.xml"/>` +
			`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>` +
			`</Relationships>`,
		"xl/sharedStrings.xml": `<?xml version="1.0"?><sst ` + ns + ` count="5" uniqueCount="5">` +
			`<si><t>Nom</t></si>` +
			`<si><t>Jean Dupont</t></si>` +
			`<si><r><rPr><b/></rPr><t>Marie </t></r><r><t>Curie</t></r><rPh sb="0" eb="1"><t>まり</t></rPh></si>` +
			`<si><t>Orpheline Leroy</t></si>` +
			`<si><t>Téléphone</t></si>` +
			`</sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0"?><worksheet ` + ns + `><sheetData>` +
			`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>4</v></c></row>` +
			`<row r="2"><c r="A2" t="s"><v>1</v></c><c r="B2" s="1"><v>612345678</v></c></row>` +
			`<row r="3"><c r="A3" t="s"><v>2</v></c><c r="B3"><f>A1&amp;" Lucie Morel"</f><v>3</v></c></row>` +
			`<row r="4"><c r="A4" t="s"><v>1</v></c><c r="B4" t="inlineStr"><is><t>Rue Victor Hugo</t></is></c></row>` +
			`</sheetData><headerFooter><oddHeader>&amp;L&amp;"Arial,Gras"Préparé par Alain Petit&amp;RPage &amp;P</oddHeader></headerFooter></worksheet>`,
		"xl/worksheets/_rels/sheet1.xml.rels": `<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/table" Target="../tables/table1.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/comments" Target="../comments1.xml"/>` +
			`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="mailto:jean.dupont@example.org" TargetMode="External"/>` +
			`</Relationships>`,
		"xl/tables/table1.xml": `<?xml version="1.0"?><table ` + ns + ` id="1" name="T" ref="A1:B4"><tableColumns count="2">` +
			`<tableColumn id="1" name="Nom"/><tableColumn id="2" name="Téléphone"/></tableColumns></table>`,
		"xl/worksheets/sheet2.xml": `<?xml version="1.0"?><x:worksheet xmlns:x="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><x:sheetData>` +
			`<x:row r="1"><x:c r="A1" t="str"><x:f>"Sophie"&amp;" Blanc"</x:f><x:v>Sophie Blanc</x:v></x:c><x:c r="B1"><x:v>42</x:v></x:c></x:row>` +
			`</x:sheetData></x:worksheet>`,
		"xl/comments1.xml": `<?xml version="1.0"?><comments ` + ns + `><authors><author>Claire Roux</author></authors>` +
			`<commentList><comment ref="A2" authorId="0"><text><r><t>Appeler Jean au 06 12 34 56 78</t></r></text></comment></commentList></comments>`,
	}
}

func writeFixture(t *testing.T, parts map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "in.xlsx")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// Ordre fixe : [Content_Types].xml d'abord, comme Excel.
	names := []string{"[Content_Types].xml"}
	for name := range parts {
		if name != "[Content_Types].xml" {
			names = append(names, name)
		}
	}
	for _, name := range names {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, parts[name])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func open(t *testing.T, path string) *Walker {
	t.Helper()
	w, err := NewWalkerFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return w.(*Walker)
}

func texts(t *testing.T, w docprocessor.Walker) []string {
	t.Helper()
	var out []string
	if err := w.Walk(func(s docprocessor.Segment) error {
		out = append(out, s.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func readPart(t *testing.T, path, name string) string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			return string(b)
		}
	}
	t.Fatalf("partie %s absente", name)
	return ""
}

func TestWalkOrder(t *testing.T) {
	w := open(t, writeFixture(t, fixture()))
	got := texts(t, w)
	// En-têtes du tableau (ligne 1 de la feuille 1) sautés, « Jean Dupont »
	// rendu une fois, formule numérique sautée, orpheline à la fin.
	want := []string{"Jean Dupont", "612345678", "Marie Curie", "Rue Victor Hugo", "Sophie Blanc", "42", "Orpheline Leroy"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("segments :\n got %q\nwant %q", got, want)
	}
}

func TestReplaceAndSave(t *testing.T) {
	in := writeFixture(t, fixture())
	w := open(t, in)
	repl := map[string]string{
		"Jean Dupont":     "⟦PER_1⟧",
		"612345678":       "⟦TEL_1⟧",
		"Marie Curie":     "⟦PER_2⟧",
		"Rue Victor Hugo": "⟦ADDR_1⟧",
		"Sophie Blanc":    "⟦PER_3⟧",
		"Orpheline Leroy": "⟦PER_4⟧",
	}
	if err := w.Walk(func(s docprocessor.Segment) error {
		if r, ok := repl[s.Text]; ok {
			s.Replace(r)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Un second parcours voit le texte remplacé, dans le même ordre.
	want := []string{"⟦PER_1⟧", "⟦TEL_1⟧", "⟦PER_2⟧", "⟦ADDR_1⟧", "⟦PER_3⟧", "42", "⟦PER_4⟧"}
	if got := texts(t, w); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("après remplacement :\n got %q\nwant %q", got, want)
	}

	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, open(t, out)); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("relu :\n got %q\nwant %q", got, want)
	}

	sst := readPart(t, out, "xl/sharedStrings.xml")
	for _, leak := range []string{"Dupont", "Curie", "Marie", "まり", "Leroy"} {
		if strings.Contains(sst, leak) {
			t.Errorf("sharedStrings contient encore %q : %s", leak, sst)
		}
	}
	if !strings.Contains(sst, `<r><rPr><b/></rPr><t xml:space="preserve">⟦PER_2⟧</t></r></si>`) {
		t.Errorf("le premier run doit garder sa mise en forme et le texte entier : %s", sst)
	}
	sheet1 := readPart(t, out, "xl/worksheets/sheet1.xml")
	if !strings.Contains(sheet1, `<c r="B2" s="1" t="inlineStr"><is><t xml:space="preserve">⟦TEL_1⟧</t></is></c>`) {
		t.Errorf("le nombre doit devenir une chaîne en ligne : %s", sheet1)
	}
	if !strings.Contains(sheet1, `<f>A1&amp;&#34; Lucie Morel&#34;</f>`) && !strings.Contains(sheet1, `<f>A1&amp;" Lucie Morel"</f>`) {
		t.Errorf("la formule doit rester : %s", sheet1)
	}
	sheet2 := readPart(t, out, "xl/worksheets/sheet2.xml")
	if !strings.Contains(sheet2, `<x:v>⟦PER_3⟧</x:v>`) {
		t.Errorf("le résultat de la formule doit être remplacé, préfixe conservé : %s", sheet2)
	}
	// Les parties non modifiées sont recopiées à l'identique.
	if got := readPart(t, out, "xl/tables/table1.xml"); got != fixture()["xl/tables/table1.xml"] {
		t.Errorf("table1.xml modifié : %s", got)
	}
}

func TestRows(t *testing.T) {
	w := open(t, writeFixture(t, fixture()))
	var got []string
	if err := w.Rows(func(sheet int, cells []string) error {
		got = append(got, strconv.Itoa(sheet)+":"+strings.Join(cells, "|"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"0:Nom|Téléphone",
		"0:Jean Dupont|612345678",
		"0:Marie Curie|3",
		"0:Jean Dupont|Rue Victor Hugo",
		"1:Sophie Blanc|42",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lignes :\n got %q\nwant %q", got, want)
	}
}

func TestRowsGaps(t *testing.T) {
	parts := fixture()
	parts["xl/worksheets/sheet1.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData>` +
		`<row r="1"><c r="C1" t="s"><v>1</v></c><c t="s"><v>0</v></c><c r="A1" t="s"><v>4</v></c></row>` +
		`</sheetData></worksheet>`
	w := open(t, writeFixture(t, parts))
	var got []string
	w.Rows(func(sheet int, cells []string) error {
		if sheet == 0 {
			got = cells
		}
		return nil
	})
	// C1 à l'index 2 ; la cellule sans référence suit ; une référence qui
	// recule est rangée après la précédente.
	want := []string{"", "", "Jean Dupont", "Nom", "Téléphone"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestReadOnlyText(t *testing.T) {
	w := open(t, writeFixture(t, fixture()))
	byLabel := map[string]string{}
	for _, r := range w.ReadOnlyText() {
		byLabel[r.Label] = r.Text
		if strings.Contains(r.Label, "Bernard") {
			t.Errorf("le libellé %q porte du contenu", r.Label)
		}
	}
	checks := map[string]string{
		"noms des feuilles":                     "Dossier Bernard",
		"noms définis":                          "Paul Durand",
		"feuille 1 : en-têtes et pieds de page": "Préparé par Alain Petit",
		"feuille 1 : texte des formules":        "Lucie Morel",
		"feuille 2 : texte des formules":        "Blanc",
		"en-têtes des tableaux":                 "Téléphone",
	}
	for label, want := range checks {
		if !strings.Contains(byLabel[label], want) {
			t.Errorf("%s : %q ne contient pas %q (régions : %v)", label, byLabel[label], want, byLabel)
		}
	}
	if strings.Contains(byLabel["feuille 1 : en-têtes et pieds de page"], "Arial") {
		t.Errorf("les codes de mise en forme doivent être retirés : %q", byLabel["feuille 1 : en-têtes et pieds de page"])
	}
}

func TestSanitize(t *testing.T) {
	in := writeFixture(t, fixture())
	w := open(t, in)
	report, err := w.Sanitize(docprocessor.DefaultSanitizePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if !report.MetadataStripped || report.CommentsFound != 1 {
		t.Errorf("rapport : %+v", report)
	}
	if len(report.Unprocessed) != 1 || !strings.Contains(report.Unprocessed[0], "lien") {
		t.Errorf("le lien mailto doit être signalé : %v", report.Unprocessed)
	}
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if core := readPart(t, out, "docProps/core.xml"); strings.Contains(core, "Martin") {
		t.Errorf("core.xml non purgé : %s", core)
	}
	comments := readPart(t, out, "xl/comments1.xml")
	for _, leak := range []string{"Claire", "Jean", "06 12"} {
		if strings.Contains(comments, leak) {
			t.Errorf("commentaire non vidé (%q) : %s", leak, comments)
		}
	}
	if !strings.Contains(comments, `<comment ref="A2" authorId="0">`) {
		t.Errorf("la structure des commentaires doit rester : %s", comments)
	}
}

func TestEscaping(t *testing.T) {
	parts := fixture()
	parts["xl/sharedStrings.xml"] = `<?xml version="1.0"?><sst ` + ns + `><si><t>Nom</t></si><si><t>A &amp; B &lt;Dupont&gt;</t></si></sst>`
	parts["xl/worksheets/sheet1.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData><row r="5"><c r="A5" t="s"><v>1</v></c></row></sheetData></worksheet>`
	w := open(t, writeFixture(t, parts))
	w.Walk(func(s docprocessor.Segment) error {
		if s.Text == "A & B <Dupont>" {
			s.Replace("A & B <⟦PER_1⟧>\r\n")
		}
		return nil
	})
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, open(t, out)); len(got) == 0 || got[0] != "A & B <⟦PER_1⟧>\r\n" {
		t.Fatalf("relu : %q", got)
	}
}

func TestFormulaLiterals(t *testing.T) {
	got := formulaLiterals(`IF(A1="",""&"Jean ""Jo"" Martin",B2)`)
	want := []string{"", "", `Jean "Jo" Martin`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestNotAWorkbook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.xlsx")
	os.WriteFile(path, []byte("pas un zip"), 0o600)
	if _, err := NewWalkerFromFile(path); err == nil {
		t.Fatal("erreur attendue")
	}
}

// Une chaîne partagée citée par un en-tête de tableau et par une cellule de
// données : la cellule est rendue et remplacée en chaîne en ligne, l'en-tête
// et la chaîne partagée restent.
func TestHeaderSharedString(t *testing.T) {
	parts := fixture()
	// La feuille 2 cite « Nom » (0), en-tête du tableau de la feuille 1.
	parts["xl/worksheets/sheet2.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData>` +
		`<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="s"><v>0</v></c></row></sheetData></worksheet>`
	w := open(t, writeFixture(t, parts))
	var n int
	if err := w.Walk(func(s docprocessor.Segment) error {
		if s.Text == "Nom" {
			n++
			s.Replace("⟦X_1⟧")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("« Nom » rendu %d fois, want 2 (une par cellule de données)", n)
	}
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if sst := readPart(t, out, "xl/sharedStrings.xml"); !strings.Contains(sst, "<si><t>Nom</t></si>") {
		t.Errorf("la chaîne partagée de l'en-tête a changé : %s", sst)
	}
	if sheet2 := readPart(t, out, "xl/worksheets/sheet2.xml"); strings.Count(sheet2, `t="inlineStr"><is><t xml:space="preserve">⟦X_1⟧</t></is>`) != 2 {
		t.Errorf("les cellules de données doivent devenir des chaînes en ligne : %s", sheet2)
	}
}

// Fils de commentaires et personnes (Office 2016+) : vidés sans planter.
func TestSanitizeThreadedComments(t *testing.T) {
	parts := fixture()
	parts["xl/threadedComments/threadedComment1.xml"] = `<?xml version="1.0"?><ThreadedComments xmlns="http://schemas.microsoft.com/office/spreadsheetml/2018/threadedcomments">` +
		`<threadedComment ref="A2" id="{1}" personId="{P1}"><text>Voir avec @Luc Garnier</text>` +
		`<mentions><mention mentionpersonId="{P2}" mentionId="{M}" startIndex="9" length="12"/></mentions></threadedComment></ThreadedComments>`
	parts["xl/persons/person.xml"] = `<?xml version="1.0"?><personList xmlns="http://schemas.microsoft.com/office/spreadsheetml/2018/threadedcomments">` +
		`<person displayName="Claire Roux" id="{P1}" userId="claire.roux@example.org" providerId="AD"/></personList>`
	w := open(t, writeFixture(t, parts))
	report, err := w.Sanitize(docprocessor.DefaultSanitizePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if report.CommentsFound != 2 {
		t.Errorf("commentaires : %d, want 2", report.CommentsFound)
	}
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	threaded := readPart(t, out, "xl/threadedComments/threadedComment1.xml")
	persons := readPart(t, out, "xl/persons/person.xml")
	for _, leak := range []string{"Luc", "Garnier", "mention"} {
		if strings.Contains(threaded, leak) {
			t.Errorf("fil non vidé (%q) : %s", leak, threaded)
		}
	}
	for _, leak := range []string{"Claire", "claire.roux", "AD"} {
		if strings.Contains(persons, leak) {
			t.Errorf("personne non vidée (%q) : %s", leak, persons)
		}
	}
}

// Zones de texte, formes et titres de graphiques sont exposés en lecture seule.
func TestReadOnlyDrawings(t *testing.T) {
	parts := fixture()
	parts["xl/drawings/drawing1.xml"] = `<?xml version="1.0"?><xdr:wsDr xmlns:xdr="http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">` +
		`<xdr:twoCellAnchor><xdr:sp><xdr:txBody><a:p><a:r><a:t>Suivi par Hugo Lambert</a:t></a:r></a:p></xdr:txBody></xdr:sp></xdr:twoCellAnchor></xdr:wsDr>`
	parts["xl/charts/chart1.xml"] = `<?xml version="1.0"?><c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">` +
		`<c:chart><c:title><c:tx><c:rich><a:p><a:r><a:t>Ventes d'Inès Moreau</a:t></a:r></a:p></c:rich></c:tx></c:title></c:chart></c:chartSpace>`
	w := open(t, writeFixture(t, parts))
	var all []string
	for _, r := range w.ReadOnlyText() {
		all = append(all, r.Label+" = "+r.Text)
	}
	got := strings.Join(all, "\n")
	for _, want := range []string{"dessin drawing1.xml (zones de texte et formes) = Suivi par Hugo Lambert", "graphique chart1.xml (titres et étiquettes) = Ventes d'Inès Moreau"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q absent des régions :\n%s", want, got)
		}
	}
}

// Le résultat texte d'une formule garde ses blancs ; l'archive n'a pas de data
// descriptor.
func TestFormulaResultWhitespaceAndZip(t *testing.T) {
	w := open(t, writeFixture(t, fixture()))
	w.Walk(func(s docprocessor.Segment) error {
		if s.Text == "Sophie Blanc" {
			s.Replace("  ⟦PER_1⟧ \r\n")
		}
		return nil
	})
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range texts(t, open(t, out)) {
		found = found || s == "  ⟦PER_1⟧ \r\n"
	}
	if !found {
		t.Errorf("blancs perdus : %q", texts(t, open(t, out)))
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Flags&0x8 != 0 {
			t.Errorf("%s : data descriptor", f.Name)
		}
	}
}

// L'historique d'un classeur partagé est compté par partie, sous
// xl/revisions/ seulement, et signalé.
func TestSanitizeRevisions(t *testing.T) {
	parts := fixture()
	parts["xl/revisions/revisionHeaders.xml"] = `<?xml version="1.0"?><headers ` + ns + ` guid="{1}"><header guid="{2}" userName="Jeanne Martin"/></headers>`
	parts["xl/revisions/revisionLog1.xml"] = `<?xml version="1.0"?><revisions ` + ns + `><rcc rId="1" sId="1"/></revisions>`
	// Hors xl/revisions/, une racine <headers> n'est pas un historique.
	parts["xl/other/headers.xml"] = `<?xml version="1.0"?><headers/>`
	w := open(t, writeFixture(t, parts))
	report, err := w.Sanitize(docprocessor.DefaultSanitizePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if report.RevisionsFound != 2 {
		t.Errorf("RevisionsFound = %d, want 2", report.RevisionsFound)
	}
	found := false
	for _, u := range report.Unprocessed {
		found = found || strings.Contains(u, "révisions")
	}
	if !found {
		t.Errorf("historique non signalé : %v", report.Unprocessed)
	}
}

// Une formule numérique perd son résultat en cache quand le classeur est
// réécrit, et le classeur demande un recalcul : =B2 ne garde pas le
// téléphone remplacé dans B2.
func TestStaleFormulaResults(t *testing.T) {
	parts := fixture()
	parts["xl/worksheets/sheet2.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData>` +
		`<row r="1"><c r="A1"><v>612345678</v></c><c r="B1"><f>A1</f><v>612345678</v></c></row></sheetData></worksheet>`
	w := open(t, writeFixture(t, parts))
	w.Walk(func(s docprocessor.Segment) error {
		if s.Text == "612345678" {
			s.Replace("⟦TEL_1⟧")
		}
		return nil
	})
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"} {
		if got := readPart(t, out, name); strings.Contains(got, "612345678") {
			t.Errorf("%s garde le nombre : %s", name, got)
		}
	}
	if sheet2 := readPart(t, out, "xl/worksheets/sheet2.xml"); !strings.Contains(sheet2, `<c r="B1"><f>A1</f></c>`) {
		t.Errorf("la formule doit rester, sans résultat : %s", sheet2)
	}
	wb := readPart(t, out, "xl/workbook.xml")
	if !strings.Contains(wb, `</definedNames><calcPr fullCalcOnLoad="1"/></workbook>`) {
		t.Errorf("recalcul non demandé, ou calcPr mal placé : %s", wb)
	}
}

// Un classeur que rien n'a réécrit est recopié tel quel.
func TestUnmodifiedKeepsResults(t *testing.T) {
	in := writeFixture(t, fixture())
	w := open(t, in)
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if got := readPart(t, out, "xl/workbook.xml"); got != fixture()["xl/workbook.xml"] {
		t.Errorf("workbook.xml modifié : %s", got)
	}
}

// Une feuille dont la relation manque fait échouer l'ouverture.
func TestMissingSheetRelation(t *testing.T) {
	parts := fixture()
	parts["xl/workbook.xml"] = strings.Replace(parts["xl/workbook.xml"], `r:id="rId2"`, `r:id="rId9"`, 1)
	if _, err := NewWalkerFromFile(writeFixture(t, parts)); err == nil {
		t.Fatal("erreur attendue")
	}
}

// Le texte affiché et l'info-bulle des liens sont exposés en lecture seule.
func TestReadOnlyHyperlinks(t *testing.T) {
	parts := fixture()
	parts["xl/worksheets/sheet2.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData/>` +
		`<hyperlinks><hyperlink ref="A1" r:id="rId1" display="Écrire à Léa Girard" tooltip="lea.girard@example.org"/></hyperlinks></worksheet>`
	w := open(t, writeFixture(t, parts))
	var got string
	for _, r := range w.ReadOnlyText() {
		if r.Label == "feuille 2 : liens hypertexte" {
			got = r.Text
		}
	}
	if !strings.Contains(got, "Léa Girard") || !strings.Contains(got, "lea.girard@example.org") {
		t.Errorf("liens : %q", got)
	}
}

// Formules matricielle et partagée, résultat booléen : les résultats en
// cache sont retirés, et le type d'une valeur retirée avec elle.
func TestStaleArrayAndSharedResults(t *testing.T) {
	parts := fixture()
	parts["xl/worksheets/sheet2.xml"] = `<?xml version="1.0"?><worksheet ` + ns + `><sheetData>` +
		`<row r="1"><c r="A1"><v>612345678</v></c>` +
		`<c r="B1"><f t="array" ref="B1:C1">A1:A1*1</f><v>612345678</v></c><c r="C1"><v>698765432</v></c></row>` +
		`<row r="2"><c r="B2"><f t="shared" ref="B2:B3" si="0">A1</f><v>612345678</v></c></row>` +
		`<row r="3"><c r="B3"><f t="shared" si="0"/><v>698765432</v></c><c r="C3" t="b"><f>A1=0</f><v>0</v></c><c r="D3"><v>777</v></c></row>` +
		`<row r="4"><c r="E4"><f t="dataTable" ref="E4:F4" dt2D="0" dtr="0" r1="A1"/><v>612345678</v></c><c r="F4"><v>698765432</v></c></row>` +
		`</sheetData></worksheet>`
	w := open(t, writeFixture(t, parts))
	w.Walk(func(s docprocessor.Segment) error {
		if s.Text == "612345678" {
			s.Replace("⟦TEL_1⟧")
		}
		return nil
	})
	out := filepath.Join(t.TempDir(), "out.xlsx")
	if err := w.SaveTo(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	sheet := readPart(t, out, "xl/worksheets/sheet2.xml")
	for _, leak := range []string{"612345678", "698765432", `t="b"`} {
		if strings.Contains(sheet, leak) {
			t.Errorf("%q reste : %s", leak, sheet)
		}
	}
	// Une constante hors formule reste.
	if !strings.Contains(sheet, `<c r="D3"><v>777</v></c>`) {
		t.Errorf("constante retirée : %s", sheet)
	}
}
