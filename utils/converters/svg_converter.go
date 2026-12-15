package converters

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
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

// Mask conversion settings. A clipPath can only show or hide, so a soft mask
// (partial transparency) is reproduced by stacking maskLevels copies of the
// masked content, each clipped to "mask >= level" and drawn at a partial
// opacity. More levels = smoother gradients and a larger file.
const (
	maskLevels      = 16  // number of stacked clipPath layers per mask
	maskTolerancePx = 0.5 // max outline error per layer, in mask-image pixels
	maskMinAreaPx   = 1.0 // keep islands down to 1 px² (texture detail)
)

// maskSource is one decoded <image> inside a <mask>.
type maskSource struct {
	cov  []byte // 8-bit coverage (alpha), row-major
	w, h int
	m    Affine
}

// maskLayers is the vector form of one mask: layer k is clipped to d[k] and
// drawn with opacity[k]. Layers are nested (each lies inside the previous).
type maskLayers struct {
	d       []string
	opacity []float64
	clipIDs []string // created lazily, shared by every element using the mask
}

// decodeMaskImage reads a base64 <image> into 8-bit coverage.
func decodeMaskImage(imgElem *svgNode) *maskSource {
	href := imgElem.getAttributeNS(xlinkNS, "href")
	if href == "" {
		href = imgElem.getAttribute("href")
	}
	idx := strings.Index(href, "base64,")
	if idx == -1 {
		return nil
	}
	data, err := base64.StdEncoding.DecodeString(whitespaceRegex.ReplaceAllString(href[idx+len("base64,"):], ""))
	if err != nil || len(data) == 0 {
		return nil
	}
	img, err := gocv.IMDecode(data, gocv.IMReadUnchanged)
	if err != nil {
		return nil
	}
	defer img.Close()
	if img.Empty() {
		return nil
	}
	mask := maskChannel(img)
	defer mask.Close()
	w, h := mask.Cols(), mask.Rows()
	cov := append([]byte(nil), mask.ToBytes()...)
	return &maskSource{cov: cov, w: w, h: h, m: imageAffine(imgElem, w, h)}
}

// quantizeLevels picks n opacity levels (plus the implicit level 0) that
// minimize the squared error over the histogram (Lloyd–Max).
func quantizeLevels(hist [256]float64, n int) []float64 {
	hi := 0
	for v := 255; v > 0; v-- {
		if hist[v] > 0 {
			hi = v
			break
		}
	}
	if hi == 0 {
		return nil
	}
	lv := make([]float64, n+1) // lv[0] = 0 is fixed
	for k := 1; k <= n; k++ {
		lv[k] = float64(hi) * float64(k) / float64(n)
	}
	for it := 0; it < 50; it++ {
		sum := make([]float64, n+1)
		cnt := make([]float64, n+1)
		k := 0
		for v := 0; v <= 255; v++ {
			for k < n && float64(v) > (lv[k]+lv[k+1])/2 {
				k++
			}
			sum[k] += hist[v] * float64(v)
			cnt[k] += hist[v]
		}
		for j := 1; j <= n; j++ {
			if cnt[j] > 0 {
				lv[j] = sum[j] / cnt[j]
			}
		}
		sort.Float64s(lv[1:])
	}
	return lv
}

// buildMaskLayers turns the images of a <mask> into maskLevels nested layers.
func buildMaskLayers(maskElem *svgNode) *maskLayers {
	var srcs []*maskSource
	var hist [256]float64
	for _, imgElem := range maskElem.elementsByTagNameNS(svgNS, "image") {
		if s := decodeMaskImage(imgElem); s != nil {
			srcs = append(srcs, s)
			for _, v := range s.cov {
				hist[v]++
			}
		}
	}
	lv := quantizeLevels(hist, maskLevels)
	if lv == nil {
		return nil
	}
	ml := &maskLayers{}
	prevA := 0.0
	shifted := []byte{}
	for j := 1; j < len(lv); j++ {
		if lv[j]-lv[j-1] < 0.5 {
			continue // empty or duplicate level
		}
		// Region j is "coverage >= midpoint between levels j-1 and j". Shifting
		// the values puts that threshold at the tracer's 127.5 iso-level while
		// keeping the interpolation between pixels exact.
		thr := (lv[j-1] + lv[j]) / 2
		var parts []string
		for _, s := range srcs {
			if cap(shifted) < len(s.cov) {
				shifted = make([]byte, len(s.cov))
			}
			sh := shifted[:len(s.cov)]
			for i, v := range s.cov {
				sh[i] = byte(math.Max(0, math.Min(255, math.Round(float64(v)-thr+127.5))))
			}
			if d := VectorizeCoverage(sh, s.w, s.h, s.m, VectorizeOptions{
				TolerancePx: maskTolerancePx, MinAreaPx: maskMinAreaPx, SafeSyntax: true,
			}); d != "" {
				parts = append(parts, d)
			}
		}
		if len(parts) == 0 {
			continue
		}
		// Stacked layers compose as 1-∏(1-o). Choose o so the total alpha
		// inside region j equals level j.
		a := lv[j] / 255
		o := 1 - (1-a)/(1-prevA)
		prevA = a
		ml.d = append(ml.d, strings.Join(parts, " "))
		ml.opacity = append(ml.opacity, o)
	}
	if len(ml.d) == 0 {
		return nil
	}
	return ml
}

