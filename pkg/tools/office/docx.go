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
	"strconv"
	"strings"

	"github.com/midhatn/harmony_mcp/internal/policy"
)

// DocxHeading describes a heading paragraph discovered during office_inspect.
type DocxHeading struct {
	Index int    `json:"index"`
	Level int    `json:"level"`
	Style string `json:"style"`
	Text  string `json:"text"`
}

// DocxTableSummary summarizes a table in a Word document.
type DocxTableSummary struct {
	Index         int      `json:"index"`
	Rows          int      `json:"rows"`
	Cols          int      `json:"cols"`
	HeaderPreview []string `json:"header_preview,omitempty"`
}

// DocxInspectInfo summarizes the structure of a .docx file.
type DocxInspectInfo struct {
	ParagraphCount int                `json:"paragraph_count"`
	WordCount      int                `json:"word_count"`
	TableCount     int                `json:"table_count"`
	HasRTL         bool               `json:"has_rtl,omitempty"`
	Headings       []DocxHeading      `json:"headings,omitempty"`
	Tables         []DocxTableSummary `json:"tables,omitempty"`
}

// DocxParagraph represents a top-level paragraph extracted from word/document.xml.
type DocxParagraph struct {
	Index int    `json:"index"`
	Style string `json:"style,omitempty"`
	Text  string `json:"text"`
	RTL   bool   `json:"rtl,omitempty"`
}

// DocxTable represents a table extracted from word/document.xml.
type DocxTable struct {
	Index int        `json:"index"`
	Rows  [][]string `json:"rows"`
}

// DocxReadData holds paragraphs and tables returned by office_read on a .docx file.
type DocxReadData struct {
	TotalParagraphs int             `json:"total_paragraphs"`
	Paragraphs      []DocxParagraph `json:"paragraphs,omitempty"`
	Tables          []DocxTable     `json:"tables,omitempty"`
}

// DocxBlockInput defines a paragraph block with optional style for office_create.
type DocxBlockInput struct {
	Text  string `json:"text" jsonschema:"Paragraph text content"`
	Style string `json:"style,omitempty" jsonschema:"Optional Word style such as Heading1, Heading2, Heading3, Title, or Normal"`
}

func docxHeadingLevel(style string) int {
	s := strings.ToLower(strings.TrimSpace(style))
	if s == "" {
		return 0
	}
	if s == "title" {
		return 1
	}
	if s == "subtitle" {
		return 2
	}
	if strings.HasPrefix(s, "heading") {
		rest := strings.TrimSpace(strings.TrimPrefix(s, "heading"))
		if n, err := strconv.Atoi(rest); err == nil && n >= 1 && n <= 9 {
			return n
		}
		return 1
	}
	return 0
}

func parseDocxParagraphXML(pXML []byte) (style string, text string, rtl bool, err error) {
	dec := newSafeXMLDecoder(pXML)
	var sb strings.Builder
	inDel := 0
	inInstr := 0
	inText := false
	inPPr := 0
	for {
		tok, tErr := dec.Token()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return "", "", false, tErr
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "pPr":
				inPPr++
			case "pStyle":
				if inPPr > 0 {
					for _, a := range t.Attr {
						if a.Name.Local == "val" {
							style = a.Value
						}
					}
				}
			case "bidi":
				if inPPr > 0 {
					off := false
					for _, a := range t.Attr {
						if a.Name.Local == "val" && (a.Value == "0" || strings.EqualFold(a.Value, "false")) {
							off = true
						}
					}
					if !off {
						rtl = true
					}
				}
			case "del":
				inDel++
			case "instrText":
				inInstr++
			case "t":
				if inDel == 0 && inInstr == 0 {
					inText = true
				}
			case "tab":
				if inDel == 0 && inInstr == 0 {
					sb.WriteByte('\t')
				}
			case "br", "cr":
				if inDel == 0 && inInstr == 0 {
					sb.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "pPr":
				if inPPr > 0 {
					inPPr--
				}
			case "del":
				if inDel > 0 {
					inDel--
				}
			case "instrText":
				if inInstr > 0 {
					inInstr--
				}
			case "t":
				inText = false
			}
		case xml.CharData:
			if inText && inDel == 0 && inInstr == 0 {
				sb.Write(t)
			}
		}
	}
	return style, sb.String(), rtl, nil
}

