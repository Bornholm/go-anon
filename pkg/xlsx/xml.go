package xlsx

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

// Les parties d'un classeur sont tenues en arbres XML génériques, comme le
// content.xml d'un ODT : tout ce que le walker ne réécrit pas est resérialisé
// tel quel, préfixes, attributs et instructions de traitement compris.

type nodeKind int

const (
	kindElement nodeKind = iota
	kindText
	kindProcInst
	kindComment
	kindDirective
)

// node est un nœud de l'arbre. Pour un élément, name porte le nom avec son
// préfixe (« x:c ») ; pour un texte, un commentaire ou une instruction, text
// porte le contenu.
type node struct {
	kind     nodeKind
	name     string
	attrs    []xml.Attr
	children []*node
	text     string
}

const rootName = "__root__"

func parseXML(data []byte) (*node, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	root := &node{kind: kindElement, name: rootName}
	if err := parseChildren(dec, root); err != nil && err != io.EOF {
		return nil, err
	}
	return root, nil
}

func parseChildren(dec *xml.Decoder, parent *node) error {
	for {
		tok, err := dec.RawToken()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			child := &node{kind: kindElement, name: rawName(t.Name), attrs: append([]xml.Attr(nil), t.Attr...)}
			if err := parseChildren(dec, child); err != nil && err != io.EOF {
				return err
			}
			parent.children = append(parent.children, child)
		case xml.EndElement:
			return nil
		case xml.CharData:
			if len(t) > 0 {
				parent.children = append(parent.children, &node{kind: kindText, text: string(t)})
			}
		case xml.ProcInst:
			parent.children = append(parent.children, &node{kind: kindProcInst, name: t.Target, text: string(t.Inst)})
		case xml.Comment:
			parent.children = append(parent.children, &node{kind: kindComment, text: string(t)})
		case xml.Directive:
			parent.children = append(parent.children, &node{kind: kindDirective, text: string(t)})
		}
	}
}

// rawName reconstruit le nom qualifié : RawToken met le préfixe dans Space.
func rawName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

func serialize(n *node) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeNode(&buf, n); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeNode(w *bytes.Buffer, n *node) error {
	switch n.kind {
	case kindProcInst:
		if n.text != "" {
			fmt.Fprintf(w, "<?%s %s?>", n.name, n.text)
		} else {
			fmt.Fprintf(w, "<?%s?>", n.name)
		}
	case kindComment:
		fmt.Fprintf(w, "<!--%s-->", n.text)
	case kindDirective:
		fmt.Fprintf(w, "<!%s>", n.text)
	case kindText:
		escape(w, n.text, false)
	case kindElement:
		if n.name == rootName {
			for _, c := range n.children {
				if err := writeNode(w, c); err != nil {
					return err
				}
			}
			return nil
		}
		w.WriteByte('<')
		w.WriteString(n.name)
		for _, a := range n.attrs {
			w.WriteByte(' ')
			w.WriteString(rawName(a.Name))
			w.WriteString(`="`)
			escape(w, a.Value, true)
			w.WriteByte('"')
		}
		if len(n.children) == 0 {
			w.WriteString("/>")
			return nil
		}
		w.WriteByte('>')
		for _, c := range n.children {
			if err := writeNode(w, c); err != nil {
				return err
			}
		}
		w.WriteString("</")
		w.WriteString(n.name)
		w.WriteByte('>')
	}
	return nil
}

// escape échappe &, < et > ; dans un attribut, aussi les guillemets et les
// blancs que l'analyseur normaliserait sinon en espaces. Dans un texte, les
// sauts de ligne restent littéraux.
func escape(w *bytes.Buffer, s string, attr bool) {
	for _, r := range s {
		switch {
		case r == '&':
			w.WriteString("&amp;")
		case r == '<':
			w.WriteString("&lt;")
		case r == '>':
			w.WriteString("&gt;")
		case attr && r == '"':
			w.WriteString("&quot;")
		case attr && r == '\n':
			w.WriteString("&#xA;")
		case attr && r == '\r':
			w.WriteString("&#xD;")
		case attr && r == '\t':
			w.WriteString("&#x9;")
		case !attr && r == '\r':
			// Un \r littéral serait normalisé en \n à la relecture.
			w.WriteString("&#xD;")
		default:
			w.WriteRune(r)
		}
	}
}

// localName retourne le nom sans préfixe (« x:c » → « c »).
func localName(name string) string {
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// prefix retourne le préfixe d'un nom, deux-points compris (« x:c » → « x: »).
func prefix(name string) string {
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		return name[:i+1]
	}
	return ""
}

func (n *node) is(local string) bool {
	return n.kind == kindElement && localName(n.name) == local
}

// child retourne le premier enfant élément de nom local donné.
func (n *node) child(local string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.is(local) {
			return c
		}
	}
	return nil
}

// elements retourne les enfants éléments de nom local donné.
func (n *node) elements(local string) []*node {
	if n == nil {
		return nil
	}
	var out []*node
	for _, c := range n.children {
		if c.is(local) {
			out = append(out, c)
		}
	}
	return out
}

// root retourne l'élément racine d'un document.
func (n *node) root() *node {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.kind == kindElement {
			return c
		}
	}
	return nil
}

// attr retourne la valeur d'un attribut, cherché par nom local : les
// identifiants de relation sont préfixés (r:id) selon le producteur.
func (n *node) attr(local string) string {
	for _, a := range n.attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// setAttr fixe un attribut (nom qualifié complet), l'ajoutant s'il manque.
func (n *node) setAttr(space, local, value string) {
	for i, a := range n.attrs {
		if a.Name.Space == space && a.Name.Local == local {
			n.attrs[i].Value = value
			return
		}
	}
	n.attrs = append(n.attrs, xml.Attr{Name: xml.Name{Space: space, Local: local}, Value: value})
}

func (n *node) removeAttr(local string) {
	kept := n.attrs[:0]
	for _, a := range n.attrs {
		if a.Name.Local != local {
			kept = append(kept, a)
		}
	}
	n.attrs = kept
}

// textContent concatène le texte de l'élément et de ses descendants.
func (n *node) textContent() string {
	var b strings.Builder
	var walk func(*node)
	walk = func(m *node) {
		if m.kind == kindText {
			b.WriteString(m.text)
			return
		}
		for _, c := range m.children {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// setText remplace le contenu d'un élément <t> par text. xml:space="preserve"
// garde les blancs de bord, qu'Excel retirerait sinon.
func (n *node) setText(text string) {
	n.children = nil
	if text != "" {
		n.children = []*node{{kind: kindText, text: text}}
	}
	n.setAttr("xml", "space", "preserve")
}

// findAll parcourt l'arbre et retourne les éléments de nom local donné.
func (n *node) findAll(local string) []*node {
	if n == nil {
		return nil
	}
	var out []*node
	var walk func(*node)
	walk = func(m *node) {
		if m.kind != kindElement {
			return
		}
		if m.is(local) {
			out = append(out, m)
		}
		for _, c := range m.children {
			walk(c)
		}
	}
	walk(n)
	return out
}

// rootLocalName lit le nom local du premier élément d'un document XML sans le
// charger : il suffit à reconnaître le rôle d'une partie.
func rootLocalName(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.RawToken()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name.Local
		}
	}
}