// maskChannel returns 8-bit single-channel coverage: alpha for RGBA images,
// gray otherwise. 16-bit PNGs are scaled down first. Caller closes the result.
func maskChannel(img gocv.Mat) gocv.Mat {
	src := img
	if img.ElemSize()/img.Channels() == 2 {
		tmp := gocv.NewMat()
		defer tmp.Close()
		img.ConvertToWithParams(&tmp, gocv.MatTypeCV8U, 1.0/257, 0)
		src = tmp
	}
	out := gocv.NewMat()
	switch src.Channels() {
	case 4:
		ch := gocv.Split(src)
		ch[3].CopyTo(&out)
		for i := range ch {
			ch[i].Close()
		}
	case 1:
		src.CopyTo(&out)
	default:
		gocv.CvtColor(src, &out, gocv.ColorBGRToGray)
	}
	return out
}

// imageAffine maps image pixels to user space using x/y/width/height and
// preserveAspectRatio (default xMidYMid meet; "none" stretches).
func imageAffine(el *svgNode, w, h int) Affine {
	num := func(name string, def float64) float64 {
		s := strings.TrimSuffix(strings.TrimSpace(el.getAttribute(name)), "px")
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			return v
		}
		return def
	}
	cols, rows := float64(w), float64(h)
	x0, y0 := num("x", 0), num("y", 0)
	bw, bh := num("width", cols), num("height", rows)
	sx, sy := bw/cols, bh/rows
	par := strings.Fields(el.getAttribute("preserveAspectRatio"))
	if len(par) > 0 && par[0] == "none" {
		return Affine{x0, y0, sx, sy}
	}
	align := "xMidYMid"
	if len(par) > 0 {
		align = par[0]
	}
	u := math.Min(sx, sy)
	if len(par) > 1 && par[1] == "slice" {
		u = math.Max(sx, sy)
	}
	freeX, freeY := bw-cols*u, bh-rows*u
	switch {
	case strings.Contains(align, "xMid"):
		x0 += freeX / 2
	case strings.Contains(align, "xMax"):
		x0 += freeX
	}
	switch {
	case strings.Contains(align, "YMid"):
		y0 += freeY / 2
	case strings.Contains(align, "YMax"):
		y0 += freeY
	}
	return Affine{x0, y0, u, u}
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

	// --- 1. Vectorize every mask into stacked clipPath layers ---
	maskDefinitions := make(map[string]*maskLayers)
	for _, maskElem := range doc.elementsByTagNameNS(svgNS, "mask") {
		if ml := buildMaskLayers(maskElem); ml != nil {
			maskDefinitions["url(#"+maskElem.getAttribute("id")+")"] = ml
		}
	}

	// --- 2. Replace each masked element with its stacked, clipped copies ---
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
		ml, ok := maskDefinitions[child.getAttribute("mask")]
		if !ok || child.Parent == nil {
			continue
		}
		child.removeAttribute("mask")

		// One clipPath per layer, shared by all elements that use this mask.
		if ml.clipIDs == nil {
			base := "vector-clip-" + randomShortID()
			for k, d := range ml.d {
				id := base + "-" + strconv.Itoa(k)
				clipPathNode := newElement(svgNS, "clipPath")
				clipPathNode.setAttribute("id", id)
				pathNode := newElement(svgNS, "path")
				pathNode.setAttribute("d", d)
				pathNode.setAttribute("clip-rule", "evenodd") // fill-rule is ignored inside <clipPath>
				clipPathNode.appendChild(pathNode)
				defsElement.appendChild(clipPathNode)
				ml.clipIDs = append(ml.clipIDs, id)
			}
		}

		// <g id=…> <g clip-path=layer0 opacity=o0>content</g> … </g>
		wrapper := newElement(svgNS, "g")
		if id := child.getAttribute("id"); id != "" {
			child.removeAttribute("id")
			wrapper.setAttribute("id", id)
		}
		child.Parent.replaceChild(wrapper, child)
		for k, id := range ml.clipIDs {
			layer := newElement(svgNS, "g")
			layer.setAttribute("clip-path", "url(#"+id+")")
			layer.setAttribute("opacity", strconv.FormatFloat(ml.opacity[k], 'f', 4, 64))
			content := child
			if k > 0 {
				content = child.clone()
			}
			layer.appendChild(content)
			wrapper.appendChild(layer)
		}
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

