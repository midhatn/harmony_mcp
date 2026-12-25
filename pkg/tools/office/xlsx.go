// SPDX-License-Identifier: MIT

package office

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/midhatn/harmony_mcp/internal/policy"
)

const (
	xlsxMaxCol = 16384   // XFD
	xlsxMaxRow = 1048576 // Excel maximum row
)

// XlsxSheetSummary summarizes a single worksheet during office_inspect.
type XlsxSheetSummary struct {
	Index         int      `json:"index"`
	Name          string   `json:"name"`
	SheetID       int      `json:"sheet_id"`
	Dimension     string   `json:"dimension,omitempty"`
	RowCount      int      `json:"row_count"`
	ColCount      int      `json:"col_count"`
	NonEmptyCells int      `json:"non_empty_cells"`
	Headers       []string `json:"headers,omitempty"`
}

// XlsxInspectInfo summarizes the structure of an .xlsx workbook.
type XlsxInspectInfo struct {
	SheetCount int                `json:"sheet_count"`
	Sheets     []XlsxSheetSummary `json:"sheets"`
}

// XlsxReadData holds cell rows returned by office_read on an .xlsx workbook.
type XlsxReadData struct {
	Sheet     string            `json:"sheet"`
	Range     string            `json:"range,omitempty"`
	TotalRows int               `json:"total_rows"`
	TotalCols int               `json:"total_cols"`
	Rows      [][]string        `json:"rows"`
	Formulas  map[string]string `json:"formulas,omitempty"`
}

// XlsxSheetInput defines a sheet to include in office_create for .xlsx workbooks.
type XlsxSheetInput struct {
	Name string     `json:"name" jsonschema:"Worksheet name (1-31 characters)"`
	Rows [][]string `json:"rows,omitempty" jsonschema:"2D array of cell values (row-major)"`
}

type xlsxSheetMeta struct {
	Index   int
	Name    string
	SheetID int
	RelID   string
	Target  string
}

type xlsxCell struct {
	Col     int
	Row     int
	Ref     string
	Value   string
	Formula string
	Style   string
	RawXML  []byte
}

type xlsxSheetData struct {
	Dimension string
	Cells     map[int]map[int]xlsxCell // row -> col -> cell
	MaxRow    int
	MaxCol    int
	NonEmpty  int
}

func colLettersToIndex(letters string) (int, error) {
	if letters == "" || len(letters) > 3 {
		return 0, fmt.Errorf("invalid column letters %q", letters)
	}
	col := 0
	for i := 0; i < len(letters); i++ {
		c := letters[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c < 'A' || c > 'Z' {
			return 0, fmt.Errorf("invalid column letters %q", letters)
		}
		col = col*26 + int(c-'A'+1)
	}
	if col < 1 || col > xlsxMaxCol {
		return 0, fmt.Errorf("column %q out of Excel bounds", letters)
	}
	return col, nil
}

func colIndexToLetters(col int) string {
	if col <= 0 {
		return ""
	}
	var buf [4]byte
	pos := len(buf)
	for col > 0 {
		col--
		pos--
		buf[pos] = byte('A' + col%26)
		col /= 26
	}
	return string(buf[pos:])
}

func parseCellRef(ref string) (col, row int, err error) {
	s := strings.TrimSpace(ref)
	s = strings.ReplaceAll(s, "$", "")
	if s == "" {
		return 0, 0, errors.New("empty cell reference")
	}
	split := 0
	for split < len(s) && ((s[split] >= 'A' && s[split] <= 'Z') || (s[split] >= 'a' && s[split] <= 'z')) {
		split++
	}
	if split == 0 || split == len(s) {
		return 0, 0, fmt.Errorf("invalid A1 cell reference %q", ref)
	}
	col, err = colLettersToIndex(s[:split])
	if err != nil {
		return 0, 0, err
	}
	row, err = strconv.Atoi(s[split:])
	if err != nil || row < 1 || row > xlsxMaxRow {
		return 0, 0, fmt.Errorf("invalid row in cell reference %q", ref)
	}
	return col, row, nil
}

func formatCellRef(col, row int) string {
	return colIndexToLetters(col) + strconv.Itoa(row)
}

func parseA1Range(rng string) (c1, r1, c2, r2 int, err error) {
	s := strings.TrimSpace(rng)
	if s == "" {
		return 0, 0, 0, 0, nil
	}
	// Allow optional SheetName! prefix if user pasted Excel notation.
	if bang := strings.LastIndexByte(s, '!'); bang >= 0 {
		s = strings.TrimSpace(s[bang+1:])
	}
	parts := strings.Split(s, ":")
	if len(parts) == 1 {
		c, r, err := parseCellRef(parts[0])
		if err != nil {
			return 0, 0, 0, 0, err
		}
		return c, r, c, r, nil
	}
	if len(parts) != 2 {
		return 0, 0, 0, 0, fmt.Errorf("invalid A1 range %q", rng)
	}
	p1 := strings.ReplaceAll(strings.TrimSpace(parts[0]), "$", "")
	p2 := strings.ReplaceAll(strings.TrimSpace(parts[1]), "$", "")

	// Row-only range e.g. "1:10"
	if rStart, err1 := strconv.Atoi(p1); err1 == nil {
		rEnd, err2 := strconv.Atoi(p2)
		if err2 != nil || rStart < 1 || rEnd < rStart || rEnd > xlsxMaxRow {
			return 0, 0, 0, 0, fmt.Errorf("invalid row range %q", rng)
		}
		return 1, rStart, 0, rEnd, nil
	}
	// Column-only range e.g. "A:D"
	if cStart, err1 := colLettersToIndex(p1); err1 == nil {
		if cEnd, err2 := colLettersToIndex(p2); err2 == nil {
			if cEnd < cStart {
				return 0, 0, 0, 0, fmt.Errorf("invalid column range %q", rng)
			}
			return cStart, 1, cEnd, 0, nil
		}
	}

	c1, r1, err = parseCellRef(p1)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	c2, r2, err = parseCellRef(p2)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if c2 < c1 || r2 < r1 {
		return 0, 0, 0, 0, fmt.Errorf("invalid A1 range %q: end precedes start", rng)
	}
	return c1, r1, c2, r2, nil
}

func validateSheetName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return errors.New("sheet name cannot be empty")
	}
	if len([]rune(trimmed)) > 31 {
		return fmt.Errorf("sheet name %q exceeds Excel's 31-character limit", trimmed)
	}
	if strings.ContainsAny(trimmed, `\/?*[]:`) {
		return fmt.Errorf("sheet name %q contains invalid Excel character (\\ / ? * [ ] :)", trimmed)
	}
	return nil
}

