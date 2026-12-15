package converters

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gocv.io/x/gocv"
)

const (
	svgNS   = "http://www.w3.org/2000/svg"
	xlinkNS = "http://www.w3.org/1999/xlink"
	xmlNS   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNS = "http://www.w3.org/2000/xmlns/"
)

var (
	cssCommentRegex = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssBlockRegex   = regexp.MustCompile(`([^{]+)\{([^}]+)\}`)
	cssClassRegex   = regexp.MustCompile(`\.([a-zA-Z0-9_\-]+)`)
	whitespaceRegex = regexp.MustCompile(`\s+`)
	entityDeclRegex = regexp.MustCompile(`<!ENTITY\s+([^\s%][^\s]*)\s+(?:"([^"]*)"|'([^']*)')\s*>`)
)

// ---------------------------------------------------------------------------
// Minimal DOM that behaves like the org.w3c.dom calls the Kotlin version uses.
// Prefixes are kept as written so the output keeps its namespaces intact
// (encoding/xml's encoder rewrites them and can emit duplicate xmlns attributes).
// ---------------------------------------------------------------------------

type nodeKind int

const (
	documentNode nodeKind = iota
	elementNode
	textNode
	commentNode
	procInstNode
)

type svgAttr struct {
	Prefix string
	Local  string
	NS     string // resolved namespace URI ("" for unprefixed attributes)
	Value  string
}

func (a svgAttr) qname() string {
	if a.Prefix == "" {
		return a.Local
	}
	return a.Prefix + ":" + a.Local
}

type svgNode struct {
	Kind     nodeKind
	Prefix   string
	Local    string
	NS       string // resolved namespace URI of the element
	Attrs    []svgAttr
	Children []*svgNode
	Parent   *svgNode
	Text     string // text, comment body, or processing-instruction body
	Target   string // processing-instruction target
}

func newElement(ns, local string) *svgNode {
	return &svgNode{Kind: elementNode, Local: local, NS: ns}
}

func splitQName(q string) (prefix, local string) {
	if i := strings.IndexByte(q, ':'); i >= 0 {
		return q[:i], q[i+1:]
	}
	return "", q
}

// getAttribute is Element.getAttribute(qualifiedName): "" when missing.
func (n *svgNode) getAttribute(qname string) string {
	for _, a := range n.Attrs {
		if a.qname() == qname {
			return a.Value
		}
	}
	return ""
}

// hasAttribute is Element.hasAttribute(qualifiedName).
func (n *svgNode) hasAttribute(qname string) bool {
	for _, a := range n.Attrs {
		if a.qname() == qname {
			return true
		}
	}
	return false
}

// getAttributeNS is Element.getAttributeNS(ns, localName): "" when missing.
func (n *svgNode) getAttributeNS(ns, local string) string {
	for _, a := range n.Attrs {
		if a.NS == ns && a.Local == local {
			return a.Value
		}
	}
	return ""
}

// setAttribute is Element.setAttribute(qualifiedName, value).
func (n *svgNode) setAttribute(qname, value string) {
	for i := range n.Attrs {
		if n.Attrs[i].qname() == qname {
			n.Attrs[i].Value = value
			return
		}
	}
	prefix, local := splitQName(qname)
	a := svgAttr{Prefix: prefix, Local: local, Value: value}
	if qname == "xmlns" || prefix == "xmlns" {
		a.NS = xmlnsNS
	}
	n.Attrs = append(n.Attrs, a)
}

// removeAttribute is Element.removeAttribute(qualifiedName).
func (n *svgNode) removeAttribute(qname string) {
	filtered := n.Attrs[:0]
	for _, a := range n.Attrs {
		if a.qname() != qname {
			filtered = append(filtered, a)
		}
	}
	n.Attrs = filtered
}

func (n *svgNode) appendChild(ch *svgNode) {
	ch.Parent = n
	n.Children = append(n.Children, ch)
}

func (n *svgNode) insertFirst(ch *svgNode) {
	ch.Parent = n
	n.Children = append([]*svgNode{ch}, n.Children...)
}

func (n *svgNode) replaceChild(newChild, oldChild *svgNode) {
	for i, ch := range n.Children {
		if ch == oldChild {
			n.Children[i] = newChild
			newChild.Parent = n
			oldChild.Parent = nil
			return
		}
	}
}

// clone is Node.cloneNode(true). The clone has no parent until it is inserted.
func (n *svgNode) clone() *svgNode {
	cp := &svgNode{
		Kind:   n.Kind,
		Prefix: n.Prefix,
		Local:  n.Local,
		NS:     n.NS,
		Attrs:  append([]svgAttr(nil), n.Attrs...),
		Text:   n.Text,
		Target: n.Target,
	}
	for _, ch := range n.Children {
		c := ch.clone()
		c.Parent = cp
		cp.Children = append(cp.Children, c)
	}
	return cp
}