// ---------------------------------------------------------------------------
// Mask vectorizer
// ---------------------------------------------------------------------------

// Pure-Go vectorizer for coverage (alpha) masks, tuned for small output at a
// guaranteed precision:
//
//  1. Marching squares at the 50% iso-level of the coverage values. This uses the
//     anti-aliasing to put edges between pixels (no upscaling needed), and hard
//     45° staircases come out as straight lines.
//  2. Corner detection, then least-squares cubic Bézier fitting (Schneider,
//     Graphics Gems 1990) between corners, splitting only where the error
//     exceeds the tolerance. Straight runs become lines.
//  3. Compact path encoding: relative commands, h/v/s shorthands, implicit
//     command repetition, minimal separators, and precision derived from the
//     tolerance. Coordinates are quantized on an integer grid so relative
//     offsets never drift.
//
// The single quality knob is the tolerance, in source pixels: the maximum
// distance between the output outline and the traced iso-contour.

// VectorizeOptions controls the size/precision trade-off.
type VectorizeOptions struct {
	TolerancePx float64 // max outline deviation in source pixels (default 0.25)
	MinAreaPx   float64 // drop contours smaller than this, in source pixels² (default 10)
	CornerAngle float64 // interior angle in degrees below which a point is a corner (default 135)
	// SafeSyntax writes every command letter, a space between all numbers and
	// leading zeros ("l 0.5 -0.3" instead of "-.5.3"). About 25% larger, but
	// readable by minimal SVG parsers in third-party iOS/Android libraries.
	SafeSyntax bool
}

func (o VectorizeOptions) withDefaults() VectorizeOptions {
	if o.TolerancePx <= 0 {
		o.TolerancePx = 0.25
	}
	if o.MinAreaPx <= 0 {
		o.MinAreaPx = 10
	}
	if o.CornerAngle <= 0 {
		o.CornerAngle = 135
	}
	return o
}

// Affine maps source pixel coordinates (0,0 = top-left corner of the image) to
// user space: x' = X0 + x*SX, y' = Y0 + y*SY.
type Affine struct{ X0, Y0, SX, SY float64 }

func (a Affine) apply(p vec) vec { return vec{a.X0 + p.X*a.SX, a.Y0 + p.Y*a.SY} }

// VectorizeCoverage traces an 8-bit coverage image (row-major, w*h bytes, >=128
// means inside) and returns path data in user space. The result starts with an
// absolute "M", so separate results can be concatenated into one d attribute.
func VectorizeCoverage(cov []byte, w, h int, m Affine, opt VectorizeOptions) string {
	opt = opt.withDefaults()
	if w <= 0 || h <= 0 || len(cov) < w*h {
		return ""
	}
	cornerCos := math.Cos(opt.CornerAngle * math.Pi / 180)

	// Quantum in user units: rounding adds at most 1/5 of the tolerance.
	tolUser := opt.TolerancePx * math.Min(math.Abs(m.SX), math.Abs(m.SY))
	dec := 0
	for dec < 6 && 0.5*math.Pow(10, -float64(dec)) > tolUser*0.2 {
		dec++
	}
	pw := newPathWriter(dec)
	pw.safe = opt.SafeSyntax

	for _, loop := range marchingSquares(cov, w, h) {
		if math.Abs(polyArea(loop)) < opt.MinAreaPx {
			continue
		}
		segs := fitClosed(loop, opt.TolerancePx, cornerCos)
		if len(segs) == 0 {
			continue
		}
		for i := range segs {
			segs[i].P0 = m.apply(segs[i].P0)
			segs[i].C1 = m.apply(segs[i].C1)
			segs[i].C2 = m.apply(segs[i].C2)
			segs[i].P3 = m.apply(segs[i].P3)
		}
		pw.subpath(segs, tolUser)
	}
	return pw.String()
}