func parseXlsxWorkbookMeta(z *safeZipArchive) ([]xlsxSheetMeta, error) {
	wbXML, err := z.readXMLPart("xl/workbook.xml")
	if err != nil {
		return nil, fmt.Errorf("read xl/workbook.xml: %w", err)
	}
	relsXML, err := z.readXMLPart("xl/_rels/workbook.xml.rels")
	if err != nil {
		return nil, fmt.Errorf("read xl/_rels/workbook.xml.rels: %w", err)
	}
	rels, err := parseRelationships(relsXML)
	if err != nil {
		return nil, fmt.Errorf("parse workbook relationships: %w", err)
	}
	relMap := make(map[string]opcRelationship, len(rels))
	for _, r := range rels {
		relMap[r.ID] = r
	}

	dec := newSafeXMLDecoder(wbXML)
	var sheets []xlsxSheetMeta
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
		if !ok || se.Name.Local != "sheet" {
			continue
		}
		idx++
		meta := xlsxSheetMeta{Index: idx}
		for _, a := range se.Attr {
			switch a.Name.Local {
			case "name":
				meta.Name = a.Value
			case "sheetId":
				meta.SheetID, _ = strconv.Atoi(a.Value)
			case "id":
				meta.RelID = a.Value
			}
		}
		if rel, ok := relMap[meta.RelID]; ok {
			if strings.EqualFold(rel.TargetMode, "External") {
				return nil, fmt.Errorf("%w: external worksheet relationship rejected", ErrZipSlip)
			}
			target, rErr := resolveRelTarget("xl/workbook.xml", rel.Target)
			if rErr != nil {
				return nil, rErr
			}
			meta.Target = target
		}
		sheets = append(sheets, meta)
	}
	if len(sheets) == 0 {
		return nil, errors.New("workbook contains no sheets")
	}
	return sheets, nil
}

func parseSharedStrings(z *safeZipArchive) ([]string, error) {
	if !z.hasEntry("xl/sharedStrings.xml") {
		return nil, nil
	}
	data, err := z.readXMLPart("xl/sharedStrings.xml")
	if err != nil {
		return nil, err
	}
	dec := newSafeXMLDecoder(data)
	var out []string
	var cur strings.Builder
	inSI := false
	inT := false
	inRPh := 0 // skip phonetic ruby text (<rPh>)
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
			case "si":
				inSI = true
				cur.Reset()
			case "rPh":
				inRPh++
			case "t":
				if inSI && inRPh == 0 {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
				inSI = false
			case "rPh":
				if inRPh > 0 {
					inRPh--
				}
			case "t":
				inT = false
			}
		case xml.CharData:
			if inSI && inT && inRPh == 0 {
				cur.Write(t)
			}
		}
	}
	return out, nil
}