func (n *svgNode) textContent() string {
	var b strings.Builder
	var walk func(cur *svgNode)
	walk = func(cur *svgNode) {
		if cur.Kind == textNode {
			b.WriteString(cur.Text)
		}
		for _, ch := range cur.Children {
			walk(ch)
		}
	}
	walk(n)
	return b.String()
}

// descendants returns all descendant elements in document order, excluding n
// itself, like getElementsByTagName("*").
func (n *svgNode) descendants() []*svgNode {
	var out []*svgNode
	var walk func(cur *svgNode)
	walk = func(cur *svgNode) {
		for _, ch := range cur.Children {
			if ch.Kind == elementNode {
				out = append(out, ch)
				walk(ch)
			}
		}
	}
	walk(n)
	return out
}

// elementsByTagName is getElementsByTagName(qualifiedName).
func (n *svgNode) elementsByTagName(qname string) []*svgNode {
	var out []*svgNode
	for _, el := range n.descendants() {
		q := el.Local
		if el.Prefix != "" {
			q = el.Prefix + ":" + el.Local
		}
		if q == qname {
			out = append(out, el)
		}
	}
	return out
}

// elementsByTagNameNS is getElementsByTagNameNS(ns, localName).
func (n *svgNode) elementsByTagNameNS(ns, local string) []*svgNode {
	var out []*svgNode
	for _, el := range n.descendants() {
		if el.NS == ns && el.Local == local {
			out = append(out, el)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Parsing and serialization
// ---------------------------------------------------------------------------

func parseSVGTree(data []byte) (doc, root *svgNode, err error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Entity = map[string]string{} // filled from the DOCTYPE internal subset; external DTDs are never loaded

	doc = &svgNode{Kind: documentNode}
	cur := doc
	scopes := []map[string]string{{"xml": xmlNS}}
	lookup := func(prefix string) string {
		for i := len(scopes) - 1; i >= 0; i-- {
			if uri, ok := scopes[i][prefix]; ok {
				return uri
			}
		}
		return ""
	}

	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("parse svg xml: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			scope := map[string]string{}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					scope[""] = a.Value
				case a.Name.Space == "xmlns":
					scope[a.Name.Local] = a.Value
				}
			}
			scopes = append(scopes, scope)

			n := &svgNode{Kind: elementNode, Prefix: t.Name.Space, Local: t.Name.Local}
			n.NS = lookup(n.Prefix)
			for _, a := range t.Attr {
				attr := svgAttr{Prefix: a.Name.Space, Local: a.Name.Local, Value: a.Value}
				switch {
				case attr.Prefix == "" && attr.Local == "xmlns", attr.Prefix == "xmlns":
					attr.NS = xmlnsNS
				case attr.Prefix != "":
					attr.NS = lookup(attr.Prefix)
				}
				n.Attrs = append(n.Attrs, attr)
			}
			if cur == doc && root != nil {
				return nil, nil, fmt.Errorf("parse svg xml: more than one root element")
			}
			cur.appendChild(n)
			if cur == doc {
				root = n
			}
			cur = n

		case xml.EndElement:
			if cur == doc || t.Name.Space != cur.Prefix || t.Name.Local != cur.Local {
				return nil, nil, fmt.Errorf("parse svg xml: unexpected end element </%s>", t.Name.Local)
			}
			cur = cur.Parent
			scopes = scopes[:len(scopes)-1]

		case xml.CharData:
			if cur == doc {
				continue // whitespace outside the root element
			}
			s := string(t)
			if k := len(cur.Children); k > 0 && cur.Children[k-1].Kind == textNode {
				cur.Children[k-1].Text += s
			} else {
				cur.appendChild(&svgNode{Kind: textNode, Text: s})
			}

		case xml.Comment:
			cur.appendChild(&svgNode{Kind: commentNode, Text: string(t)})

		case xml.ProcInst:
			if t.Target == "xml" {
				continue
			}
			cur.appendChild(&svgNode{Kind: procInstNode, Target: t.Target, Text: string(t.Inst)})

		case xml.Directive:
			for _, m := range entityDeclRegex.FindAllStringSubmatch(string(t), -1) {
				if m[2] != "" || m[3] == "" {
					dec.Entity[m[1]] = m[2]
				} else {
					dec.Entity[m[1]] = m[3]
				}
			}
		}
	}

	if cur != doc {
		return nil, nil, fmt.Errorf("parse svg xml: unclosed element <%s>", cur.Local)
	}
	if root == nil {
		return nil, nil, fmt.Errorf("empty svg document")
	}
	return doc, root, nil
}

