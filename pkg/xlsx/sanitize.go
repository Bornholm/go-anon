package xlsx

import (
	"fmt"
	"strings"

	"github.com/bornholm/go-anon/pkg/docprocessor"
)

// Surfaces cachées d'un XLSX :
//   - docProps/core.xml, app.xml, custom.xml : auteur, dernier modificateur,
//     société, responsable, propriétés personnalisées → purgées ;
//   - commentaires (notes xl/comments*.xml, fils xl/threadedComments/) et
//     auteurs (xl/persons/) → vidés de leur texte et de leurs noms. Les parties
//     restent, avec leurs relations : les retirer obligerait à réécrire le
//     dessin VML des notes et les relations de chaque feuille ;
//   - historique d'un classeur partagé (xl/revisions/) → signalé : il archive
//     les valeurs remplacées ;
//   - liens hypertexte vers une adresse électronique ou un téléphone → signalés.

const emptyCore = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<cp:coreProperties ` +
	`xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" ` +
	`xmlns:dc="http://purl.org/dc/elements/1.1/" ` +
	`xmlns:dcterms="http://purl.org/dc/terms/" ` +
	`xmlns:dcmitype="http://purl.org/dc/dcmitype/" ` +
	`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"></cp:coreProperties>`

const emptyApp = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Properties ` +
	`xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" ` +
	`xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes"></Properties>`

const emptyCustom = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Properties ` +
	`xmlns="http://schemas.openxmlformats.org/officeDocument/2006/custom-properties" ` +
	`xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes"></Properties>`

// Sanitize purge les surfaces non textuelles du classeur selon policy.
func (w *Walker) Sanitize(policy docprocessor.SanitizePolicy) (docprocessor.SanitizeReport, error) {
	var report docprocessor.SanitizeReport

	if policy.StripMetadata {
		for name, empty := range map[string]string{
			"docProps/core.xml":   emptyCore,
			"docProps/app.xml":    emptyApp,
			"docProps/custom.xml": emptyCustom,
		} {
			if p, ok := w.byName[name]; ok {
				p.data, p.tree, p.dirty = []byte(empty), nil, false
			}
		}
		report.MetadataStripped = true
	}

	var comments, revisions, links int
	var commentParts []*part
	for _, p := range w.parts {
		if strings.HasSuffix(p.name, ".rels") {
			links += w.dataLinks(p)
			continue
		}
		if !strings.HasSuffix(p.name, ".xml") {
			continue
		}
		switch rootLocalName(p.data) {
		case "comments":
			t, err := w.tree(p.name)
			if err != nil {
				return report, err
			}
			comments += len(t.findAll("comment"))
			commentParts = append(commentParts, p)
		case "ThreadedComments":
			t, err := w.tree(p.name)
			if err != nil {
				return report, err
			}
			comments += len(t.findAll("threadedComment"))
			commentParts = append(commentParts, p)
		case "personList":
			if _, err := w.tree(p.name); err != nil {
				return report, err
			}
			commentParts = append(commentParts, p)
		case "revisions", "headers":
			// Journal (xl/revisions/revisionLog*.xml) ou en-têtes
			// (xl/revisions/revisionHeaders.xml) d'un classeur partagé : une
			// unité par partie, pas par révision.
			if strings.HasPrefix(p.name, "xl/revisions/") {
				revisions++
			}
		}
	}

	report.CommentsFound = comments
	if len(commentParts) > 0 {
		if policy.ProcessComments {
			// L'anonymisation ciblée des commentaires XLSX n'est pas gérée.
			if comments > 0 {
				report.Unprocessed = append(report.Unprocessed, "commentaires (anonymisation non gérée)")
			}
		} else {
			for _, p := range commentParts {
				blankComments(p)
			}
		}
	}

	report.RevisionsFound = revisions
	if revisions > 0 {
		report.Unprocessed = append(report.Unprocessed, "historique des révisions XLSX (classeur partagé)")
	}
	if links > 0 {
		report.Unprocessed = append(report.Unprocessed, fmt.Sprintf(
			"%d lien(s) hypertexte vers une adresse électronique ou un téléphone", links))
	}
	return report, nil
}

// blankComments vide une partie de commentaires de son texte et de ses noms.
func blankComments(p *part) {
	t := p.tree
	for _, a := range t.findAll("author") {
		a.children = nil
	}
	for _, tx := range t.findAll("t") {
		tx.setText("")
	}
	// Fils de discussion : le texte est dans <text>, les mentions dans
	// <mention>, les auteurs dans <person>.
	for _, tx := range t.findAll("text") {
		if len(tx.findAll("t")) == 0 {
			tx.children = nil
		}
	}
	removeAll(t, "mentions")
	for _, person := range t.findAll("person") {
		for i, a := range person.attrs {
			switch a.Name.Local {
			case "displayName", "userId", "providerId":
				person.attrs[i].Value = ""
			}
		}
	}
	p.dirty = true
}

// removeAll retire de l'arbre les éléments de nom local donné. Une mention
// désigne une personne et une position dans un texte désormais vide.
func removeAll(n *node, local string) {
	if n == nil {
		return
	}
	kept := n.children[:0]
	for _, c := range n.children {
		if c.is(local) {
			continue
		}
		removeAll(c, local)
		kept = append(kept, c)
	}
	n.children = kept
}

// dataLinks compte les liens hypertexte externes porteurs d'une donnée
// personnelle évidente : adresse électronique, téléphone.
func (w *Walker) dataLinks(p *part) int {
	if rootLocalName(p.data) != "Relationships" {
		return 0
	}
	rels, err := w.rels(p.name)
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range rels {
		if !strings.HasSuffix(r.typ, "/hyperlink") {
			continue
		}
		target := strings.ToLower(r.target)
		if strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "tel:") || strings.Contains(target, "@") {
			n++
		}
	}
	return n
}
