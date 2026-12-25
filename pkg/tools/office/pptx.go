// SPDX-License-Identifier: MIT

package office

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/midhatn/harmony_mcp/internal/policy"
)

// PptxSlideSummary summarizes a single slide during office_inspect.
type PptxSlideSummary struct {
	Index       int    `json:"index"`
	Title       string `json:"title,omitempty"`
	ShapeCount  int    `json:"shape_count"`
	HasNotes    bool   `json:"has_notes,omitempty"`
	TextPreview string `json:"text_preview,omitempty"`
}

// PptxInspectInfo summarizes the structure of a .pptx presentation.
type PptxInspectInfo struct {
	SlideCount int                `json:"slide_count"`
	Slides     []PptxSlideSummary `json:"slides"`
}

// PptxSlide holds full slide content extracted by office_read.
type PptxSlide struct {
	Index  int          `json:"index"`
	Title  string       `json:"title,omitempty"`
	Texts  []string     `json:"texts,omitempty"`
	Tables [][][]string `json:"tables,omitempty"`
	Notes  string       `json:"notes,omitempty"`
}

// PptxReadData holds slide content returned by office_read on a .pptx presentation.
type PptxReadData struct {
	TotalSlides int         `json:"total_slides"`
	Slides      []PptxSlide `json:"slides"`
}

// PptxSlideInput defines a slide for office_create on .pptx presentations.
type PptxSlideInput struct {
	Title string   `json:"title,omitempty" jsonschema:"Slide title text"`
	Body  []string `json:"body,omitempty" jsonschema:"Body paragraph/bullet lines for the slide"`
	Notes string   `json:"notes,omitempty" jsonschema:"Optional speaker notes for the slide"`
}

type pptxSlideRef struct {
	Index     int
	SlideID   int
	RelID     string
	SlidePart string
	RelsPart  string
	NotesPart string
}

func slideRelsPath(slidePart string) string {
	dir := path.Dir(slidePart)
	base := path.Base(slidePart)
	return dir + "/_rels/" + base + ".rels"
}

func resolvePptxSlides(z *safeZipArchive) ([]pptxSlideRef, error) {
	presXML, err := z.readXMLPart("ppt/presentation.xml")
	if err != nil {
		return nil, fmt.Errorf("read ppt/presentation.xml: %w", err)
	}
	relsXML, err := z.readXMLPart("ppt/_rels/presentation.xml.rels")
	if err != nil {
		return nil, fmt.Errorf("read ppt/_rels/presentation.xml.rels: %w", err)
	}
	rels, err := parseRelationships(relsXML)
	if err != nil {
		return nil, err
	}
	relMap := make(map[string]opcRelationship, len(rels))
	for _, r := range rels {
		relMap[r.ID] = r
	}

	dec := newSafeXMLDecoder(presXML)
	var slides []pptxSlideRef
	idx := 0
	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return nil, tErr
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "sldId" {
			continue
		}
		idx++
		ref := pptxSlideRef{Index: idx}
		for _, a := range se.Attr {
			if a.Name.Local == "id" {
				if strings.Contains(a.Name.Space, "relationships") || strings.HasPrefix(a.Value, "rId") {
					ref.RelID = a.Value
				} else if n, nErr := strconv.Atoi(a.Value); nErr == nil {
					ref.SlideID = n
				}
			}
		}
		if rel, ok := relMap[ref.RelID]; ok {
			if strings.EqualFold(rel.TargetMode, "External") {
				return nil, fmt.Errorf("%w: external slide relationship rejected", ErrZipSlip)
			}
			target, rErr := resolveRelTarget("ppt/presentation.xml", rel.Target)
			if rErr != nil {
				return nil, rErr
			}
			ref.SlidePart = target
			ref.RelsPart = slideRelsPath(target)
			if z.hasEntry(ref.RelsPart) {
				sRelsXML, srErr := z.readXMLPart(ref.RelsPart)
				if srErr != nil {
					return nil, srErr
				}
				sRels, srErr := parseRelationships(sRelsXML)
				if srErr != nil {
					return nil, srErr
				}
				for _, sr := range sRels {
					if strings.HasSuffix(sr.Type, "/notesSlide") {
						if strings.EqualFold(sr.TargetMode, "External") {
							return nil, fmt.Errorf("%w: external notesSlide relationship rejected", ErrZipSlip)
						}
						nt, nErr := resolveRelTarget(target, sr.Target)
						if nErr != nil {
							return nil, nErr
						}
						if z.hasEntry(nt) {
							ref.NotesPart = nt
							break
						}
					}
				}
			}
		}
		slides = append(slides, ref)
	}

	// Fallback if presentation has slides without sldIdLst.
	if len(slides) == 0 {
		type numberedSlide struct {
			num  int
			name string
		}
		var found []numberedSlide
		for _, f := range z.rc.File {
			if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
				numStr := strings.TrimSuffix(strings.TrimPrefix(f.Name, "ppt/slides/slide"), ".xml")
				if n, err := strconv.Atoi(numStr); err == nil {
					found = append(found, numberedSlide{num: n, name: f.Name})
				}
			}
		}
		sort.Slice(found, func(i, j int) bool { return found[i].num < found[j].num })
		for i, ns := range found {
			slides = append(slides, pptxSlideRef{
				Index:     i + 1,
				SlidePart: ns.name,
				RelsPart:  slideRelsPath(ns.name),
			})
		}
	}
	return slides, nil
}