func parseXlsxSheet(sheetXML []byte, sharedStrings []string) (*xlsxSheetData, error) {
	sd := &xlsxSheetData{
		Cells: make(map[int]map[int]xlsxCell),
	}
	dec := newSafeXMLDecoder(sheetXML)
	curRow := 0
	lastCol := 0
	inCell := false
	var cellType string
	var cellRef string
	var cellStyle string
	var valBuf strings.Builder
	var formulaBuf strings.Builder
	var inlineBuf strings.Builder
	inV := false
	inF := false
	inIS := false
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
			case "dimension":
				for _, a := range t.Attr {
					if a.Name.Local == "ref" {
						sd.Dimension = a.Value
					}
				}
			case "row":
				nextRow := curRow + 1
				for _, a := range t.Attr {
					if a.Name.Local == "r" {
						if n, err := strconv.Atoi(a.Value); err == nil && n > 0 {
							nextRow = n
						}
					}
				}
				curRow = nextRow
				lastCol = 0
			case "c":
				inCell = true
				cellType = ""
				cellRef = ""
				cellStyle = ""
				valBuf.Reset()
				formulaBuf.Reset()
				inlineBuf.Reset()
				for _, a := range t.Attr {
					switch a.Name.Local {
					case "r":
						cellRef = a.Value
					case "t":
						cellType = a.Value
					case "s":
						cellStyle = a.Value
					}
				}
			case "v":
				if inCell {
					inV = true
				}
			case "f":
				if inCell {
					inF = true
				}
			case "is":
				if inCell {
					inIS = true
				}
			case "t":
				if inCell && inIS {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "f":
				inF = false
			case "is":
				inIS = false
			case "t":
				inT = false
			case "c":
				if !inCell {
					continue
				}
				inCell = false
				col := lastCol + 1
				row := curRow
				if row <= 0 {
					row = 1
				}
				if cellRef != "" {
					if pc, pr, err := parseCellRef(cellRef); err == nil {
						col, row = pc, pr
					}
				} else {
					cellRef = formatCellRef(col, row)
				}
				lastCol = col

				var resolved string
				switch cellType {
				case "s":
					if idx, err := strconv.Atoi(strings.TrimSpace(valBuf.String())); err == nil && idx >= 0 && idx < len(sharedStrings) {
						resolved = sharedStrings[idx]
					}
				case "inlineStr":
					resolved = inlineBuf.String()
				case "b":
					if strings.TrimSpace(valBuf.String()) == "1" {
						resolved = "TRUE"
					} else if strings.TrimSpace(valBuf.String()) == "0" {
						resolved = "FALSE"
					}
				default:
					resolved = valBuf.String()
				}
				formula := formulaBuf.String()
				if resolved == "" && formula != "" {
					resolved = "=" + formula
				}

				if sd.Cells[row] == nil {
					sd.Cells[row] = make(map[int]xlsxCell)
				}
				sd.Cells[row][col] = xlsxCell{
					Col:     col,
					Row:     row,
					Ref:     formatCellRef(col, row),
					Value:   resolved,
					Formula: formula,
					Style:   cellStyle,
				}
				if resolved != "" || formula != "" {
					sd.NonEmpty++
					if row > sd.MaxRow {
						sd.MaxRow = row
					}
					if col > sd.MaxCol {
						sd.MaxCol = col
					}
				}
			}
		case xml.CharData:
			if inV {
				valBuf.Write(t)
			} else if inF {
				formulaBuf.Write(t)
			} else if inIS && inT {
				inlineBuf.Write(t)
			}
		}
	}
	return sd, nil
}

func resolveXlsxSheet(sheets []xlsxSheetMeta, query string) (xlsxSheetMeta, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return sheets[0], nil
	}
	for _, s := range sheets {
		if s.Name == q {
			return s, nil
		}
	}
	for _, s := range sheets {
		if strings.EqualFold(s.Name, q) {
			return s, nil
		}
	}
	if idx, err := strconv.Atoi(q); err == nil && idx >= 1 && idx <= len(sheets) {
		return sheets[idx-1], nil
	}
	return xlsxSheetMeta{}, fmt.Errorf("sheet %q not found in workbook", query)
}

func inspectXlsx(z *safeZipArchive) (*XlsxInspectInfo, error) {
	sheets, err := parseXlsxWorkbookMeta(z)
	if err != nil {
		return nil, err
	}
	sharedStrings, err := parseSharedStrings(z)
	if err != nil {
		return nil, fmt.Errorf("parse sharedStrings: %w", err)
	}

	out := &XlsxInspectInfo{
		SheetCount: len(sheets),
		Sheets:     make([]XlsxSheetSummary, 0, len(sheets)),
	}
	for _, sm := range sheets {
		summary := XlsxSheetSummary{
			Index:   sm.Index,
			Name:    sm.Name,
			SheetID: sm.SheetID,
		}
		if sm.Target != "" && z.hasEntry(sm.Target) {
			sheetXML, err := z.readXMLPart(sm.Target)
			if err != nil {
				return nil, fmt.Errorf("read sheet %q: %w", sm.Name, err)
			}
			sd, err := parseXlsxSheet(sheetXML, sharedStrings)
			if err != nil {
				return nil, fmt.Errorf("parse sheet %q: %w", sm.Name, err)
			}
			summary.RowCount = sd.MaxRow
			summary.ColCount = sd.MaxCol
			summary.NonEmptyCells = sd.NonEmpty
			if sd.MaxRow > 0 && sd.MaxCol > 0 {
				summary.Dimension = formatCellRef(1, 1) + ":" + formatCellRef(sd.MaxCol, sd.MaxRow)
			} else {
				summary.Dimension = sd.Dimension
			}
			// First non-empty row header preview (up to 20 columns).
			if sd.MaxRow > 0 {
				rowNums := make([]int, 0, len(sd.Cells))
				for r := range sd.Cells {
					rowNums = append(rowNums, r)
				}
				sort.Ints(rowNums)
				for _, r := range rowNums {
					rowMap := sd.Cells[r]
					limitCols := min(sd.MaxCol, 20)
					var hdr []string
					hasVal := false
					for c := 1; c <= limitCols; c++ {
						val := strings.TrimSpace(rowMap[c].Value)
						if val != "" {
							hasVal = true
						}
						hdr = append(hdr, policy.TruncateUTF8Bytes(val, 60, "..."))
					}
					if hasVal {
						summary.Headers = hdr
						break
					}
				}
			}
		}
		out.Sheets = append(out.Sheets, summary)
	}
	return out, nil
}

