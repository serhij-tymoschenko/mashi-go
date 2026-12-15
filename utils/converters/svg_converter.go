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

const svgNS = "http://www.w3.org/2000/svg"

var (
	cssCommentRegex = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssBlockRegex   = regexp.MustCompile(`([^{]+)\{([^}]+)\}`)
	cssClassRegex   = regexp.MustCompile(`\.([a-zA-Z0-9_\-]+)`)
	whitespaceRegex = regexp.MustCompile(`\s+`)
)

type svgAttr struct {
	Name  xml.Name
	Value string
}

type svgNode struct {
	XMLName  xml.Name
	Attrs    []svgAttr
	Children []*svgNode
	CharData string
	Parent   *svgNode
}

func (n *svgNode) getAttr(localName string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Local == localName {
			return a.Value, true
		}
	}
	return "", false
}

func (n *svgNode) getAttrNS(space, localName string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Space == space && a.Name.Local == localName {
			return a.Value, true
		}
	}
	return "", false
}

func (n *svgNode) hasAttr(localName string) bool {
	_, ok := n.getAttr(localName)
	return ok
}

func (n *svgNode) setAttr(name xml.Name, value string) {
	for i := range n.Attrs {
		if n.Attrs[i].Name == name || (name.Space == "" && n.Attrs[i].Name.Local == name.Local && n.Attrs[i].Name.Space == "") {
			n.Attrs[i].Value = value
			return
		}
	}
	n.Attrs = append(n.Attrs, svgAttr{Name: name, Value: value})
}

func (n *svgNode) removeAttr(localName string) {
	filtered := n.Attrs[:0]
	for _, a := range n.Attrs {
		if a.Name.Local != localName {
			filtered = append(filtered, a)
		}
	}
	n.Attrs = filtered
}

func (n *svgNode) clone(newParent *svgNode) *svgNode {
	cp := &svgNode{
		XMLName:  n.XMLName,
		Attrs:    make([]svgAttr, len(n.Attrs)),
		CharData: n.CharData,
		Parent:   newParent,
	}
	copy(cp.Attrs, n.Attrs)
	for _, ch := range n.Children {
		cp.Children = append(cp.Children, ch.clone(cp))
	}
	return cp
}

func (n *svgNode) textContent() string {
	var b strings.Builder
	var walk func(cur *svgNode)
	walk = func(cur *svgNode) {
		b.WriteString(cur.CharData)
		for _, ch := range cur.Children {
			walk(ch)
		}
	}
	walk(n)
	return b.String()
}

func parseSVGTree(data []byte) (*svgNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root *svgNode
	var stack []*svgNode

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse svg xml: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			var parent *svgNode
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			node := &svgNode{
				XMLName: t.Name,
				Attrs:   make([]svgAttr, len(t.Attr)),
				Parent:  parent,
			}
			for i, attr := range t.Attr {
				node.Attrs[i] = svgAttr{Name: attr.Name, Value: attr.Value}
			}
			if parent != nil {
				parent.Children = append(parent.Children, node)
			} else if root == nil {
				root = node
			}
			stack = append(stack, node)

		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}

		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].CharData += string(t)
			}
		}
	}

	if root == nil {
		return nil, fmt.Errorf("empty svg document")
	}
	return root, nil
}