type parsedPptxShape struct {
	PhType string
	Name   string
	Lines  []string
}

func parseDrawingParagraphs(data []byte) ([]string, error) {
	dec := newSafeXMLDecoder(data)
	var lines []string
	var cur strings.Builder
	inP := false
	inT := false
	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return nil, tErr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "p":
				inP = true
				cur.Reset()
			case "t":
				if inP {
					inT = true
				}
			case "br":
				if inP {
					cur.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "p":
				if inP {
					lines = append(lines, cur.String())
					inP = false
				}
			}
		case xml.CharData:
			if inP && inT {
				cur.Write(t)
			}
		}
	}
	return lines, nil
}

func parsePptxSlideXML(slideXML []byte) (title string, texts []string, tables [][][]string, shapeCount int, err error) {
	dec := newSafeXMLDecoder(slideXML)
	inSP := false
	spDepth := 0
	depth := 0
	var curPh string
	var curLines []string
	var curPara strings.Builder
	inTxBody := false
	inAP := false
	inAT := false

	inTbl := false
	var curTbl [][]string
	var curRow []string
	var curCellLines []string
	inTC := false
	inTCP := false
	inTCT := false
	var curTCPara strings.Builder

	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return "", nil, nil, 0, tErr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "sp":
				if !inSP {
					inSP = true
					spDepth = depth
					curPh = ""
					curLines = nil
					shapeCount++
				}
			case "ph":
				if inSP {
					for _, a := range t.Attr {
						if a.Name.Local == "type" {
							curPh = a.Value
						}
					}
				}
			case "txBody":
				if inSP {
					inTxBody = true
				}
			case "tbl":
				if !inTbl {
					inTbl = true
					curTbl = nil
					shapeCount++
				}
			case "tr":
				if inTbl {
					curRow = nil
				}
			case "tc":
				if inTbl {
					inTC = true
					curCellLines = nil
				}
			case "p":
				if inTxBody {
					inAP = true
					curPara.Reset()
				} else if inTC {
					inTCP = true
					curTCPara.Reset()
				}
			case "t":
				if inAP {
					inAT = true
				} else if inTCP {
					inTCT = true
				}
			case "br":
				if inAP {
					curPara.WriteByte('\n')
				} else if inTCP {
					curTCPara.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inAT = false
				inTCT = false
			case "p":
				if inAP {
					line := curPara.String()
					if line != "" {
						curLines = append(curLines, line)
					}
					inAP = false
				} else if inTCP {
					curCellLines = append(curCellLines, curTCPara.String())
					inTCP = false
				}
			case "tc":
				if inTC {
					curRow = append(curRow, strings.Join(curCellLines, "\n"))
					inTC = false
				}
			case "tr":
				if inTbl {
					curTbl = append(curTbl, curRow)
				}
			case "tbl":
				if inTbl {
					tables = append(tables, curTbl)
					inTbl = false
				}
			case "txBody":
				inTxBody = false
			case "sp":
				if inSP && depth == spDepth {
					joined := strings.Join(curLines, "\n")
					if joined != "" {
						if (curPh == "title" || curPh == "ctrTitle") && title == "" {
							title = joined
						} else if curPh != "sldNum" && curPh != "ftr" && curPh != "dt" {
							texts = append(texts, curLines...)
						}
					}
					inSP = false
				}
			}
			depth--
		case xml.CharData:
			if inAT {
				curPara.Write(t)
			} else if inTCT {
				curTCPara.Write(t)
			}
		}
	}
	if title == "" && len(texts) > 0 {
		title = texts[0]
		texts = texts[1:]
	}
	return title, texts, tables, shapeCount, nil
}

func parsePptxNotesXML(notesXML []byte) (string, error) {
	dec := newSafeXMLDecoder(notesXML)
	inSP := false
	spDepth := 0
	depth := 0
	curPh := ""
	inTxBody := false
	inAP := false
	inAT := false
	var curPara strings.Builder
	var curShapeLines []string
	var allLines []string

	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return "", tErr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "sp":
				if !inSP {
					inSP = true
					spDepth = depth
					curPh = ""
					curShapeLines = nil
				}
			case "ph":
				if inSP {
					for _, a := range t.Attr {
						if a.Name.Local == "type" {
							curPh = a.Value
						}
					}
				}
			case "txBody":
				if inSP {
					inTxBody = true
				}
			case "p":
				if inTxBody {
					inAP = true
					curPara.Reset()
				}
			case "t":
				if inAP {
					inAT = true
				}
			case "br":
				if inAP {
					curPara.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inAT = false
			case "p":
				if inAP {
					if s := curPara.String(); s != "" {
						curShapeLines = append(curShapeLines, s)
					}
					inAP = false
				}
			case "txBody":
				inTxBody = false
			case "sp":
				if inSP && depth == spDepth {
					if curPh != "sldNum" && curPh != "sldImg" && curPh != "hdr" && curPh != "ftr" && curPh != "dt" {
						allLines = append(allLines, curShapeLines...)
					}
					inSP = false
				}
			}
			depth--
		case xml.CharData:
			if inAT {
				curPara.Write(t)
			}
		}
	}
	return strings.Join(allLines, "\n"), nil
}