func readXlsx(z *safeZipArchive, sheetQuery, rangeQuery string, startIdx, endIdx, maxBytes int) (*XlsxReadData, string, bool, error) {
	sheets, err := parseXlsxWorkbookMeta(z)
	if err != nil {
		return nil, "", false, err
	}
	targetSheet, err := resolveXlsxSheet(sheets, sheetQuery)
	if err != nil {
		return nil, "", false, err
	}
	if targetSheet.Target == "" {
		return nil, "", false, fmt.Errorf("sheet %q has no target worksheet part", targetSheet.Name)
	}
	sharedStrings, err := parseSharedStrings(z)
	if err != nil {
		return nil, "", false, fmt.Errorf("parse sharedStrings: %w", err)
	}
	sheetXML, err := z.readXMLPart(targetSheet.Target)
	if err != nil {
		return nil, "", false, err
	}
	sd, err := parseXlsxSheet(sheetXML, sharedStrings)
	if err != nil {
		return nil, "", false, err
	}

	c1, r1, c2, r2 := 1, 1, sd.MaxCol, sd.MaxRow
	if strings.TrimSpace(rangeQuery) != "" {
		var rErr error
		c1, r1, c2, r2, rErr = parseA1Range(rangeQuery)
		if rErr != nil {
			return nil, "", false, rErr
		}
		if c2 == 0 {
			c2 = max(sd.MaxCol, 1)
		}
		if r2 == 0 {
			r2 = max(sd.MaxRow, 1)
		}
	} else {
		if startIdx > 0 {
			r1 = startIdx
		}
		if endIdx > 0 && (r2 == 0 || endIdx < r2) {
			r2 = endIdx
		}
	}

	const maxReadRows = 500
	const maxReadCols = 100
	truncated := false
	if r2 > 0 && r2-r1+1 > maxReadRows {
		r2 = r1 + maxReadRows - 1
		truncated = true
	}
	if c2 > 0 && c2-c1+1 > maxReadCols {
		c2 = c1 + maxReadCols - 1
		truncated = true
	}

	res := &XlsxReadData{
		Sheet:     targetSheet.Name,
		TotalRows: sd.MaxRow,
		TotalCols: sd.MaxCol,
		Rows:      [][]string{},
	}
	if r2 >= r1 && c2 >= c1 {
		res.Range = formatCellRef(c1, r1) + ":" + formatCellRef(c2, r2)
	}

	var plain strings.Builder
	rem := maxBytes
	formulas := make(map[string]string)

	if r2 >= r1 && c2 >= c1 {
		stopRows := false
		for r := r1; r <= r2; r++ {
			if maxBytes > 0 && rem <= 0 {
				truncated = true
				break
			}
			rowVals := make([]string, 0, c2-c1+1)
			rowMap := sd.Cells[r]
			for c := c1; c <= c2; c++ {
				cell := rowMap[c]
				val := cell.Value
				if maxBytes > 0 {
					if rem <= 0 {
						truncated = true
						stopRows = true
						break
					}
					if len(val) > rem {
						val = policy.TruncateUTF8Bytes(val, rem, "...(truncated)")
						rowVals = append(rowVals, val)
						rem = 0
						truncated = true
						stopRows = true
						break
					}
					rem -= len(val) + 1
				}
				rowVals = append(rowVals, val)
				if cell.Formula != "" {
					fVal := cell.Formula
					if maxBytes > 0 {
						if rem <= 0 {
							truncated = true
							stopRows = true
							break
						}
						if len(fVal) > rem {
							fVal = policy.TruncateUTF8Bytes(fVal, rem, "...(truncated)")
							rem = 0
							truncated = true
							stopRows = true
						} else {
							rem -= len(fVal) + 1
						}
					}
					formulas[cell.Ref] = fVal
					if stopRows {
						break
					}
				}
			}
			if len(rowVals) > 0 {
				res.Rows = append(res.Rows, rowVals)
				if plain.Len() > 0 {
					plain.WriteByte('\n')
				}
				plain.WriteString(strings.Join(rowVals, "\t"))
			}
			if stopRows {
				break
			}
		}
	}
	if len(formulas) > 0 {
		res.Formulas = formulas
	}

	plainText := plain.String()
	if maxBytes > 0 && len(plainText) > maxBytes {
		plainText = policy.TruncateUTF8Bytes(plainText, maxBytes, "...(truncated)")
		truncated = true
	}
	return res, plainText, truncated, nil
}