// ---------------------------------------------------------------------------
// Geometry
// ---------------------------------------------------------------------------

type vec struct{ X, Y float64 }

func (a vec) add(b vec) vec       { return vec{a.X + b.X, a.Y + b.Y} }
func (a vec) sub(b vec) vec       { return vec{a.X - b.X, a.Y - b.Y} }
func (a vec) mul(s float64) vec   { return vec{a.X * s, a.Y * s} }
func (a vec) dot(b vec) float64   { return a.X*b.X + a.Y*b.Y }
func (a vec) cross(b vec) float64 { return a.X*b.Y - a.Y*b.X }
func (a vec) length() float64     { return math.Hypot(a.X, a.Y) }
func (a vec) norm() vec {
	if l := a.length(); l > 0 {
		return a.mul(1 / l)
	}
	return a
}

func polyArea(p []vec) float64 {
	s := 0.0
	for i := range p {
		j := (i + 1) % len(p)
		s += p[i].cross(p[j])
	}
	return s / 2
}

// distToSegment is the distance from p to segment ab.
func distToSegment(p, a, b vec) float64 {
	ab := b.sub(a)
	l2 := ab.dot(ab)
	if l2 == 0 {
		return p.sub(a).length()
	}
	t := math.Max(0, math.Min(1, p.sub(a).dot(ab)/l2))
	return p.sub(a.add(ab.mul(t))).length()
}

// ---------------------------------------------------------------------------
// Marching squares
// ---------------------------------------------------------------------------

// marchingSquares returns closed iso-contours at coverage 127.5. Coordinates
// are in source pixel space; pixel (x,y) has its centre at (x+0.5, y+0.5).
// The grid is padded with zeros so every contour closes.
func marchingSquares(cov []byte, w, h int) [][]vec {
	const iso = 127.5
	W, H := w+2, h+2
	val := func(i, j int) float64 { // padded grid point
		x, y := i-1, j-1
		if x < 0 || y < 0 || x >= w || y >= h {
			return 0
		}
		return float64(cov[y*w+x])
	}
	pos := func(i, j int) vec { return vec{float64(i) - 0.5, float64(j) - 0.5} }

	// Edge keys: horizontal edge (i,j)-(i+1,j) -> 2*(j*W+i); vertical (i,j)-(i,j+1) -> +1.
	hKey := func(i, j int) int { return 2 * (j*W + i) }
	vKey := func(i, j int) int { return 2*(j*W+i) + 1 }

	points := map[int]vec{}
	next := map[int]int{}
	var order []int // start keys in scan order, for deterministic output

	cross := func(key, i0, j0, i1, j1 int) {
		if _, ok := points[key]; ok {
			return
		}
		v0, v1 := val(i0, j0), val(i1, j1)
		t := (iso - v0) / (v1 - v0)
		p0, p1 := pos(i0, j0), pos(i1, j1)
		points[key] = p0.add(p1.sub(p0).mul(t))
	}

	type crossing struct {
		key   int
		enter bool // outside -> inside, walking the cell clockwise
	}

	for j := 0; j < H-1; j++ {
		for i := 0; i < W-1; i++ {
			// Corners clockwise (y down): a=TL, b=TR, c=BR, d=BL.
			ci := [4][2]int{{i, j}, {i + 1, j}, {i + 1, j + 1}, {i, j + 1}}
			var in [4]bool
			n := 0
			for k := range ci {
				in[k] = val(ci[k][0], ci[k][1]) > iso
				if in[k] {
					n++
				}
			}
			if n == 0 || n == 4 {
				continue
			}
			edgeKeys := [4]int{hKey(i, j), vKey(i+1, j), hKey(i, j+1), vKey(i, j)}
			var cr []crossing
			for k := 0; k < 4; k++ {
				k2 := (k + 1) % 4
				if in[k] != in[k2] {
					cross(edgeKeys[k], ci[k][0], ci[k][1], ci[k2][0], ci[k2][1])
					cr = append(cr, crossing{edgeKeys[k], !in[k]})
				}
			}
			centreIn := false
			if len(cr) == 4 {
				s := 0.0
				for k := range ci {
					s += val(ci[k][0], ci[k][1])
				}
				centreIn = s/4 > iso
			}
			// Each segment runs from an entering crossing to a leaving one. Adjacent
			// cells walk a shared edge in opposite directions, so an end in one cell
			// is a start in the next and the segments chain into loops.
			for k, c := range cr {
				if !c.enter {
					continue
				}
				m := len(cr)
				var l int
				if centreIn {
					l = (k + m - 1) % m
				} else {
					l = (k + 1) % m
				}
				next[c.key] = cr[l].key
				order = append(order, c.key)
			}
		}
	}

	visited := map[int]bool{}
	var loops [][]vec
	for _, start := range order {
		if visited[start] {
			continue
		}
		var loop []vec
		for k := start; !visited[k]; {
			visited[k] = true
			loop = append(loop, points[k])
			nk, ok := next[k]
			if !ok {
				break
			}
			k = nk
		}
		loop = dedupe(loop)
		if len(loop) >= 3 {
			loops = append(loops, loop)
		}
	}
	return loops
}