func inspectPptx(z *safeZipArchive) (*PptxInspectInfo, error) {
	refs, err := resolvePptxSlides(z)
	if err != nil {
		return nil, err
	}
	out := &PptxInspectInfo{
		SlideCount: len(refs),
		Slides:     make([]PptxSlideSummary, 0, len(refs)),
	}
	for _, sr := range refs {
		sum := PptxSlideSummary{
			Index:    sr.Index,
			HasNotes: sr.NotesPart != "",
		}
		if sr.SlidePart != "" && z.hasEntry(sr.SlidePart) {
			slideXML, err := z.readXMLPart(sr.SlidePart)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", sr.SlidePart, err)
			}
			title, texts, _, shapeCount, err := parsePptxSlideXML(slideXML)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", sr.SlidePart, err)
			}
			sum.Title = policy.TruncateUTF8Bytes(strings.TrimSpace(title), 160, "...")
			sum.ShapeCount = shapeCount
			if len(texts) > 0 {
				sum.TextPreview = policy.TruncateUTF8Bytes(strings.Join(texts, " | "), 200, "...")
			}
		}
		out.Slides = append(out.Slides, sum)
	}
	return out, nil
}

func readPptx(z *safeZipArchive, slideIndex, startIdx, endIdx int, includeNotes bool, maxBytes int) (*PptxReadData, string, bool, error) {
	refs, err := resolvePptxSlides(z)
	if err != nil {
		return nil, "", false, err
	}
	if len(refs) == 0 {
		return &PptxReadData{TotalSlides: 0, Slides: []PptxSlide{}}, "", false, nil
	}

	sStart, sEnd := 1, len(refs)
	if slideIndex > 0 {
		if slideIndex > len(refs) {
			return nil, "", false, fmt.Errorf("slide_index %d out of range (presentation has %d slides)", slideIndex, len(refs))
		}
		sStart, sEnd = slideIndex, slideIndex
	} else {
		if startIdx > 0 {
			sStart = startIdx
		}
		if endIdx > 0 && endIdx < sEnd {
			sEnd = endIdx
		}
		if sStart > len(refs) || sEnd < sStart {
			return nil, "", false, fmt.Errorf("slide range %d..%d out of bounds (presentation has %d slides)", sStart, sEnd, len(refs))
		}
	}

	data := &PptxReadData{
		TotalSlides: len(refs),
		Slides:      make([]PptxSlide, 0, sEnd-sStart+1),
	}
	var plain strings.Builder
	rem := maxBytes
	truncated := sEnd < len(refs)

	takeBounded := func(s string) (string, bool) {
		if maxBytes <= 0 {
			return s, false
		}
		if rem <= 0 {
			truncated = true
			return "", true
		}
		if len(s) > rem {
			out := policy.TruncateUTF8Bytes(s, rem, "...(truncated)")
			rem = 0
			truncated = true
			return out, true
		}
		rem -= len(s) + 1
		return s, false
	}

	for _, sr := range refs[sStart-1 : sEnd] {
		if maxBytes > 0 && rem <= 0 {
			truncated = true
			break
		}
		rawSlide := PptxSlide{Index: sr.Index}
		if sr.SlidePart != "" && z.hasEntry(sr.SlidePart) {
			slideXML, err := z.readXMLPart(sr.SlidePart)
			if err != nil {
				return nil, "", false, err
			}
			title, texts, tables, _, err := parsePptxSlideXML(slideXML)
			if err != nil {
				return nil, "", false, err
			}
			rawSlide.Title = title
			rawSlide.Texts = texts
			rawSlide.Tables = tables
		}
		if includeNotes && sr.NotesPart != "" && z.hasEntry(sr.NotesPart) {
			notesXML, err := z.readXMLPart(sr.NotesPart)
			if err != nil {
				return nil, "", false, err
			}
			notes, err := parsePptxNotesXML(notesXML)
			if err != nil {
				return nil, "", false, err
			}
			rawSlide.Notes = notes
		}

		slide := PptxSlide{Index: rawSlide.Index}
		hitCap := false
		if rawSlide.Title != "" {
			slide.Title, hitCap = takeBounded(rawSlide.Title)
		}
		if !hitCap {
			for _, line := range rawSlide.Texts {
				bLine, capped := takeBounded(line)
				if bLine != "" || !capped {
					slide.Texts = append(slide.Texts, bLine)
				}
				if capped {
					hitCap = true
					break
				}
			}
		}
		if !hitCap {
			for _, tbl := range rawSlide.Tables {
				var bTbl [][]string
				for _, row := range tbl {
					var bRow []string
					for _, cell := range row {
						bCell, capped := takeBounded(cell)
						if bCell != "" || !capped {
							bRow = append(bRow, bCell)
						}
						if capped {
							hitCap = true
							break
						}
					}
					if len(bRow) > 0 {
						bTbl = append(bTbl, bRow)
					}
					if hitCap {
						break
					}
				}
				if len(bTbl) > 0 {
					slide.Tables = append(slide.Tables, bTbl)
				}
				if hitCap {
					break
				}
			}
		}
		if !hitCap && rawSlide.Notes != "" {
			slide.Notes, hitCap = takeBounded(rawSlide.Notes)
		}

		data.Slides = append(data.Slides, slide)
		var slideBlock strings.Builder
		fmt.Fprintf(&slideBlock, "Slide %d", slide.Index)
		if slide.Title != "" {
			slideBlock.WriteString(": ")
			slideBlock.WriteString(slide.Title)
		}
		for _, line := range slide.Texts {
			slideBlock.WriteByte('\n')
			slideBlock.WriteString(line)
		}
		if slide.Notes != "" {
			slideBlock.WriteString("\n[Notes] ")
			slideBlock.WriteString(slide.Notes)
		}
		if plain.Len() > 0 {
			plain.WriteString("\n\n")
		}
		plain.WriteString(slideBlock.String())
		if hitCap {
			break
		}
	}

	plainText := plain.String()
	if maxBytes > 0 && len(plainText) > maxBytes {
		plainText = policy.TruncateUTF8Bytes(plainText, maxBytes, "...(truncated)")
		truncated = true
	}
	return data, plainText, truncated, nil
}