func isStrictExcelNumber(s string) bool {
	if s == "" {
		return false
	}
	// Preserve strings with leading/trailing whitespace or leading zeros (e.g. "00123", phone/IDs).
	if strings.TrimSpace(s) != s {
		return false
	}
	if len(s) > 1 && s[0] == '0' && s[1] != '.' && s[1] != 'e' && s[1] != 'E' {
		return false
	}
	if len(s) > 2 && s[0] == '-' && s[1] == '0' && s[2] != '.' && s[2] != 'e' && s[2] != 'E' {
		return false
	}
	if strings.HasPrefix(s, "+") {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return false
	}
	return true
}

func buildXlsxCellXML(ref, value, valueType, formula, style string) (string, error) {
	var b strings.Builder
	b.WriteString(`<c r="`)
	b.WriteString(ref)
	b.WriteString(`"`)
	if style != "" {
		b.WriteString(` s="`)
		b.WriteString(xmlEscapeAttr(style))
		b.WriteString(`"`)
	}

	vt := strings.ToLower(strings.TrimSpace(valueType))
	if formula != "" || vt == "formula" {
		fExpr := formula
		if fExpr == "" {
			fExpr = strings.TrimPrefix(value, "=")
		}
		if strings.TrimSpace(fExpr) == "" {
			return "", errors.New("formula cannot be empty when value_type=formula")
		}
		b.WriteString(`><f>`)
		b.WriteString(xmlEscapeText(fExpr))
		b.WriteString(`</f></c>`)
		return b.String(), nil
	}

	switch vt {
	case "number":
		trimmed := strings.TrimSpace(value)
		f, err := strconv.ParseFloat(trimmed, 64)
		if trimmed == "" || err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("invalid numeric value %q for value_type=number", value)
		}
		b.WriteString(`><v>`)
		b.WriteString(xmlEscapeText(trimmed))
		b.WriteString(`</v></c>`)
	case "bool":
		trimmed := strings.TrimSpace(value)
		var bv string
		switch {
		case strings.EqualFold(trimmed, "true") || trimmed == "1":
			bv = "1"
		case strings.EqualFold(trimmed, "false") || trimmed == "0":
			bv = "0"
		default:
			return "", fmt.Errorf("invalid boolean value %q for value_type=bool (expected true, false, 1, or 0)", value)
		}
		b.WriteString(` t="b"><v>`)
		b.WriteString(bv)
		b.WriteString(`</v></c>`)
	case "string":
		b.WriteString(` t="inlineStr"><is><t xml:space="preserve">`)
		b.WriteString(xmlEscapeText(value))
		b.WriteString(`</t></is></c>`)
	case "", "auto":
		if isStrictExcelNumber(value) {
			b.WriteString(`><v>`)
			b.WriteString(xmlEscapeText(value))
			b.WriteString(`</v></c>`)
		} else {
			b.WriteString(` t="inlineStr"><is><t xml:space="preserve">`)
			b.WriteString(xmlEscapeText(value))
			b.WriteString(`</t></is></c>`)
		}
	default:
		return "", fmt.Errorf("unsupported value_type %q: expected auto, string, number, bool, or formula", valueType)
	}
	return b.String(), nil
}