func dedupe(p []vec) []vec {
	out := p[:0]
	for i, q := range p {
		if i > 0 && q.sub(out[len(out)-1]).length() < 1e-9 {
			continue
		}
		out = append(out, q)
	}
	for len(out) > 1 && out[0].sub(out[len(out)-1]).length() < 1e-9 {
		out = out[:len(out)-1]
	}
	return out
}

// ---------------------------------------------------------------------------
// Curve fitting
// ---------------------------------------------------------------------------

type segment struct {
	P0, C1, C2, P3 vec
	Line           bool
}

const tangentSpan = 3 // points used to estimate tangents and corners (~3 px)

// fitClosed splits a closed contour at corners and fits each run.
func fitClosed(p []vec, tol, cornerCos float64) []segment {
	n := len(p)
	k := tangentSpan
	if n < 2*k+2 {
		k = 1
	}
	at := func(i int) vec { return p[((i%n)+n)%n] }

	// k-cosine corner measure with non-maximum suppression.
	cosv := make([]float64, n)
	for i := 0; i < n; i++ {
		v1 := at(i - k).sub(p[i]).norm()
		v2 := at(i + k).sub(p[i]).norm()
		cosv[i] = v1.dot(v2) // -1 straight, 0 right angle
	}
	var corners []int
	for i := 0; i < n; i++ {
		if cosv[i] <= cornerCos {
			continue
		}
		isMax := true
		for d := -k; d <= k && isMax; d++ {
			j := ((i+d)%n + n) % n
			if d != 0 && (cosv[j] > cosv[i] || (cosv[j] == cosv[i] && j < i)) {
				isMax = false
			}
		}
		if isMax {
			corners = append(corners, i)
		}
	}

	var segs []segment
	if len(corners) == 0 {
		// Smooth closed curve: start anywhere, with one shared tangent.
		sm := smoothClosed(p)
		run := append(append([]vec{}, sm...), sm[0])
		t := sm[k%n].sub(sm[(n-k)%n]).norm()
		return fitCubic(run, t, t.mul(-1), tol, segs)
	}

	// Split into runs between corners.
	runs := make([][]vec, len(corners))
	for ci, c := range corners {
		end := corners[(ci+1)%len(corners)]
		if end <= c {
			end += n
		}
		run := make([]vec, 0, end-c+1)
		for i := c; i <= end; i++ {
			run = append(run, at(i))
		}
		runs[ci] = smoothOpen(run)
	}

	// Detect straight runs with a free least-squares line, ignoring the points
	// next to the corners (marching squares chamfers corners by ~0.5 px).
	type lineFit struct {
		ok     bool
		pt, dr vec
	}
	lines := make([]lineFit, len(runs))
	for i, run := range runs {
		trim := min(2, (len(run)-2)/2)
		inner := run[trim : len(run)-trim]
		if len(inner) < 2 {
			continue
		}
		pt, dr := fitLine(inner)
		ok := true
		for _, q := range inner {
			if math.Abs(q.sub(pt).cross(dr)) > tol {
				ok = false
				break
			}
		}
		lines[i] = lineFit{ok, pt, dr}
	}

	// Rebuild the corner vertices: intersect adjacent lines (sharp corners),
	// or project onto the one adjacent line.
	m := len(runs)
	verts := make([]vec, m) // verts[i] = start of run i = end of run i-1
	for i := 0; i < m; i++ {
		prev, cur := lines[(i+m-1)%m], lines[i]
		v := runs[i][0]
		switch {
		case prev.ok && cur.ok:
			if x, ok := intersect(prev.pt, prev.dr, cur.pt, cur.dr); ok && x.sub(v).length() < 2 {
				v = x
			} else {
				v = project(v, cur.pt, cur.dr)
			}
		case cur.ok:
			v = project(v, cur.pt, cur.dr)
		case prev.ok:
			v = project(v, prev.pt, prev.dr)
		}
		verts[i] = v
	}

	for i, run := range runs {
		a, b := verts[i], verts[(i+1)%m]
		if lines[i].ok {
			segs = append(segs, segment{P0: a, P3: b, Line: true})
			continue
		}
		run[0], run[len(run)-1] = a, b
		kk := min(k, len(run)-1)
		t1 := run[kk].sub(run[0]).norm()
		t2 := run[len(run)-1-kk].sub(run[len(run)-1]).norm()
		segs = fitCubic(run, t1, t2, tol, segs)
	}
	return segs
}