func buildDrawingTxBodyXML(lines []string, explicitRTL *bool) string {
	var b strings.Builder
	b.WriteString(`<p:txBody><a:bodyPr/><a:lstStyle/>`)
	if len(lines) == 0 {
		lines = []string{""}
	}
	for _, line := range lines {
		rtl := effectiveRTL(explicitRTL, line)
		lang := "en-US"
		if rtl {
			lang = "ar-SA"
		}
		b.WriteString(`<a:p>`)
		if rtl {
			b.WriteString(`<a:pPr rtl="1"/>`)
		}
		if line != "" {
			parts := strings.Split(line, "\n")
			for i, seg := range parts {
				if i > 0 {
					b.WriteString(`<a:br/>`)
				}
				b.WriteString(`<a:r><a:rPr lang="`)
				b.WriteString(lang)
				b.WriteString(`" dirty="0"/><a:t>`)
				b.WriteString(xmlEscapeText(seg))
				b.WriteString(`</a:t></a:r>`)
			}
		}
		b.WriteString(`<a:endParaRPr lang="`)
		b.WriteString(lang)
		b.WriteString(`"/></a:p>`)
	}
	b.WriteString(`</p:txBody>`)
	return b.String()
}

func buildPptxTitleShapeXML(id int, title string, explicitRTL *bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Title 1"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr>`, id)
	b.WriteString(`<p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="11277600" cy="1143000"/></a:xfrm></p:spPr>`)
	b.WriteString(buildDrawingTxBodyXML([]string{title}, explicitRTL))
	b.WriteString(`</p:sp>`)
	return b.String()
}

func buildPptxBodyShapeXML(id int, lines []string, explicitRTL *bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Content Placeholder 2"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr>`, id)
	b.WriteString(`<p:spPr><a:xfrm><a:off x="457200" y="1600200"/><a:ext cx="11277600" cy="4525963"/></a:xfrm></p:spPr>`)
	b.WriteString(buildDrawingTxBodyXML(lines, explicitRTL))
	b.WriteString(`</p:sp>`)
	return b.String()
}

func buildPptxSlideXML(title string, body []string, explicitRTL *bool) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" `)
	b.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" `)
	b.WriteString(`xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">`)
	b.WriteString(`<p:cSld><p:spTree>`)
	b.WriteString(`<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>`)
	b.WriteString(`<p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`)
	b.WriteString(buildPptxTitleShapeXML(2, title, explicitRTL))
	if len(body) > 0 {
		b.WriteString(buildPptxBodyShapeXML(3, body, explicitRTL))
	}
	b.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	return []byte(b.String())
}

func buildPptxSlideRelsXML(layoutTarget, notesTarget string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	b.WriteString(fmt.Sprintf(`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="%s"/>`, xmlEscapeAttr(layoutTarget)))
	if notesTarget != "" {
		b.WriteString(fmt.Sprintf(`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="%s"/>`, xmlEscapeAttr(notesTarget)))
	}
	b.WriteString(`</Relationships>`)
	return []byte(b.String())
}

func buildPptxNotesXML(notes string, explicitRTL *bool) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<p:notes xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" `)
	b.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" `)
	b.WriteString(`xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">`)
	b.WriteString(`<p:cSld><p:spTree>`)
	b.WriteString(`<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>`)
	b.WriteString(`<p:grpSpPr/>`)
	b.WriteString(`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Notes Placeholder 1"/><p:cNvSpPr/><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr/>`)
	b.WriteString(buildDrawingTxBodyXML(strings.Split(notes, "\n"), explicitRTL))
	b.WriteString(`</p:sp></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>`)
	return []byte(b.String())
}