func buildXlsxWorksheetXML(rows [][]string, rtl bool) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if len(rows) > 0 && maxCols > 0 {
		b.WriteString(`<dimension ref="A1:`)
		b.WriteString(formatCellRef(maxCols, len(rows)))
		b.WriteString(`"/>`)
	}
	if rtl {
		b.WriteString(`<sheetViews><sheetView workbookViewId="0" rightToLeft="1"/></sheetViews>`)
	} else {
		b.WriteString(`<sheetViews><sheetView workbookViewId="0"/></sheetViews>`)
	}
	b.WriteString(`<sheetData>`)
	for rIdx, row := range rows {
		rowNum := rIdx + 1
		b.WriteString(fmt.Sprintf(`<row r="%d">`, rowNum))
		for cIdx, val := range row {
			ref := formatCellRef(cIdx+1, rowNum)
			cellXML, _ := buildXlsxCellXML(ref, val, "auto", "", "")
			b.WriteString(cellXML)
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData></worksheet>`)
	return []byte(b.String())
}

func createXlsx(absPath string, in officeCreateInput) (int, string, error) {
	if !in.Overwrite {
		if _, err := os.Stat(absPath); err == nil {
			return 0, "", fmt.Errorf("file %q already exists (set overwrite=true to replace)", absPath)
		}
	}

	sheets := in.Sheets
	if len(sheets) == 0 {
		name := strings.TrimSpace(in.SheetName)
		if name == "" {
			name = "Sheet1"
		}
		sheets = []XlsxSheetInput{{Name: name, Rows: in.Rows}}
	}

	seen := make(map[string]bool, len(sheets))
	for i := range sheets {
		sheets[i].Name = strings.TrimSpace(sheets[i].Name)
		if err := validateSheetName(sheets[i].Name); err != nil {
			return 0, "", err
		}
		key := strings.ToLower(sheets[i].Name)
		if seen[key] {
			return 0, "", fmt.Errorf("duplicate sheet name %q", sheets[i].Name)
		}
		seen[key] = true
	}

	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	ct.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	ct.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)

	var wb strings.Builder
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wb.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" `)
	wb.WriteString(`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)

	var wbRels strings.Builder
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	wbRels.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	wbRels.WriteString(`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`)

	var parts []zipPart
	for i, s := range sheets {
		sheetNum := i + 1
		rID := fmt.Sprintf("rId%d", sheetNum+1)
		partPath := fmt.Sprintf("xl/worksheets/sheet%d.xml", sheetNum)
		ct.WriteString(fmt.Sprintf(`<Override PartName="/%s" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, partPath))
		wb.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="%s"/>`, xmlEscapeAttr(s.Name), sheetNum, rID))
		wbRels.WriteString(fmt.Sprintf(`<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, rID, sheetNum))
		wsBytes := buildXlsxWorksheetXML(s.Rows, effectiveRTLRows(in.RTL, s.Name, s.Rows))
		if err := validateXMLSafe(wsBytes, defaultZipLimits.MaxXMLDepth); err != nil {
			return 0, "", err
		}
		parts = append(parts, zipPart{Name: partPath, Data: wsBytes})
	}

	ct.WriteString(`</Types>`)
	wb.WriteString(`</sheets></workbook>`)
	wbRels.WriteString(`</Relationships>`)

	allParts := []zipPart{
		{Name: "[Content_Types].xml", Data: []byte(ct.String())},
		{Name: "_rels/.rels", Data: []byte(xlsxRootRelsXML)},
		{Name: "xl/workbook.xml", Data: []byte(wb.String())},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(wbRels.String())},
		{Name: "xl/styles.xml", Data: []byte(xlsxStylesXML)},
		{Name: "docProps/core.xml", Data: buildCorePropsXML(in.Title)},
	}
	allParts = append(allParts, parts...)

	archiveBytes, err := buildZipArchive(allParts)
	if err != nil {
		return 0, "", err
	}
	if err := atomicWriteFile(absPath, archiveBytes, 0o644); err != nil {
		return 0, "", err
	}
	return len(archiveBytes), fmt.Sprintf("created xlsx with %d sheet(s)", len(sheets)), nil
}

type rawXlsxRow struct {
	RowNum int
	Attrs  string // preserved opening tag attributes minus r="..."
	Cells  map[int]rawXlsxCell
}

type rawXlsxCell struct {
	Col   int
	Style string
	Raw   []byte
}

func parseRawSheetData(sheetXML []byte) (sdSpan xmlSpan, rows map[int]*rawXlsxRow, maxRow int, maxCol int, err error) {
	sdSpan, _, selfClosing, _, rowElems, err := scanDirectChildren(sheetXML, "sheetData")
	if err != nil {
		return xmlSpan{}, nil, 0, 0, err
	}
	rows = make(map[int]*rawXlsxRow)
	if selfClosing {
		return sdSpan, rows, 0, 0, nil
	}
	seqRow := 0
	for _, re := range rowElems {
		if re.LocalName != "row" {
			continue
		}
		seqRow++
		rowNum := seqRow
		var extraAttrs strings.Builder
		dec := newSafeXMLDecoder(re.Raw)
		if tok, tErr := dec.RawToken(); tErr == nil {
			if se, ok := tok.(xml.StartElement); ok {
				for _, a := range se.Attr {
					if a.Name.Local == "r" && a.Name.Space == "" {
						if n, nErr := strconv.Atoi(a.Value); nErr == nil && n > 0 {
							rowNum = n
						}
					} else {
						extraAttrs.WriteByte(' ')
						if a.Name.Space != "" {
							extraAttrs.WriteString(a.Name.Space)
							extraAttrs.WriteByte(':')
						}
						extraAttrs.WriteString(a.Name.Local)
						extraAttrs.WriteString(`="`)
						extraAttrs.WriteString(xmlEscapeAttr(a.Value))
						extraAttrs.WriteByte('"')
					}
				}
			}
		}
		seqRow = rowNum
		if rowNum > maxRow {
			maxRow = rowNum
		}

		_, _, _, _, cellElems, cErr := scanDirectChildren(re.Raw, "row")
		if cErr != nil {
			return xmlSpan{}, nil, 0, 0, cErr
		}
		rowObj := &rawXlsxRow{
			RowNum: rowNum,
			Attrs:  extraAttrs.String(),
			Cells:  make(map[int]rawXlsxCell, len(cellElems)),
		}
		seqCol := 0
		for _, ce := range cellElems {
			if ce.LocalName != "c" {
				continue
			}
			seqCol++
			col := seqCol
			style := ""
			cDec := newSafeXMLDecoder(ce.Raw)
			if tok, tErr := cDec.RawToken(); tErr == nil {
				if se, ok := tok.(xml.StartElement); ok {
					for _, a := range se.Attr {
						switch a.Name.Local {
						case "r":
							if pc, _, pErr := parseCellRef(a.Value); pErr == nil {
								col = pc
							}
						case "s":
							style = a.Value
						}
					}
				}
			}
			seqCol = col
			if col > maxCol {
				maxCol = col
			}
			rowObj.Cells[col] = rawXlsxCell{Col: col, Style: style, Raw: ce.Raw}
		}
		rows[rowNum] = rowObj
	}
	return sdSpan, rows, maxRow, maxCol, nil
}