// fitLine is a total-least-squares line through p: a point and a unit direction.
func fitLine(p []vec) (vec, vec) {
	var c vec
	for _, q := range p {
		c = c.add(q)
	}
	c = c.mul(1 / float64(len(p)))
	var sxx, sxy, syy float64
	for _, q := range p {
		d := q.sub(c)
		sxx += d.X * d.X
		sxy += d.X * d.Y
		syy += d.Y * d.Y
	}
	th := 0.5 * math.Atan2(2*sxy, sxx-syy)
	return c, vec{math.Cos(th), math.Sin(th)}
}

func intersect(p1, d1, p2, d2 vec) (vec, bool) {
	den := d1.cross(d2)
	if math.Abs(den) < 0.2 { // nearly parallel (< ~11°): not a real corner
		return vec{}, false
	}
	t := p2.sub(p1).cross(d2) / den
	return p1.add(d1.mul(t)), true
}

func project(p, pt, dr vec) vec { return pt.add(dr.mul(p.sub(pt).dot(dr))) }

// Light [1 2 1]/4 smoothing (two passes) removes the sub-pixel wobble of the
// iso-contour so the fitter doesn't spend segments on noise. It moves smooth
// curves by far less than any useful tolerance (~0.03 px at radius 5 px).
func smoothOpen(p []vec) []vec {
	if len(p) < 3 {
		return p
	}
	cur := append([]vec{}, p...)
	tmp := make([]vec, len(p))
	for pass := 0; pass < 2; pass++ {
		tmp[0], tmp[len(p)-1] = cur[0], cur[len(p)-1]
		for i := 1; i < len(p)-1; i++ {
			tmp[i] = cur[i-1].add(cur[i].mul(2)).add(cur[i+1]).mul(0.25)
		}
		cur, tmp = tmp, cur
	}
	return cur
}

func smoothClosed(p []vec) []vec {
	n := len(p)
	cur := append([]vec{}, p...)
	tmp := make([]vec, n)
	for pass := 0; pass < 2; pass++ {
		for i := range cur {
			tmp[i] = cur[(i+n-1)%n].add(cur[i].mul(2)).add(cur[(i+1)%n]).mul(0.25)
		}
		cur, tmp = tmp, cur
	}
	return cur
}

// fitCubic fits d with cubics whose end tangents are t1 (from d[0] forward) and
// t2 (from d[last] backward), appending the segments to out.
func fitCubic(d []vec, t1, t2 vec, tol float64, out []segment) []segment {
	first, last := d[0], d[len(d)-1]

	// Straight enough: a line is the cheapest encoding.
	maxD := 0.0
	for _, q := range d {
		maxD = math.Max(maxD, distToSegment(q, first, last))
	}
	if maxD <= tol {
		return append(out, segment{P0: first, P3: last, Line: true})
	}
	if len(d) < 4 {
		// Too few points to fit a curve reliably; emit lines.
		for i := 1; i < len(d); i++ {
			out = append(out, segment{P0: d[i-1], P3: d[i], Line: true})
		}
		return out
	}

	u := chordParams(d)
	bez := generateBezier(d, u, t1, t2)
	errMax, split := maxError(d, bez, u)
	if errMax <= tol {
		return append(out, bez)
	}
	if errMax <= 4*tol {
		for it := 0; it < 20; it++ {
			u = reparameterize(d, u, bez)
			bez = generateBezier(d, u, t1, t2)
			errMax, split = maxError(d, bez, u)
			if errMax <= tol {
				return append(out, bez)
			}
		}
	}

	split = max(1, min(split, len(d)-2))
	tc := d[split-1].sub(d[split+1]).norm()
	if tc.length() == 0 {
		tc = d[split-1].sub(d[split]).norm()
	}
	out = fitCubic(d[:split+1], t1, tc, tol, out)
	return fitCubic(d[split:], tc.mul(-1), t2, tol, out)
}