func buildPptxNotesRelsXML(slideTarget string) []byte {
	return []byte(fmt.Sprintf(
		`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`+
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="%s"/>`+
			`</Relationships>`,
		xmlEscapeAttr(slideTarget),
	))
}

func createPptx(absPath string, in officeCreateInput) (int, string, error) {
	if !in.Overwrite {
		if _, err := os.Stat(absPath); err == nil {
			return 0, "", fmt.Errorf("file %q already exists (set overwrite=true to replace)", absPath)
		}
	}

	slides := in.Slides
	if len(slides) == 0 {
		slides = []PptxSlideInput{{Title: in.Title}}
	}

	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>`)
	ct.WriteString(`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>`)
	ct.WriteString(`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>`)
	ct.WriteString(`<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)

	var pres strings.Builder
	pres.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	pres.WriteString(`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" `)
	pres.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" `)
	pres.WriteString(`xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">`)
	pres.WriteString(`<p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>`)
	pres.WriteString(`<p:sldIdLst>`)

	var presRels strings.Builder
	presRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	presRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	presRels.WriteString(`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>`)
	presRels.WriteString(`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="theme/theme1.xml"/>`)

	var slideParts []zipPart
	for i, s := range slides {
		num := i + 1
		rID := fmt.Sprintf("rId%d", num+2)
		sldID := 256 + i
		slidePart := fmt.Sprintf("ppt/slides/slide%d.xml", num)
		slideRels := fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", num)

		ct.WriteString(fmt.Sprintf(`<Override PartName="/%s" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, slidePart))
		pres.WriteString(fmt.Sprintf(`<p:sldId id="%d" r:id="%s"/>`, sldID, rID))
		presRels.WriteString(fmt.Sprintf(`<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, rID, num))

		notesTarget := ""
		if strings.TrimSpace(s.Notes) != "" {
			notesPart := fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", num)
			notesRels := fmt.Sprintf("ppt/notesSlides/_rels/notesSlide%d.xml.rels", num)
			notesTarget = fmt.Sprintf("../notesSlides/notesSlide%d.xml", num)
			ct.WriteString(fmt.Sprintf(`<Override PartName="/%s" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"/>`, notesPart))
			notesXML := buildPptxNotesXML(s.Notes, in.RTL)
			if err := validateXMLSafe(notesXML, defaultZipLimits.MaxXMLDepth); err != nil {
				return 0, "", err
			}
			slideParts = append(slideParts,
				zipPart{Name: notesPart, Data: notesXML},
				zipPart{Name: notesRels, Data: buildPptxNotesRelsXML(fmt.Sprintf("../slides/slide%d.xml", num))},
			)
		}

		slideXML := buildPptxSlideXML(s.Title, s.Body, in.RTL)
		if err := validateXMLSafe(slideXML, defaultZipLimits.MaxXMLDepth); err != nil {
			return 0, "", err
		}
		slideParts = append(slideParts,
			zipPart{Name: slidePart, Data: slideXML},
			zipPart{Name: slideRels, Data: buildPptxSlideRelsXML("../slideLayouts/slideLayout1.xml", notesTarget)},
		)
	}

	ct.WriteString(`</Types>`)
	pres.WriteString(`</p:sldIdLst><p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`)
	presRels.WriteString(`</Relationships>`)

	allParts := []zipPart{
		{Name: "[Content_Types].xml", Data: []byte(ct.String())},
		{Name: "_rels/.rels", Data: []byte(pptxRootRelsXML)},
		{Name: "docProps/core.xml", Data: buildCorePropsXML(in.Title)},
		{Name: "ppt/presentation.xml", Data: []byte(pres.String())},
		{Name: "ppt/_rels/presentation.xml.rels", Data: []byte(presRels.String())},
		{Name: "ppt/theme/theme1.xml", Data: []byte(pptxThemeXML)},
		{Name: "ppt/slideMasters/slideMaster1.xml", Data: []byte(pptxSlideMasterXML)},
		{Name: "ppt/slideMasters/_rels/slideMaster1.xml.rels", Data: []byte(pptxSlideMasterRelsXML)},
		{Name: "ppt/slideLayouts/slideLayout1.xml", Data: []byte(pptxSlideLayoutXML)},
		{Name: "ppt/slideLayouts/_rels/slideLayout1.xml.rels", Data: []byte(pptxSlideLayoutRelsXML)},
	}
	allParts = append(allParts, slideParts...)

	archiveBytes, err := buildZipArchive(allParts)
	if err != nil {
		return 0, "", err
	}
	if err := atomicWriteFile(absPath, archiveBytes, 0o644); err != nil {
		return 0, "", err
	}
	return len(archiveBytes), fmt.Sprintf("created pptx with %d slide(s)", len(slides)), nil
}

func shapePhType(shapeXML []byte) string {
	dec := newSafeXMLDecoder(shapeXML)
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "ph" {
			for _, a := range se.Attr {
				if a.Name.Local == "type" {
					return a.Value
				}
			}
			return "body"
		}
	}
}

func maxShapeIDInTree(spTreeChildren []xmlChildElement) int {
	maxID := 2
	for _, ch := range spTreeChildren {
		dec := newSafeXMLDecoder(ch.Raw)
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "cNvPr" {
				for _, a := range se.Attr {
					if a.Name.Local == "id" {
						if n, nErr := strconv.Atoi(a.Value); nErr == nil && n > maxID {
							maxID = n
						}
					}
				}
				break
			}
		}
	}
	return maxID
}