func renderRawSheetData(rows map[int]*rawXlsxRow) string {
	rowNums := make([]int, 0, len(rows))
	for r := range rows {
		rowNums = append(rowNums, r)
	}
	sort.Ints(rowNums)

	var b strings.Builder
	b.WriteString(`<sheetData>`)
	for _, r := range rowNums {
		rowObj := rows[r]
		b.WriteString(fmt.Sprintf(`<row r="%d"%s>`, r, rowObj.Attrs))
		cols := make([]int, 0, len(rowObj.Cells))
		for c := range rowObj.Cells {
			cols = append(cols, c)
		}
		sort.Ints(cols)
		for _, c := range cols {
			b.Write(rowObj.Cells[c].Raw)
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	return b.String()
}

func updateDimensionTag(sheetXML []byte, maxCol, maxRow int) []byte {
	if maxCol <= 0 || maxRow <= 0 {
		return sheetXML
	}
	cSpan, _, _, _, _, err := scanDirectChildren(sheetXML, "dimension")
	if err != nil {
		return sheetXML
	}
	rep := fmt.Sprintf(`<dimension ref="A1:%s"/>`, formatCellRef(maxCol, maxRow))
	var out bytes.Buffer
	out.Write(sheetXML[:cSpan.Start])
	out.WriteString(rep)
	out.Write(sheetXML[cSpan.End:])
	return out.Bytes()
}

func editXlsx(absPath string, in officeEditInput, limits zipLimits) (int, int, string, error) {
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

	sheets, err := parseXlsxWorkbookMeta(z)
	if err != nil {
		return 0, 0, "", err
	}

	action := strings.ToLower(strings.TrimSpace(in.Action))
	replacements := map[string][]byte{}
	additions := map[string][]byte{}
	changed := 0
	detail := ""

	switch action {
	case "set_cell":
		if strings.TrimSpace(in.Cell) == "" {
			return 0, 0, "", errors.New("cell (A1 reference, e.g. B2) is required for set_cell")
		}
		col, row, err := parseCellRef(in.Cell)
		if err != nil {
			return 0, 0, "", err
		}
		targetSheet, err := resolveXlsxSheet(sheets, in.Sheet)
		if err != nil {
			return 0, 0, "", err
		}
		sheetXML, err := z.readXMLPart(targetSheet.Target)
		if err != nil {
			return 0, 0, "", err
		}
		sdSpan, rows, maxRow, maxCol, err := parseRawSheetData(sheetXML)
		if err != nil {
			return 0, 0, "", err
		}
		rowObj := rows[row]
		if rowObj == nil {
			rowObj = &rawXlsxRow{RowNum: row, Cells: map[int]rawXlsxCell{}}
			rows[row] = rowObj
		}
		existingStyle := rowObj.Cells[col].Style
		val := in.Value
		if val == "" && in.Text != "" {
			val = in.Text
		}
		ref := formatCellRef(col, row)
		cellXML, err := buildXlsxCellXML(ref, val, in.ValueType, in.Formula, existingStyle)
		if err != nil {
			return 0, 0, "", err
		}
		rowObj.Cells[col] = rawXlsxCell{Col: col, Style: existingStyle, Raw: []byte(cellXML)}
		if row > maxRow {
			maxRow = row
		}
		if col > maxCol {
			maxCol = col
		}

		var out bytes.Buffer
		out.Write(sheetXML[:sdSpan.Start])
		out.WriteString(renderRawSheetData(rows))
		out.Write(sheetXML[sdSpan.End:])
		updatedSheet := updateDimensionTag(out.Bytes(), maxCol, maxRow)
		if err := validateXMLSafe(updatedSheet, limits.MaxXMLDepth); err != nil {
			return 0, 0, "", fmt.Errorf("generated invalid worksheet XML: %w", err)
		}
		replacements[targetSheet.Target] = updatedSheet
		changed = 1
		detail = fmt.Sprintf("set %s!%s", targetSheet.Name, ref)

	case "append_row":
		if len(in.Values) == 0 {
			return 0, 0, "", errors.New("values is required for append_row")
		}
		targetSheet, err := resolveXlsxSheet(sheets, in.Sheet)
		if err != nil {
			return 0, 0, "", err
		}
		sheetXML, err := z.readXMLPart(targetSheet.Target)
		if err != nil {
			return 0, 0, "", err
		}
		sdSpan, rows, maxRow, maxCol, err := parseRawSheetData(sheetXML)
		if err != nil {
			return 0, 0, "", err
		}
		nextRow := maxRow + 1
		if nextRow > xlsxMaxRow {
			return 0, 0, "", errors.New("worksheet exceeded Excel maximum row count")
		}
		rowObj := &rawXlsxRow{RowNum: nextRow, Cells: make(map[int]rawXlsxCell, len(in.Values))}
		for i, val := range in.Values {
			col := i + 1
			ref := formatCellRef(col, nextRow)
			cellXML, _ := buildXlsxCellXML(ref, val, "auto", "", "")
			rowObj.Cells[col] = rawXlsxCell{
				Col: col,
				Raw: []byte(cellXML),
			}
			if col > maxCol {
				maxCol = col
			}
		}
		rows[nextRow] = rowObj
		maxRow = nextRow

		var out bytes.Buffer
		out.Write(sheetXML[:sdSpan.Start])
		out.WriteString(renderRawSheetData(rows))
		out.Write(sheetXML[sdSpan.End:])
		updatedSheet := updateDimensionTag(out.Bytes(), maxCol, maxRow)
		if err := validateXMLSafe(updatedSheet, limits.MaxXMLDepth); err != nil {
			return 0, 0, "", fmt.Errorf("generated invalid worksheet XML: %w", err)
		}
		replacements[targetSheet.Target] = updatedSheet
		changed = len(in.Values)
		detail = fmt.Sprintf("appended row %d (%d cells) to %s", nextRow, len(in.Values), targetSheet.Name)

	case "add_sheet":
		sheetName := strings.TrimSpace(in.Sheet)
		if sheetName == "" {
			sheetName = strings.TrimSpace(in.Title)
		}
		if err := validateSheetName(sheetName); err != nil {
			return 0, 0, "", err
		}
		maxSheetID := 0
		for _, s := range sheets {
			if strings.EqualFold(s.Name, sheetName) {
				return 0, 0, "", fmt.Errorf("sheet %q already exists", sheetName)
			}
			if s.SheetID > maxSheetID {
				maxSheetID = s.SheetID
			}
		}
		nextSheetNum := len(sheets) + 1
		for z.hasEntry(fmt.Sprintf("xl/worksheets/sheet%d.xml", nextSheetNum)) {
			nextSheetNum++
		}
		newPart := fmt.Sprintf("xl/worksheets/sheet%d.xml", nextSheetNum)
		newRelTarget := fmt.Sprintf("worksheets/sheet%d.xml", nextSheetNum)

		wbXML, err := z.readXMLPart("xl/workbook.xml")
		if err != nil {
			return 0, 0, "", err
		}
		wbRelsXML, err := z.readXMLPart("xl/_rels/workbook.xml.rels")
		if err != nil {
			return 0, 0, "", err
		}
		ctXML, err := z.readXMLPart("[Content_Types].xml")
		if err != nil {
			return 0, 0, "", err
		}
		rels, err := parseRelationships(wbRelsXML)
		if err != nil {
			return 0, 0, "", err
		}
		rID := nextRelID(rels)

		sheetSnippet := fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="%s"/>`, xmlEscapeAttr(sheetName), maxSheetID+1, rID)
		updatedWB, err := insertIntoContainer(wbXML, "sheets", sheetSnippet)
		if err != nil {
			return 0, 0, "", err
		}
		updatedRels, err := appendRelationship(wbRelsXML, rID, "http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet", newRelTarget)
		if err != nil {
			return 0, 0, "", err
		}
		updatedCT, err := ensureContentTypeOverride(ctXML, "/"+newPart, "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml")
		if err != nil {
			return 0, 0, "", err
		}
		wsBytes := buildXlsxWorksheetXML(in.Rows, effectiveRTLRows(in.RTL, sheetName, in.Rows))
		for name, xmlData := range map[string][]byte{
			"xl/workbook.xml":            updatedWB,
			"xl/_rels/workbook.xml.rels": updatedRels,
			"[Content_Types].xml":        updatedCT,
			newPart:                      wsBytes,
		} {
			if err := validateXMLSafe(xmlData, limits.MaxXMLDepth); err != nil {
				return 0, 0, "", fmt.Errorf("generated invalid %s: %w", name, err)
			}
		}

		replacements["xl/workbook.xml"] = updatedWB
		replacements["xl/_rels/workbook.xml.rels"] = updatedRels
		replacements["[Content_Types].xml"] = updatedCT
		additions[newPart] = wsBytes
		changed = 1
		detail = fmt.Sprintf("added sheet %q", sheetName)

	default:
		return 0, 0, "", fmt.Errorf("unsupported xlsx edit action %q: expected set_cell, append_row, or add_sheet", in.Action)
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

const xlsxRootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
	`</Relationships>`

const xlsxStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
	`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
	`<fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts>` +
	`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
	`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
	`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
	`<cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs>` +
	`</styleSheet>`