func serializeSVGTree(root *svgNode) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")

	var encodeNode func(n *svgNode) error
	encodeNode = func(n *svgNode) error {
		start := xml.StartElement{Name: n.XMLName}
		for _, a := range n.Attrs {
			start.Attr = append(start.Attr, xml.Attr{Name: a.Name, Value: a.Value})
		}
		if err := enc.EncodeToken(start); err != nil {
			return err
		}
		if n.CharData != "" {
			if err := enc.EncodeToken(xml.CharData([]byte(n.CharData))); err != nil {
				return err
			}
		}
		for _, ch := range n.Children {
			if err := encodeNode(ch); err != nil {
				return err
			}
		}
		return enc.EncodeToken(start.End())
	}

	if err := encodeNode(root); err != nil {
		return nil, err
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func findElements(root *svgNode, localName string) []*svgNode {
	var out []*svgNode
	var walk func(n *svgNode)
	walk = func(n *svgNode) {
		if n.XMLName.Local == localName {
			out = append(out, n)
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	walk(root)
	return out
}

func randomShortID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ProcessSvg converts image-based SVG masks into vector clipPaths, expands <use>
// elements, and cleans up temporary mask/image definitions in <defs>.
func ProcessSvg(inputBytes []byte) ([]byte, error) {
	root, err := parseSVGTree(inputBytes)
	if err != nil {
		return nil, err
	}

	// --- 0. Parse CSS <style> blocks ---
	cssMap := make(map[string]string)
	for _, styleNode := range findElements(root, "style") {
		cleanContent := cssCommentRegex.ReplaceAllString(styleNode.textContent(), "")
		for _, match := range cssBlockRegex.FindAllStringSubmatch(cleanContent, -1) {
			selectors := match[1]
			rules := match[2]
			for _, clsMatch := range cssClassRegex.FindAllStringSubmatch(selectors, -1) {
				cssMap[clsMatch[1]] = rules
			}
		}
	}
	_ = cssMap // retained for parity with source step 0

	// --- 1. Map every Mask ID to its calculated path data ---
	maskDefinitions := make(map[string]string)
	for _, maskElem := range findElements(root, "mask") {
		maskID, ok := maskElem.getAttr("id")
		if !ok || maskID == "" {
			continue
		}

		var pathParts []string
		for _, imgElem := range findElements(maskElem, "image") {
			href, _ := imgElem.getAttrNS("http://www.w3.org/1999/xlink", "href")
			if href == "" {
				href, _ = imgElem.getAttr("href")
			}
			idx := strings.Index(href, "base64,")
			if idx == -1 {
				continue
			}

			b64Str := whitespaceRegex.ReplaceAllString(href[idx+len("base64,"):], "")
			decodedBytes, err := base64.StdEncoding.DecodeString(b64Str)
			if err != nil || len(decodedBytes) == 0 {
				continue
			}

			img, err := gocv.IMDecode(decodedBytes, gocv.IMReadUnchanged)
			if err != nil {
				img.Close()
				continue
			}
			if img.Empty() {
				img.Close()
				continue
			}

			maskBits := gocv.NewMat()
			if img.Channels() == 4 {
				channels := gocv.Split(img)
				if len(channels) > 3 {
					channels[3].CopyTo(&maskBits)
				}
				for i := range channels {
					channels[i].Close()
				}
			} else {
				gocv.CvtColor(img, &maskBits, gocv.ColorBGRToGray)
			}

			thresh := gocv.NewMat()
			gocv.Threshold(maskBits, &thresh, 127.0, 255.0, gocv.ThresholdBinary)

			contours := gocv.FindContours(thresh, gocv.RetrievalExternal, gocv.ChainApproxSimple)

			imgX, _ := strconv.ParseFloat(func() string {
				v, _ := imgElem.getAttr("x")
				return v
			}(), 64)
			imgY, _ := strconv.ParseFloat(func() string {
				v, _ := imgElem.getAttr("y")
				return v
			}(), 64)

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
				pathParts = append(pathParts, fmt.Sprintf("M %g %g", float64(p0.X)+imgX, float64(p0.Y)+imgY))
				for k := 1; k < nPts; k++ {
					pk := cnt.At(k)
					pathParts = append(pathParts, fmt.Sprintf("L %g %g", float64(pk.X)+imgX, float64(pk.Y)+imgY))
				}
				pathParts = append(pathParts, "Z")
			}

			contours.Close()
			thresh.Close()
			maskBits.Close()
			img.Close()
		}

		if len(pathParts) > 0 {
			maskDefinitions["url(#"+maskID+")"] = strings.TrimSpace(strings.Join(pathParts, " "))
		}
	}

	// --- 2. Convert masks into clipPaths instead of destructive replacement ---
	var nodesToProcessMasks []*svgNode
	for _, node := range findElements(root, "") {
		if maskVal, ok := node.getAttr("mask"); ok && node.hasAttr("mask") {
			if _, exists := maskDefinitions[maskVal]; exists {
				nodesToProcessMasks = append(nodesToProcessMasks, node)
			}
		}
	}

	defsList := findElements(root, "defs")
	var defsElement *svgNode
	if len(defsList) > 0 {
		defsElement = defsList[0]
	} else {
		defsElement = &svgNode{
			XMLName: xml.Name{Space: svgNS, Local: "defs"},
			Parent:  root,
		}
		root.Children = append([]*svgNode{defsElement}, root.Children...)
		defsList = append(defsList, defsElement)
	}

	for _, child := range nodesToProcessMasks {
		maskAttr, _ := child.getAttr("mask")
		pathD, ok := maskDefinitions[maskAttr]
		if !ok {
			continue
		}

		child.removeAttr("mask")
		uniqueClipID := "vector-clip-" + randomShortID()

		clipPathNode := &svgNode{
			XMLName: xml.Name{Space: svgNS, Local: "clipPath"},
			Attrs:   []svgAttr{{Name: xml.Name{Local: "id"}, Value: uniqueClipID}},
			Parent:  defsElement,
		}
		pathNode := &svgNode{
			XMLName: xml.Name{Space: svgNS, Local: "path"},
			Attrs: []svgAttr{
				{Name: xml.Name{Local: "d"}, Value: pathD},
				{Name: xml.Name{Local: "fill-rule"}, Value: "evenodd"},
			},
			Parent: clipPathNode,
		}
		clipPathNode.Children = append(clipPathNode.Children, pathNode)
		defsElement.Children = append(defsElement.Children, clipPathNode)

		child.setAttr(xml.Name{Local: "clip-path"}, "url(#"+uniqueClipID+")")
	}

	// --- 3. Replace <use> tags with actual elements ---
	defsMap := make(map[string]*svgNode)
	for _, el := range findElements(root, "") {
		if id, ok := el.getAttr("id"); ok && id != "" {
			defsMap["#"+id] = el
		}
	}

	for _, useElem := range findElements(root, "use") {
		href, _ := useElem.getAttrNS("http://www.w3.org/1999/xlink", "href")
		if href == "" {
			href, _ = useElem.getAttr("href")
		}

		targetNode, ok := defsMap[href]
		if !ok || useElem.Parent == nil {
			continue
		}

		referencedNode := targetNode.clone(useElem.Parent)

		ux, _ := useElem.getAttr("x")
		if ux == "" {
			ux = "0"
		}
		uy, _ := useElem.getAttr("y")
		if uy == "" {
			uy = "0"
		}

		if ux != "0" || uy != "0" {
			existTr, _ := referencedNode.getAttr("transform")
			combinedTr := strings.TrimSpace(fmt.Sprintf("translate(%s, %s) %s", ux, uy, existTr))
			referencedNode.setAttr(xml.Name{Local: "transform"}, combinedTr)
		}

		for _, attr := range useElem.Attrs {
			switch attr.Name.Local {
			case "href", "x", "y", "id":
				continue
			}
			if attr.Name.Space == "http://www.w3.org/1999/xlink" && attr.Name.Local == "href" {
				continue
			}
			referencedNode.setAttr(attr.Name, attr.Value)
		}

		for i, ch := range useElem.Parent.Children {
			if ch == useElem {
				useElem.Parent.Children[i] = referencedNode
				break
			}
		}
	}

	// --- 4. Cleanup defs ---
	for _, defs := range defsList {
		filtered := defs.Children[:0]
		for _, ch := range defs.Children {
			if ch.XMLName.Local == "image" || ch.XMLName.Local == "mask" {
				continue
			}
			filtered = append(filtered, ch)
		}
		defs.Children = filtered
	}

	for _, cp := range findElements(root, "clipPath") {
		cp.removeAttr("clipPathUnits")
	}

	// --- 5. Finalize & Transform ---
	return serializeSVGTree(root)
}