func chordParams(d []vec) []float64 {
	u := make([]float64, len(d))
	for i := 1; i < len(d); i++ {
		u[i] = u[i-1] + d[i].sub(d[i-1]).length()
	}
	total := u[len(u)-1]
	for i := range u {
		if total > 0 {
			u[i] /= total
		}
	}
	return u
}

func generateBezier(d []vec, u []float64, t1, t2 vec) segment {
	first, last := d[0], d[len(d)-1]
	var c00, c01, c11, x0, x1 float64
	for i, ui := range u {
		mu := 1 - ui
		b0, b1, b2, b3 := mu*mu*mu, 3*ui*mu*mu, 3*ui*ui*mu, ui*ui*ui
		a0, a1 := t1.mul(b1), t2.mul(b2)
		c00 += a0.dot(a0)
		c01 += a0.dot(a1)
		c11 += a1.dot(a1)
		tmp := d[i].sub(first.mul(b0 + b1).add(last.mul(b2 + b3)))
		x0 += a0.dot(tmp)
		x1 += a1.dot(tmp)
	}
	segLen := last.sub(first).length()
	aL, aR := 0.0, 0.0
	if det := c00*c11 - c01*c01; math.Abs(det) > 1e-12 {
		aL = (x0*c11 - x1*c01) / det
		aR = (c00*x1 - c01*x0) / det
	}
	if eps := 1e-6 * segLen; aL < eps || aR < eps {
		aL, aR = segLen/3, segLen/3
	}
	return segment{P0: first, C1: first.add(t1.mul(aL)), C2: last.add(t2.mul(aR)), P3: last}
}

func (s segment) at(t float64) vec {
	mt := 1 - t
	return s.P0.mul(mt * mt * mt).add(s.C1.mul(3 * mt * mt * t)).
		add(s.C2.mul(3 * mt * t * t)).add(s.P3.mul(t * t * t))
}

func maxError(d []vec, s segment, u []float64) (float64, int) {
	maxD, split := 0.0, len(d)/2
	for i := 1; i < len(d)-1; i++ {
		if e := s.at(u[i]).sub(d[i]).length(); e > maxD {
			maxD, split = e, i
		}
	}
	return maxD, split
}

// reparameterize does one Newton–Raphson step per point towards the closest
// point on the curve.
func reparameterize(d []vec, u []float64, s segment) []float64 {
	q1 := [3]vec{s.C1.sub(s.P0).mul(3), s.C2.sub(s.C1).mul(3), s.P3.sub(s.C2).mul(3)}
	q2 := [2]vec{q1[1].sub(q1[0]).mul(2), q1[2].sub(q1[1]).mul(2)}
	out := make([]float64, len(u))
	for i, t := range u {
		mt := 1 - t
		diff := s.at(t).sub(d[i])
		d1 := q1[0].mul(mt * mt).add(q1[1].mul(2 * mt * t)).add(q1[2].mul(t * t))
		d2 := q2[0].mul(mt).add(q2[1].mul(t))
		den := d1.dot(d1) + diff.dot(d2)
		if den == 0 {
			out[i] = t
			continue
		}
		out[i] = math.Max(0, math.Min(1, t-diff.dot(d1)/den))
	}
	return out
}

// ---------------------------------------------------------------------------
// Compact path encoding
// ---------------------------------------------------------------------------

type ipt struct{ X, Y int64 }

type pathWriter struct {
	b        strings.Builder
	dec      int
	scale    float64
	cur      ipt  // current point, quantized
	lastCmd  byte // effective last command, for implicit repetition
	lastNum  string
	prevC2   ipt
	hasPrevC bool
	started  bool
	safe     bool
}

func newPathWriter(dec int) *pathWriter {
	return &pathWriter{dec: dec, scale: math.Pow(10, float64(dec))}
}