func replaceShapeTxBody(shapeXML []byte, lines []string, explicitRTL *bool) ([]byte, error) {
	txSpan, _, _, _, _, err := scanDirectChildren(shapeXML, "txBody")
	if err != nil {
		return nil, err
	}
	rep := buildDrawingTxBodyXML(lines, explicitRTL)
	var out bytes.Buffer
	out.Write(shapeXML[:txSpan.Start])
	out.WriteString(rep)
	out.Write(shapeXML[txSpan.End:])
	return out.Bytes(), nil
}

func editPptx(absPath string, in officeEditInput, limits zipLimits) (int, int, string, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return 0, 0, "", err
	}
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = fs.FileMode(0o644)
	}

	z, err := openSafeZip(absPath, limits)
	if err != nil {
		return 0, 0, "", err
	}
	defer z.Close()

	slides, err := resolvePptxSlides(z)
	if err != nil {
		return 0, 0, "", err
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	replacements := map[string][]byte{}
	additions := map[string][]byte{}
	changed := 0
	detail := ""

	switch action {
	case "append_slide":
		presXML, err := z.readXMLPart("ppt/presentation.xml")
		if err != nil {
			return 0, 0, "", err
		}
		presRelsXML, err := z.readXMLPart("ppt/_rels/presentation.xml.rels")
		if err != nil {
			return 0, 0, "", err
		}
		ctXML, err := z.readXMLPart("[Content_Types].xml")
		if err != nil {
			return 0, 0, "", err
		}
		rels, err := parseRelationships(presRelsXML)
		if err != nil {
			return 0, 0, "", err
		}
		rID := nextRelID(rels)

		maxSlideID := 255
		for _, s := range slides {
			if s.SlideID > maxSlideID {
				maxSlideID = s.SlideID
			}
		}
		nextNum := len(slides) + 1
		for z.hasEntry(fmt.Sprintf("ppt/slides/slide%d.xml", nextNum)) {
			nextNum++
		}
		slidePart := fmt.Sprintf("ppt/slides/slide%d.xml", nextNum)
		slideRels := fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", nextNum)
		slideRelTarget := fmt.Sprintf("slides/slide%d.xml", nextNum)

		// Detect slideLayout target from existing archive.
		layoutTarget := "../slideLayouts/slideLayout1.xml"
		for _, f := range z.rc.File {
			if strings.HasPrefix(f.Name, "ppt/slideLayouts/slideLayout") && strings.HasSuffix(f.Name, ".xml") {
				layoutTarget = "../slideLayouts/" + path.Base(f.Name)
				break
			}
		}

		bodyLines := in.Body
		if len(bodyLines) == 0 && in.Text != "" {
			bodyLines = strings.Split(in.Text, "\n")
		}
		slideXML := buildPptxSlideXML(in.Title, bodyLines, in.RTL)

		updatedCT, err := ensureContentTypeOverride(ctXML, "/"+slidePart, "application/vnd.openxmlformats-officedocument.presentationml.slide+xml")
		if err != nil {
			return 0, 0, "", err
		}

		notesTarget := ""
		if strings.TrimSpace(in.Notes) != "" {
			notesNum := nextNum
			for z.hasEntry(fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", notesNum)) {
				notesNum++
			}
			notesPart := fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", notesNum)
			notesRels := fmt.Sprintf("ppt/notesSlides/_rels/notesSlide%d.xml.rels", notesNum)
			notesTarget = fmt.Sprintf("../notesSlides/notesSlide%d.xml", notesNum)
			notesXML := buildPptxNotesXML(in.Notes, in.RTL)
			if err := validateXMLSafe(notesXML, limits.MaxXMLDepth); err != nil {
				return 0, 0, "", err
			}
			updatedCT, err = ensureContentTypeOverride(updatedCT, "/"+notesPart, "application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml")
			if err != nil {
				return 0, 0, "", err
			}
			additions[notesPart] = notesXML
			additions[notesRels] = buildPptxNotesRelsXML(fmt.Sprintf("../slides/slide%d.xml", nextNum))
		}

		sldSnippet := fmt.Sprintf(`<p:sldId id="%d" r:id="%s"/>`, maxSlideID+1, rID)
		updatedPres, err := insertIntoContainer(presXML, "sldIdLst", sldSnippet)
		if err != nil {
			// If presentation had no <p:sldIdLst> at all, insert one before </p:presentation>.
			updatedPres, err = insertIntoContainer(presXML, "presentation", `<p:sldIdLst>`+sldSnippet+`</p:sldIdLst>`)
			if err != nil {
				return 0, 0, "", err
			}
		}
		updatedRels, err := appendRelationship(presRelsXML, rID, "http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide", slideRelTarget)
		if err != nil {
			return 0, 0, "", err
		}

		for name, xmlData := range map[string][]byte{
			"ppt/presentation.xml":            updatedPres,
			"ppt/_rels/presentation.xml.rels": updatedRels,
			"[Content_Types].xml":             updatedCT,
			slidePart:                         slideXML,
		} {
			if err := validateXMLSafe(xmlData, limits.MaxXMLDepth); err != nil {
				return 0, 0, "", fmt.Errorf("generated invalid %s: %w", name, err)
			}
		}

		replacements["ppt/presentation.xml"] = updatedPres
		replacements["ppt/_rels/presentation.xml.rels"] = updatedRels
		replacements["[Content_Types].xml"] = updatedCT
		additions[slidePart] = slideXML
		additions[slideRels] = buildPptxSlideRelsXML(layoutTarget, notesTarget)
		changed = 1
		detail = fmt.Sprintf("appended slide %d", len(slides)+1)

	case "update_slide":
		if in.SlideIndex <= 0 || in.SlideIndex > len(slides) {
			return 0, 0, "", fmt.Errorf("slide_index %d out of range (presentation has %d slides)", in.SlideIndex, len(slides))
		}
		hasTitle := in.Title != ""
		bodyLines := in.Body
		if len(bodyLines) == 0 && in.Text != "" {
			bodyLines = strings.Split(in.Text, "\n")
		}
		hasBody := len(bodyLines) > 0
		hasReplace := in.OldText != ""
		hasNotes := in.Notes != ""
		if !hasTitle && !hasBody && !hasReplace && !hasNotes {
			return 0, 0, "", errors.New("update_slide requires at least one of title, body, text, old_text, or notes")
		}

		sr := slides[in.SlideIndex-1]
		slideXML, err := z.readXMLPart(sr.SlidePart)
		if err != nil {
			return 0, 0, "", err
		}

		updatedSlide := slideXML
		if hasTitle || hasBody || hasReplace {
			_, closeStart, selfClosing, _, spChildren, err := scanDirectChildren(updatedSlide, "spTree")
			if err != nil {
				return 0, 0, "", fmt.Errorf("parse slide spTree: %w", err)
			}
			if selfClosing {
				return 0, 0, "", errors.New("slide spTree is empty/self-closing")
			}

			type splice struct {
				span xmlSpan
				rep  []byte
			}
			var splices []splice
			titleUpdated := false
			bodyUpdated := false
			replaceHits := 0
			maxID := maxShapeIDInTree(spChildren)

			for _, ch := range spChildren {
				if ch.LocalName != "sp" {
					continue
				}
				ph := shapePhType(ch.Raw)
				if hasTitle && !titleUpdated && (ph == "title" || ph == "ctrTitle") {
					rep, rErr := replaceShapeTxBody(ch.Raw, []string{in.Title}, in.RTL)
					if rErr == nil {
						splices = append(splices, splice{span: ch.Span, rep: rep})
						titleUpdated = true
						changed++
						continue
					}
				}
				if hasBody && !bodyUpdated && ph != "title" && ph != "ctrTitle" && ph != "sldNum" && ph != "ftr" && ph != "dt" {
					rep, rErr := replaceShapeTxBody(ch.Raw, bodyLines, in.RTL)
					if rErr == nil {
						splices = append(splices, splice{span: ch.Span, rep: rep})
						bodyUpdated = true
						changed++
						continue
					}
				}
				if hasReplace {
					lines, pErr := parseDrawingParagraphs(ch.Raw)
					if pErr != nil {
						return 0, 0, "", pErr
					}
					hitsHere := 0
					nextLines := make([]string, len(lines))
					for i, l := range lines {
						c := strings.Count(l, in.OldText)
						hitsHere += c
						if c > 0 {
							if in.ReplaceAll {
								nextLines[i] = strings.ReplaceAll(l, in.OldText, in.NewText)
							} else if replaceHits == 0 {
								nextLines[i] = strings.Replace(l, in.OldText, in.NewText, 1)
							} else {
								nextLines[i] = l
							}
						} else {
							nextLines[i] = l
						}
					}
					if hitsHere > 0 {
						replaceHits += hitsHere
						if replaceHits > 1 && !in.ReplaceAll {
							return 0, 0, "", fmt.Errorf("old_text matched %d times on slide %d; set replace_all=true to replace all", replaceHits, in.SlideIndex)
						}
						rep, rErr := replaceShapeTxBody(ch.Raw, nextLines, in.RTL)
						if rErr == nil {
							splices = append(splices, splice{span: ch.Span, rep: rep})
						}
					}
				}
			}
			if hasReplace && replaceHits == 0 {
				return 0, 0, "", fmt.Errorf("old_text not found on slide %d", in.SlideIndex)
			}
			if hasReplace {
				if in.ReplaceAll {
					changed += replaceHits
				} else {
					changed++
				}
			}

			var extraShapes strings.Builder
			if hasTitle && !titleUpdated {
				maxID++
				extraShapes.WriteString(buildPptxTitleShapeXML(maxID, in.Title, in.RTL))
				changed++
			}
			if hasBody && !bodyUpdated {
				maxID++
				extraShapes.WriteString(buildPptxBodyShapeXML(maxID, bodyLines, in.RTL))
				changed++
			}

			sort.Slice(splices, func(i, j int) bool { return splices[i].span.Start < splices[j].span.Start })
			var out bytes.Buffer
			cursor := 0
			for _, sp := range splices {
				out.Write(updatedSlide[cursor:sp.span.Start])
				out.Write(sp.rep)
				cursor = sp.span.End
			}
			out.Write(updatedSlide[cursor:closeStart])
			out.WriteString(extraShapes.String())
			out.Write(updatedSlide[closeStart:])
			updatedSlide = out.Bytes()

			if err := validateXMLSafe(updatedSlide, limits.MaxXMLDepth); err != nil {
				return 0, 0, "", fmt.Errorf("generated invalid slide XML: %w", err)
			}
			replacements[sr.SlidePart] = updatedSlide
		}

		if hasNotes {
			notesXML := buildPptxNotesXML(in.Notes, in.RTL)
			if err := validateXMLSafe(notesXML, limits.MaxXMLDepth); err != nil {
				return 0, 0, "", err
			}
			if sr.NotesPart != "" {
				replacements[sr.NotesPart] = notesXML
			} else {
				notesNum := in.SlideIndex
				for z.hasEntry(fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", notesNum)) {
					notesNum++
				}
				notesPart := fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", notesNum)
				notesRels := fmt.Sprintf("ppt/notesSlides/_rels/notesSlide%d.xml.rels", notesNum)
				notesRelTarget := fmt.Sprintf("../notesSlides/notesSlide%d.xml", notesNum)

				ctXML, err := z.readXMLPart("[Content_Types].xml")
				if err != nil {
					return 0, 0, "", err
				}
				updatedCT, err := ensureContentTypeOverride(ctXML, "/"+notesPart, "application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml")
				if err != nil {
					return 0, 0, "", err
				}
				replacements["[Content_Types].xml"] = updatedCT

				if z.hasEntry(sr.RelsPart) {
					sRelsXML, err := z.readXMLPart(sr.RelsPart)
					if err != nil {
						return 0, 0, "", err
					}
					sRels, err := parseRelationships(sRelsXML)
					if err != nil {
						return 0, 0, "", err
					}
					rID := nextRelID(sRels)
					updatedSRels, err := appendRelationship(sRelsXML, rID, "http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide", notesRelTarget)
					if err != nil {
						return 0, 0, "", err
					}
					replacements[sr.RelsPart] = updatedSRels
				} else {
					additions[sr.RelsPart] = buildPptxSlideRelsXML("../slideLayouts/slideLayout1.xml", notesRelTarget)
				}
				additions[notesPart] = notesXML
				additions[notesRels] = buildPptxNotesRelsXML("../slides/" + path.Base(sr.SlidePart))
			}
			changed++
		}
		detail = fmt.Sprintf("updated slide %d", in.SlideIndex)

	default:
		return 0, 0, "", fmt.Errorf("unsupported pptx edit action %q: expected append_slide or update_slide", in.Action)
	}

	archiveBytes, err := rewriteZipArchive(z, replacements, additions)
	if err != nil {
		return 0, 0, "", err
	}
	if err := z.Close(); err != nil {
		return 0, 0, "", err
	}
	if err := atomicWriteFile(absPath, archiveBytes, perm); err != nil {
		return 0, 0, "", err
	}
	return len(archiveBytes), changed, detail, nil
}

const pptxRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
	`</Relationships>`

const pptxSlideMasterXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<p:sldMaster xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" ` +
	`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" ` +
	`xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
	`<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld>` +
	`<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>` +
	`<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst>` +
	`</p:sldMaster>`

const pptxSlideMasterRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="../theme/theme1.xml"/>` +
	`</Relationships>`

const pptxSlideLayoutXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" ` +
	`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" ` +
	`xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" type="obj">` +
	`<p:cSld name="Title and Content"><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld>` +
	`<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`

const pptxSlideLayoutRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="../slideMasters/slideMaster1.xml"/>` +
	`</Relationships>`

const pptxThemeXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Office Theme">` +
	`<a:themeElements>` +
	`<a:clrScheme name="Office">` +
	`<a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1>` +
	`<a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1>` +
	`<a:dk2><a:srgbClr val="1F497D"/></a:dk2>` +
	`<a:lt2><a:srgbClr val="EEECE1"/></a:lt2>` +
	`<a:accent1><a:srgbClr val="4F81BD"/></a:accent1>` +
	`<a:accent2><a:srgbClr val="C0504D"/></a:accent2>` +
	`<a:accent3><a:srgbClr val="9BBB59"/></a:accent3>` +
	`<a:accent4><a:srgbClr val="8064A2"/></a:accent4>` +
	`<a:accent5><a:srgbClr val="4BACC6"/></a:accent5>` +
	`<a:accent6><a:srgbClr val="F79646"/></a:accent6>` +
	`<a:hlink><a:srgbClr val="0000FF"/></a:hlink>` +
	`<a:folHlink><a:srgbClr val="800080"/></a:folHlink>` +
	`</a:clrScheme>` +
	`<a:fontScheme name="Office">` +
	`<a:majorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont>` +
	`<a:minorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont>` +
	`</a:fontScheme>` +
	`<a:fmtScheme name="Office">` +
	`<a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst>` +
	`<a:lnStyleLst><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="25400"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="38100"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst>` +
	`<a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst>` +
	`<a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst>` +
	`</a:fmtScheme>` +
	`</a:themeElements></a:theme>`