var (
	textEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;",
		"\t", "&#9;", "\n", "&#10;", "\r", "&#13;")
)

func serializeSVGTree(doc *svgNode) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="no"?>` + "\n")

	var write func(n *svgNode, defaultNS string)
	write = func(n *svgNode, defaultNS string) {
		switch n.Kind {
		case textNode:
			b.WriteString(textEscaper.Replace(n.Text))
		case commentNode:
			b.WriteString("<!--" + n.Text + "-->")
		case procInstNode:
			b.WriteString("<?" + n.Target)
			if n.Text != "" {
				b.WriteString(" " + n.Text)
			}
			b.WriteString("?>")
		case elementNode:
			name := n.Local
			if n.Prefix != "" {
				name = n.Prefix + ":" + n.Local
			}
			b.WriteString("<" + name)

			declared := false
			for _, a := range n.Attrs {
				if a.Prefix == "" && a.Local == "xmlns" {
					declared = true
					defaultNS = a.Value
				}
			}
			// Namespace fixup for elements created here (clipPath, path, defs).
			if n.Prefix == "" && !declared && n.NS != defaultNS {
				b.WriteString(` xmlns="` + attrEscaper.Replace(n.NS) + `"`)
				defaultNS = n.NS
			}
			for _, a := range n.Attrs {
				b.WriteString(" " + a.qname() + `="` + attrEscaper.Replace(a.Value) + `"`)
			}

			if len(n.Children) == 0 {
				b.WriteString("/>")
				return
			}
			b.WriteString(">")
			for _, ch := range n.Children {
				write(ch, defaultNS)
			}
			b.WriteString("</" + name + ">")
		}
	}

	for i, ch := range doc.Children {
		if i > 0 {
			b.WriteString("\n")
		}
		write(ch, "")
	}
	return b.Bytes()
}

func randomShortID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func formatCoord(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// traceMaskImage decodes a base64 <image> inside a mask and returns its outer
// contours as path commands, offset by the image's x/y.
func traceMaskImage(imgElem *svgNode) []string {
	href := imgElem.getAttributeNS(xlinkNS, "href")
	if href == "" {
		href = imgElem.getAttribute("href")
	}
	idx := strings.Index(href, "base64,")
	if idx == -1 {
		return nil
	}

	b64Str := whitespaceRegex.ReplaceAllString(href[idx+len("base64,"):], "")
	decodedBytes, err := base64.StdEncoding.DecodeString(b64Str)
	if err != nil || len(decodedBytes) == 0 {
		return nil
	}

	img, err := gocv.IMDecode(decodedBytes, gocv.IMReadUnchanged)
	if err != nil {
		return nil
	}
	defer img.Close()
	if img.Empty() {
		return nil
	}

	// Extract ONLY the alpha channel if 4 channels exist.
	maskBits := gocv.NewMat()
	defer maskBits.Close()
	switch img.Channels() {
	case 4:
		channels := gocv.Split(img)
		channels[3].CopyTo(&maskBits)
		for i := range channels {
			channels[i].Close()
		}
	case 1:
		img.CopyTo(&maskBits) // already grayscale; BGR->GRAY would fail on it
	default:
		gocv.CvtColor(img, &maskBits, gocv.ColorBGRToGray)
	}

	thresh := gocv.NewMat()
	defer thresh.Close()
	gocv.Threshold(maskBits, &thresh, 127.0, 255.0, gocv.ThresholdBinary)

	contours := gocv.FindContours(thresh, gocv.RetrievalExternal, gocv.ChainApproxSimple)
	defer contours.Close()

	imgX, err := strconv.ParseFloat(imgElem.getAttribute("x"), 64)
	if err != nil {
		imgX = 0
	}
	imgY, err := strconv.ParseFloat(imgElem.getAttribute("y"), 64)
	if err != nil {
		imgY = 0
	}

	var parts []string
	for i := 0; i < contours.Size(); i++ {
		cnt := contours.At(i)
		if gocv.ContourArea(cnt) < 10 {
			continue
		}
		nPts := cnt.Size()
		if nPts == 0 {
			continue
		}
		p0 := cnt.At(0)
		parts = append(parts, "M "+formatCoord(float64(p0.X)+imgX)+" "+formatCoord(float64(p0.Y)+imgY))
		for k := 1; k < nPts; k++ {
			pk := cnt.At(k)
			parts = append(parts, "L "+formatCoord(float64(pk.X)+imgX)+" "+formatCoord(float64(pk.Y)+imgY))
		}
		parts = append(parts, "Z")
	}
	return parts
}

// ProcessSvg converts image-based SVG masks into vector clipPaths, expands <use>
// elements, and cleans up temporary mask/image definitions in <defs>.
func ProcessSvg(inputBytes []byte) ([]byte, error) {
	doc, root, err := parseSVGTree(inputBytes)
	if err != nil {
		return nil, err
	}

	// --- 0. Parse CSS <style> blocks ---
	cssMap := make(map[string]string)
	for _, styleNode := range doc.elementsByTagName("style") {
		cleanContent := cssCommentRegex.ReplaceAllString(styleNode.textContent(), "")
		for _, match := range cssBlockRegex.FindAllStringSubmatch(cleanContent, -1) {
			selectors, rules := match[1], match[2]
			for _, clsMatch := range cssClassRegex.FindAllStringSubmatch(selectors, -1) {
				cssMap[clsMatch[1]] = rules
			}
		}
	}
	_ = cssMap // built but unused, as in the Kotlin version

	// --- 1. Map every Mask ID to its calculated path data ---
	maskDefinitions := make(map[string]string)
	for _, maskElem := range doc.elementsByTagNameNS(svgNS, "mask") {
		maskID := maskElem.getAttribute("id")
		var pathParts []string
		for _, imgElem := range maskElem.elementsByTagNameNS(svgNS, "image") {
			pathParts = append(pathParts, traceMaskImage(imgElem)...)
		}
		if len(pathParts) > 0 {
			maskDefinitions["url(#"+maskID+")"] = strings.Join(pathParts, " ")
		}
	}

	// --- 2. Convert masks into clipPaths instead of destructive replacement ---
	var nodesToProcessMasks []*svgNode
	for _, node := range root.descendants() {
		if node.hasAttribute("mask") {
			if _, ok := maskDefinitions[node.getAttribute("mask")]; ok {
				nodesToProcessMasks = append(nodesToProcessMasks, node)
			}
		}
	}

	var defsElement *svgNode
	if defs := root.elementsByTagNameNS(svgNS, "defs"); len(defs) > 0 {
		defsElement = defs[0]
	} else {
		defsElement = newElement(svgNS, "defs")
		root.insertFirst(defsElement)
	}

	for _, child := range nodesToProcessMasks {
		pathD, ok := maskDefinitions[child.getAttribute("mask")]
		if !ok {
			continue
		}
		child.removeAttribute("mask")

		uniqueClipID := "vector-clip-" + randomShortID()

		clipPathNode := newElement(svgNS, "clipPath")
		clipPathNode.setAttribute("id", uniqueClipID)

		pathNode := newElement(svgNS, "path")
		pathNode.setAttribute("d", pathD)
		pathNode.setAttribute("fill-rule", "evenodd")

		clipPathNode.appendChild(pathNode)
		defsElement.appendChild(clipPathNode)

		child.setAttribute("clip-path", "url(#"+uniqueClipID+")")
	}

	// --- 3. Replace <use> tags with actual elements ---
	defsMap := make(map[string]*svgNode)
	for _, el := range root.descendants() {
		if id := el.getAttribute("id"); id != "" {
			defsMap["#"+id] = el
		}
	}

	for _, useElem := range root.elementsByTagNameNS(svgNS, "use") {
		href := useElem.getAttributeNS(xlinkNS, "href")
		if href == "" {
			href = useElem.getAttribute("href")
		}

		targetNode, ok := defsMap[href]
		if !ok || useElem.Parent == nil {
			continue
		}
		referencedNode := targetNode.clone()

		ux := useElem.getAttribute("x")
		if ux == "" {
			ux = "0"
		}
		uy := useElem.getAttribute("y")
		if uy == "" {
			uy = "0"
		}
		if ux != "0" || uy != "0" {
			existTr := referencedNode.getAttribute("transform")
			referencedNode.setAttribute("transform", strings.TrimSpace(fmt.Sprintf("translate(%s, %s) %s", ux, uy, existTr)))
		}

		for _, attr := range useElem.Attrs {
			switch name := attr.qname(); name {
			case "href", "xlink:href", "x", "y", "id":
				continue
			default:
				referencedNode.setAttribute(name, attr.Value)
			}
		}

		useElem.Parent.replaceChild(referencedNode, useElem)
	}

	// --- 4. Cleanup defs ---
	for _, defs := range root.elementsByTagNameNS(svgNS, "defs") {
		filtered := defs.Children[:0]
		for _, ch := range defs.Children {
			if ch.Kind == elementNode && ch.NS == svgNS && (ch.Local == "image" || ch.Local == "mask") {
				continue
			}
			filtered = append(filtered, ch)
		}
		defs.Children = filtered
	}

	for _, cp := range root.elementsByTagNameNS(svgNS, "clipPath") {
		cp.removeAttribute("clipPathUnits")
	}

	// --- 5. Finalize ---
	return serializeSVGTree(doc), nil
}