func parseDocxTableXML(tblXML []byte) ([][]string, error) {
	_, _, _, _, trChildren, err := scanDirectChildren(tblXML, "tbl")
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for _, tr := range trChildren {
		if tr.LocalName != "tr" {
			continue
		}
		_, _, _, _, tcChildren, err := scanDirectChildren(tr.Raw, "tr")
		if err != nil {
			return nil, err
		}
		var row []string
		for _, tc := range tcChildren {
			if tc.LocalName != "tc" {
				continue
			}
			_, _, _, _, cellChildren, err := scanDirectChildren(tc.Raw, "tc")
			if err != nil {
				return nil, err
			}
			var parts []string
			for _, cc := range cellChildren {
				if cc.LocalName == "p" {
					_, txt, _, pErr := parseDocxParagraphXML(cc.Raw)
					if pErr != nil {
						return nil, pErr
					}
					parts = append(parts, txt)
				}
			}
			row = append(row, strings.Join(parts, "\n"))
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func inspectDocx(z *safeZipArchive) (*DocxInspectInfo, error) {
	docXML, err := z.readXMLPart("word/document.xml")
	if err != nil {
		return nil, fmt.Errorf("read word/document.xml: %w", err)
	}
	_, _, _, _, children, err := scanDirectChildren(docXML, "body")
	if err != nil {
		return nil, fmt.Errorf("parse word/document.xml body: %w", err)
	}

	info := &DocxInspectInfo{}
	pIdx := 0
	tIdx := 0
	for _, ch := range children {
		switch ch.LocalName {
		case "p":
			pIdx++
			style, txt, rtl, err := parseDocxParagraphXML(ch.Raw)
			if err != nil {
				return nil, err
			}
			info.ParagraphCount++
			if rtl {
				info.HasRTL = true
			}
			info.WordCount += len(strings.Fields(txt))
			if lvl := docxHeadingLevel(style); lvl > 0 && strings.TrimSpace(txt) != "" {
				info.Headings = append(info.Headings, DocxHeading{
					Index: pIdx,
					Level: lvl,
					Style: style,
					Text:  policy.TruncateUTF8Bytes(strings.TrimSpace(txt), 200, "..."),
				})
			}
		case "tbl":
			tIdx++
			rows, err := parseDocxTableXML(ch.Raw)
			if err != nil {
				return nil, err
			}
			maxCols := 0
			for _, r := range rows {
				if len(r) > maxCols {
					maxCols = len(r)
				}
				for _, c := range r {
					info.WordCount += len(strings.Fields(c))
				}
			}
			var hdr []string
			if len(rows) > 0 {
				limit := min(len(rows[0]), 12)
				hdr = make([]string, limit)
				for i := 0; i < limit; i++ {
					hdr[i] = policy.TruncateUTF8Bytes(strings.TrimSpace(rows[0][i]), 80, "...")
				}
			}
			info.TableCount++
			info.Tables = append(info.Tables, DocxTableSummary{
				Index:         tIdx,
				Rows:          len(rows),
				Cols:          maxCols,
				HeaderPreview: hdr,
			})
		}
	}
	return info, nil
}

func readDocx(z *safeZipArchive, startIdx, endIdx, maxBytes int) (*DocxReadData, string, bool, error) {
	docXML, err := z.readXMLPart("word/document.xml")
	if err != nil {
		return nil, "", false, fmt.Errorf("read word/document.xml: %w", err)
	}
	_, _, _, _, children, err := scanDirectChildren(docXML, "body")
	if err != nil {
		return nil, "", false, fmt.Errorf("parse word/document.xml body: %w", err)
	}

	var allParas []DocxParagraph
	var allTables []DocxTable
	pIdx := 0
	tIdx := 0
	for _, ch := range children {
		switch ch.LocalName {
		case "p":
			pIdx++
			style, txt, rtl, err := parseDocxParagraphXML(ch.Raw)
			if err != nil {
				return nil, "", false, err
			}
			allParas = append(allParas, DocxParagraph{
				Index: pIdx,
				Style: style,
				Text:  txt,
				RTL:   rtl,
			})
		case "tbl":
			tIdx++
			rows, err := parseDocxTableXML(ch.Raw)
			if err != nil {
				return nil, "", false, err
			}
			allTables = append(allTables, DocxTable{
				Index: tIdx,
				Rows:  rows,
			})
		}
	}

	if startIdx <= 0 {
		startIdx = 1
	}
	if endIdx <= 0 || endIdx > len(allParas) {
		endIdx = len(allParas)
	}
	if startIdx > endIdx && len(allParas) > 0 {
		return nil, "", false, fmt.Errorf("start_index (%d) exceeds available paragraphs (%d)", startIdx, len(allParas))
	}

	data := &DocxReadData{
		TotalParagraphs: len(allParas),
	}
	var plain strings.Builder
	truncated := false
	rem := maxBytes

	if len(allParas) > 0 {
		for _, p := range allParas[startIdx-1 : endIdx] {
			if maxBytes > 0 {
				if rem <= 0 {
					truncated = true
					break
				}
				if len(p.Text) > rem {
					p.Text = policy.TruncateUTF8Bytes(p.Text, rem, "...(truncated)")
					data.Paragraphs = append(data.Paragraphs, p)
					if plain.Len() > 0 {
						plain.WriteByte('\n')
					}
					plain.WriteString(p.Text)
					rem = 0
					truncated = true
					break
				}
				rem -= len(p.Text) + 1
			}
			data.Paragraphs = append(data.Paragraphs, p)
			if plain.Len() > 0 {
				plain.WriteByte('\n')
			}
			plain.WriteString(p.Text)
		}
		if endIdx < len(allParas) {
			truncated = true
		}
	}

	for _, tbl := range allTables {
		if maxBytes > 0 && rem <= 0 {
			truncated = true
			break
		}
		boundedTbl := DocxTable{Index: tbl.Index}
		stopTables := false
		for _, r := range tbl.Rows {
			if maxBytes > 0 && rem <= 0 {
				truncated = true
				stopTables = true
				break
			}
			boundedRow := make([]string, 0, len(r))
			for _, cell := range r {
				if maxBytes > 0 {
					if rem <= 0 {
						truncated = true
						stopTables = true
						break
					}
					if len(cell) > rem {
						cell = policy.TruncateUTF8Bytes(cell, rem, "...(truncated)")
						boundedRow = append(boundedRow, cell)
						rem = 0
						truncated = true
						stopTables = true
						break
					}
					rem -= len(cell) + 1
				}
				boundedRow = append(boundedRow, cell)
			}
			if len(boundedRow) > 0 {
				boundedTbl.Rows = append(boundedTbl.Rows, boundedRow)
				if plain.Len() > 0 {
					plain.WriteByte('\n')
				}
				plain.WriteString(strings.Join(boundedRow, "\t"))
			}
			if stopTables {
				break
			}
		}
		if len(boundedTbl.Rows) > 0 {
			data.Tables = append(data.Tables, boundedTbl)
		}
		if stopTables {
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

func buildDocxParagraphXML(text, style string, rtl bool) string {
	var b strings.Builder
	b.WriteString(`<w:p>`)
	if style != "" || rtl {
		b.WriteString(`<w:pPr>`)
		if style != "" {
			b.WriteString(`<w:pStyle w:val="`)
			b.WriteString(xmlEscapeAttr(style))
			b.WriteString(`"/>`)
		}
		if rtl {
			b.WriteString(`<w:bidi/>`)
		}
		b.WriteString(`</w:pPr>`)
	}
	if text != "" {
		b.WriteString(`<w:r>`)
		if rtl {
			b.WriteString(`<w:rPr><w:rtl/><w:lang w:bidi="ar-SA"/></w:rPr>`)
		}
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if i > 0 {
				b.WriteString(`<w:br/>`)
			}
			b.WriteString(`<w:t xml:space="preserve">`)
			b.WriteString(xmlEscapeText(line))
			b.WriteString(`</w:t>`)
		}
		b.WriteString(`</w:r>`)
	}
	b.WriteString(`</w:p>`)
	return b.String()
}

func buildDocxTableXML(rows [][]string, rtl bool) string {
	var b strings.Builder
	b.WriteString(`<w:tbl><w:tblPr>`)
	if rtl {
		b.WriteString(`<w:bidiVisual/>`)
	}
	b.WriteString(`<w:tblBorders>`)
	b.WriteString(`<w:top w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`<w:left w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`<w:bottom w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`<w:right w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`<w:insideH w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`<w:insideV w:val="single" w:sz="4" w:space="0" w:color="auto"/>`)
	b.WriteString(`</w:tblBorders></w:tblPr>`)
	for _, row := range rows {
		b.WriteString(`<w:tr>`)
		for _, cell := range row {
			b.WriteString(`<w:tc>`)
			b.WriteString(buildDocxParagraphXML(cell, "", rtl))
			b.WriteString(`</w:tc>`)
		}
		b.WriteString(`</w:tr>`)
	}
	b.WriteString(`</w:tbl>`)
	return b.String()
}

func createDocx(absPath string, in officeCreateInput) (int, string, error) {
	if !in.Overwrite {
		if _, err := os.Stat(absPath); err == nil {
			return 0, "", fmt.Errorf("file %q already exists (set overwrite=true to replace)", absPath)
		}
	}

	var body strings.Builder
	paraCount := 0
	docHasRTL := in.RTL != nil && *in.RTL
	if strings.TrimSpace(in.Title) != "" {
		skipDup := len(in.Blocks) > 0 && in.Blocks[0].Text == in.Title
		if !skipDup {
			rtl := effectiveRTL(in.RTL, in.Title)
			if rtl {
				docHasRTL = true
			}
			body.WriteString(buildDocxParagraphXML(in.Title, "Heading1", rtl))
			paraCount++
		}
	}
	for _, blk := range in.Blocks {
		rtl := effectiveRTL(in.RTL, blk.Text)
		if rtl {
			docHasRTL = true
		}
		body.WriteString(buildDocxParagraphXML(blk.Text, blk.Style, rtl))
		paraCount++
	}
	for _, p := range in.Paragraphs {
		rtl := effectiveRTL(in.RTL, p)
		if rtl {
			docHasRTL = true
		}
		body.WriteString(buildDocxParagraphXML(p, "", rtl))
		paraCount++
	}
	for _, tbl := range in.Tables {
		if len(tbl) > 0 {
			rtl := effectiveRTLRows(in.RTL, "", tbl)
			if rtl {
				docHasRTL = true
			}
			body.WriteString(buildDocxTableXML(tbl, rtl))
		}
	}
	if paraCount == 0 && len(in.Tables) == 0 {
		body.WriteString(buildDocxParagraphXML("", "", docHasRTL))
		paraCount = 1
	}

	var docXML strings.Builder
	docXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	docXML.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" `)
	docXML.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	docXML.WriteString(`<w:body>`)
	docXML.WriteString(body.String())
	if docHasRTL {
		docXML.WriteString(`<w:sectPr><w:bidi/></w:sectPr>`)
	} else {
		docXML.WriteString(`<w:sectPr/>`)
	}
	docXML.WriteString(`</w:body></w:document>`)

	if err := validateXMLSafe([]byte(docXML.String()), defaultZipLimits.MaxXMLDepth); err != nil {
		return 0, "", err
	}

	parts := []zipPart{
		{Name: "[Content_Types].xml", Data: []byte(docxContentTypesXML)},
		{Name: "_rels/.rels", Data: []byte(docxRootRelsXML)},
		{Name: "word/_rels/document.xml.rels", Data: []byte(docxDocRelsXML)},
		{Name: "word/styles.xml", Data: []byte(docxStylesXML)},
		{Name: "word/document.xml", Data: []byte(docXML.String())},
		{Name: "docProps/core.xml", Data: buildCorePropsXML(in.Title)},
	}
	archiveBytes, err := buildZipArchive(parts)
	if err != nil {
		return 0, "", err
	}
	if err := atomicWriteFile(absPath, archiveBytes, 0o644); err != nil {
		return 0, "", err
	}
	return len(archiveBytes), fmt.Sprintf("created docx with %d paragraph(s) and %d table(s)", paraCount, len(in.Tables)), nil
}

func editDocx(absPath string, in officeEditInput, limits zipLimits) (int, int, string, error) {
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

	docXML, err := z.readXMLPart("word/document.xml")
	if err != nil {
		return 0, 0, "", fmt.Errorf("read word/document.xml: %w", err)
	}
	cSpan, closeStart, selfClosing, qname, children, err := scanDirectChildren(docXML, "body")
	if err != nil {
		return 0, 0, "", fmt.Errorf("parse word/document.xml body: %w", err)
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	var updatedDoc []byte
	changed := 0
	detail := ""

	insertBeforeSectPr := func(snippet string) []byte {
		if selfClosing {
			openTag := strings.TrimSuffix(string(docXML[cSpan.Start:cSpan.End]), "/>") + ">"
			var out bytes.Buffer
			out.Write(docXML[:cSpan.Start])
			out.WriteString(openTag)
			out.WriteString(snippet)
			out.WriteString("</" + qname + ">")
			out.Write(docXML[cSpan.End:])
			return out.Bytes()
		}
		insertAt := closeStart
		for i := len(children) - 1; i >= 0; i-- {
			if children[i].LocalName == "sectPr" {
				insertAt = children[i].Span.Start
				break
			}
		}
		var out bytes.Buffer
		out.Grow(len(docXML) + len(snippet))
		out.Write(docXML[:insertAt])
		out.WriteString(snippet)
		out.Write(docXML[insertAt:])
		return out.Bytes()
	}

	switch action {
	case "append_paragraph":
		snippet := buildDocxParagraphXML(in.Text, in.Style, effectiveRTL(in.RTL, in.Text))
		updatedDoc = insertBeforeSectPr(snippet)
		changed = 1
		detail = "appended paragraph"

	case "append_table":
		if len(in.Rows) == 0 {
			return 0, 0, "", errors.New("rows is required for append_table")
		}
		snippet := buildDocxTableXML(in.Rows, effectiveRTLRows(in.RTL, "", in.Rows))
		updatedDoc = insertBeforeSectPr(snippet)
		changed = 1
		detail = fmt.Sprintf("appended table with %d row(s)", len(in.Rows))

	case "replace_paragraph":
		var paraChildren []xmlChildElement
		for _, ch := range children {
			if ch.LocalName == "p" {
				paraChildren = append(paraChildren, ch)
			}
		}
		if in.ParagraphIndex > 0 {
			if in.ParagraphIndex > len(paraChildren) {
				return 0, 0, "", fmt.Errorf("paragraph_index %d out of range (document has %d paragraphs)", in.ParagraphIndex, len(paraChildren))
			}
			target := paraChildren[in.ParagraphIndex-1]
			oldStyle, _, oldRTL, pErr := parseDocxParagraphXML(target.Raw)
			if pErr != nil {
				return 0, 0, "", pErr
			}
			style := in.Style
			if style == "" {
				style = oldStyle
			}
			replacementText := in.NewText
			if replacementText == "" && in.Text != "" {
				replacementText = in.Text
			}
			rtl := oldRTL || containsRTLScript(replacementText)
			if in.RTL != nil {
				rtl = *in.RTL
			}
			repXML := buildDocxParagraphXML(replacementText, style, rtl)
			var out bytes.Buffer
			out.Write(docXML[:target.Span.Start])
			out.WriteString(repXML)
			out.Write(docXML[target.Span.End:])
			updatedDoc = out.Bytes()
			changed = 1
			detail = fmt.Sprintf("replaced paragraph %d", in.ParagraphIndex)
		} else {
			if in.OldText == "" {
				return 0, 0, "", errors.New("paragraph_index or old_text is required for replace_paragraph")
			}
			type splice struct {
				span xmlSpan
				rep  string
			}
			var splices []splice
			for _, ch := range paraChildren {
				oldStyle, txt, oldRTL, pErr := parseDocxParagraphXML(ch.Raw)
				if pErr != nil {
					return 0, 0, "", pErr
				}
				if strings.Contains(txt, in.OldText) {
					style := in.Style
					if style == "" {
						style = oldStyle
					}
					var nextTxt string
					if txt == in.OldText {
						nextTxt = in.NewText
					} else if in.ReplaceAll {
						nextTxt = strings.ReplaceAll(txt, in.OldText, in.NewText)
					} else {
						nextTxt = strings.Replace(txt, in.OldText, in.NewText, 1)
					}
					rtl := oldRTL || containsRTLScript(nextTxt)
					if in.RTL != nil {
						rtl = *in.RTL
					}
					splices = append(splices, splice{span: ch.Span, rep: buildDocxParagraphXML(nextTxt, style, rtl)})
				}
			}
			if len(splices) == 0 {
				return 0, 0, "", errors.New("old_text not found in document paragraphs")
			}
			if len(splices) > 1 && !in.ReplaceAll {
				return 0, 0, "", fmt.Errorf("old_text matched %d paragraphs; specify paragraph_index or set replace_all=true", len(splices))
			}
			var out bytes.Buffer
			cursor := 0
			for _, sp := range splices {
				out.Write(docXML[cursor:sp.span.Start])
				out.WriteString(sp.rep)
				cursor = sp.span.End
			}
			out.Write(docXML[cursor:])
			updatedDoc = out.Bytes()
			changed = len(splices)
			detail = fmt.Sprintf("updated %d paragraph(s)", changed)
		}

	case "replace_text":
		if in.OldText == "" {
			return 0, 0, "", errors.New("old_text is required for replace_text")
		}
		var paraChildren []xmlChildElement
		for _, ch := range children {
			if ch.LocalName == "p" {
				paraChildren = append(paraChildren, ch)
			}
		}
		if in.ParagraphIndex > 0 {
			if in.ParagraphIndex > len(paraChildren) {
				return 0, 0, "", fmt.Errorf("paragraph_index %d out of range (document has %d paragraphs)", in.ParagraphIndex, len(paraChildren))
			}
			paraChildren = []xmlChildElement{paraChildren[in.ParagraphIndex-1]}
		}
		type splice struct {
			span  xmlSpan
			rep   string
			count int
		}
		var splices []splice
		totalHits := 0
		for _, ch := range paraChildren {
			oldStyle, txt, oldRTL, pErr := parseDocxParagraphXML(ch.Raw)
			if pErr != nil {
				return 0, 0, "", pErr
			}
			cnt := strings.Count(txt, in.OldText)
			if cnt == 0 {
				continue
			}
			totalHits += cnt
			nextTxt := strings.ReplaceAll(txt, in.OldText, in.NewText)
			if !in.ReplaceAll {
				nextTxt = strings.Replace(txt, in.OldText, in.NewText, 1)
			}
			rtl := oldRTL || containsRTLScript(nextTxt)
			if in.RTL != nil {
				rtl = *in.RTL
			}
			splices = append(splices, splice{
				span:  ch.Span,
				rep:   buildDocxParagraphXML(nextTxt, oldStyle, rtl),
				count: cnt,
			})
		}
		if totalHits == 0 {
			return 0, 0, "", errors.New("old_text not found in document")
		}
		if totalHits > 1 && !in.ReplaceAll {
			return 0, 0, "", fmt.Errorf("old_text matched %d times; provide more context or set replace_all=true", totalHits)
		}
		var out bytes.Buffer
		cursor := 0
		for _, sp := range splices {
			out.Write(docXML[cursor:sp.span.Start])
			out.WriteString(sp.rep)
			cursor = sp.span.End
		}
		out.Write(docXML[cursor:])
		updatedDoc = out.Bytes()
		if in.ReplaceAll {
			changed = totalHits
		} else {
			changed = 1
		}
		detail = fmt.Sprintf("replaced %d occurrence(s)", changed)

	default:
		return 0, 0, "", fmt.Errorf("unsupported docx edit action %q: expected append_paragraph, replace_paragraph, replace_text, or append_table", in.Action)
	}

	if err := validateXMLSafe(updatedDoc, limits.MaxXMLDepth); err != nil {
		return 0, 0, "", fmt.Errorf("generated invalid document.xml: %w", err)
	}

	archiveBytes, err := rewriteZipArchive(z, map[string][]byte{
		"word/document.xml": updatedDoc,
	}, nil)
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

const docxContentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
	`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
	`<Default Extension="xml" ContentType="application/xml"/>` +
	`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
	`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
	`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
	`</Types>`

const docxRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
	`</Relationships>`

const docxDocRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
	`</Relationships>`

const docxStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
	`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Title"><w:name w:val="Title"/><w:basedOn w:val="Normal"/><w:rPr><w:b/><w:sz w:val="44"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:basedOn w:val="Normal"/><w:rPr><w:b/><w:sz w:val="32"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:basedOn w:val="Normal"/><w:rPr><w:b/><w:sz w:val="26"/></w:rPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading3"><w:name w:val="heading 3"/><w:basedOn w:val="Normal"/><w:rPr><w:b/><w:sz w:val="24"/></w:rPr></w:style>` +
	`</w:styles>`