func (w *pathWriter) q(p vec) ipt {
	return ipt{int64(math.Round(p.X * w.scale)), int64(math.Round(p.Y * w.scale))}
}

func (w *pathWriter) String() string { return w.b.String() }

func (w *pathWriter) cmd(c byte) {
	// After m, further pairs are implicit l; otherwise the same letter repeats.
	if w.lastCmd == c && !w.safe {
		return
	}
	if w.safe && w.b.Len() > 0 && !strings.HasSuffix(w.b.String(), " ") {
		w.b.WriteByte(' ')
	}
	w.b.WriteByte(c)
	if w.safe && c != 'z' {
		w.b.WriteByte(' ')
	}
	w.lastNum = ""
	w.lastCmd = c
	switch c {
	case 'm':
		w.lastCmd = 'l'
	case 'M':
		w.lastCmd = 'L'
	}
}

func (w *pathWriter) num(v int64) {
	s := fmtFixed(v, w.dec)
	if w.safe {
		if strings.HasPrefix(s, ".") {
			s = "0" + s
		} else if strings.HasPrefix(s, "-.") {
			s = "-0" + s[1:]
		}
		if w.lastNum != "" {
			w.b.WriteByte(' ')
		}
		w.b.WriteString(s)
		w.lastNum = s
		return
	}
	if w.lastNum != "" && s[0] != '-' && !(s[0] == '.' && strings.Contains(w.lastNum, ".")) {
		w.b.WriteByte(' ')
	}
	w.b.WriteString(s)
	w.lastNum = s
}

// fmtFixed formats v/10^dec with no trailing zeros and no leading "0".
func fmtFixed(v int64, dec int) string {
	neg := v < 0
	if neg {
		v = -v
	}
	p := int64(1)
	for i := 0; i < dec; i++ {
		p *= 10
	}
	ip, fp := v/p, v%p
	s := ""
	if fp != 0 {
		f := strconv.FormatInt(fp, 10)
		f = strings.Repeat("0", dec-len(f)) + f
		f = strings.TrimRight(f, "0")
		if ip == 0 {
			s = "." + f
		} else {
			s = strconv.FormatInt(ip, 10) + "." + f
		}
	} else {
		s = strconv.FormatInt(ip, 10)
	}
	if neg && s != "0" {
		s = "-" + s
	}
	return s
}

func (w *pathWriter) subpath(segs []segment, tolUser float64) {
	start := w.q(segs[0].P0)
	if !w.started {
		w.cmd('M')
		w.num(start.X)
		w.num(start.Y)
		w.started = true
	} else {
		w.cmd('m')
		w.num(start.X - w.cur.X)
		w.num(start.Y - w.cur.Y)
	}
	w.cur = start
	w.hasPrevC = false

	for i, s := range segs {
		end := w.q(s.P3)
		isLast := i == len(segs)-1

		// A curve whose control points hug the chord is drawn as a line.
		line := s.Line ||
			0.75*math.Max(distToSegment(s.C1, s.P0, s.P3), distToSegment(s.C2, s.P0, s.P3)) <= tolUser*0.25
		if line {
			if isLast && end == start {
				break // z closes it
			}
			if end == w.cur {
				continue
			}
			dx, dy := end.X-w.cur.X, end.Y-w.cur.Y
			switch {
			case dy == 0:
				w.cmd('h')
				w.num(dx)
			case dx == 0:
				w.cmd('v')
				w.num(dy)
			default:
				w.cmd('l')
				w.num(dx)
				w.num(dy)
			}
			w.cur = end
			w.hasPrevC = false
			continue
		}

		c1, c2 := w.q(s.C1), w.q(s.C2)
		if w.hasPrevC && c1.X == 2*w.cur.X-w.prevC2.X && c1.Y == 2*w.cur.Y-w.prevC2.Y {
			w.cmd('s')
		} else {
			w.cmd('c')
			w.num(c1.X - w.cur.X)
			w.num(c1.Y - w.cur.Y)
		}
		w.num(c2.X - w.cur.X)
		w.num(c2.Y - w.cur.Y)
		w.num(end.X - w.cur.X)
		w.num(end.Y - w.cur.Y)
		w.prevC2, w.hasPrevC, w.cur = c2, true, end
	}
	w.cmd('z')
	w.lastCmd = 'z'
	w.cur = start // after z the current point is the subpath start
	w.hasPrevC = false
}
