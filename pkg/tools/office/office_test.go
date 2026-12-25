// SPDX-License-Identifier: MIT

package office

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/internal/config"
	"github.com/midhatn/harmony_mcp/internal/platform"
	"github.com/midhatn/harmony_mcp/internal/policy"
	"github.com/midhatn/harmony_mcp/pkg/tools"
)

func setupOfficeTestSession(t *testing.T, profile string, allowed, denied []string) (*mcp.ClientSession, *policy.Engine) {
	t.Helper()
	cfg := config.DefaultConfig().Policy
	cfg.AuditLogPath = ""
	if profile != "" {
		cfg.Profile = profile
	}
	cfg.AllowedPaths = allowed
	cfg.DeniedPaths = denied
	pol, err := policy.New(cfg)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	t.Cleanup(func() { _ = pol.Close() })

	srv := mcp.NewServer(&mcp.Implementation{Name: "office-test", Version: "1.3.0"}, nil)
	deps := tools.Dependencies{
		Policy:    pol,
		Platform:  platform.New(),
		Transport: "http",
		Registry:  tools.NewRegistry(),
		Tracker:   tools.NewExecutionTracker(),
	}
	tools.RegisterBatch(srv, deps)
	Register(srv, deps)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("srv.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "office-client", Version: "1.3.0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, pol
}

func callOfficeTool[Out any](t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) Out {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) error: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%s) returned tool error: %+v", name, res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal StructuredContent for %s: %v", name, err)
	}
	var out Out
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal %s output: %v (%s)", name, err, string(raw))
	}
	return out
}

func callOfficeToolExpectError(t *testing.T, sess *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		return err.Error()
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected %s(%v) to fail, but it succeeded: %+v", name, args, res)
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestDocxCreateInspectReadEditRoundTripAndArabic(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	docPath := filepath.Join(root, "reports", "arabic_report.docx")
	arabicTitle := "تقرير الربع الرابع ٢٠٢٦"
	arabicPara := "مَرْحَبًا بِالْعَالَمِ — اختبار UTF-8 مع رموز <tag> & \"quotes\""

	created := callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":  docPath,
		"title": arabicTitle,
		"rtl":   true,
		"blocks": []map[string]any{
			{"text": "Executive Summary", "style": "Heading2"},
		},
		"paragraphs": []string{
			arabicPara,
			"Revenue grew 25% year-over-year.",
		},
		"tables": [][][]string{
			{
				{"القسم", "Q3", "Q4"},
				{"الهندسة", "120", "150"},
			},
		},
	})
	if created.Format != "docx" || created.BytesWritten <= 0 {
		t.Fatalf("unexpected create output: %+v", created)
	}

	// Creating again without overwrite=true must fail.
	errMsg := callOfficeToolExpectError(t, sess, "office_create", map[string]any{
		"path":       docPath,
		"paragraphs": []string{"clobber"},
	})
	if !strings.Contains(errMsg, "already exists") {
		t.Fatalf("expected already exists error, got %q", errMsg)
	}

	// Inspect structure: headings, tables, RTL, metadata.
	insp := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{
		"path": docPath,
	})
	if insp.Format != "docx" || insp.Docx == nil {
		t.Fatalf("unexpected inspect output: %+v", insp)
	}
	if insp.Metadata == nil || insp.Metadata.Title != arabicTitle {
		t.Fatalf("expected metadata title %q, got %+v", arabicTitle, insp.Metadata)
	}
	if !insp.Docx.HasRTL || insp.Docx.ParagraphCount != 4 || insp.Docx.TableCount != 1 {
		t.Fatalf("unexpected docx stats: %+v", insp.Docx)
	}
	if len(insp.Docx.Headings) != 2 || insp.Docx.Headings[0].Text != arabicTitle || insp.Docx.Headings[1].Level != 2 {
		t.Fatalf("unexpected docx headings: %+v", insp.Docx.Headings)
	}
	if len(insp.Docx.Tables) != 1 || insp.Docx.Tables[0].Rows != 2 || insp.Docx.Tables[0].Cols != 3 || insp.Docx.Tables[0].HeaderPreview[0] != "القسم" {
		t.Fatalf("unexpected docx table summary: %+v", insp.Docx.Tables)
	}

	// Read full document and verify exact Arabic + special XML chars round-trip.
	rd := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path": docPath,
	})
	if rd.Docx == nil || len(rd.Docx.Paragraphs) != 4 {
		t.Fatalf("unexpected docx read: %+v", rd)
	}
	if rd.Docx.Paragraphs[2].Text != arabicPara || !utf8.ValidString(rd.Docx.Paragraphs[2].Text) {
		t.Fatalf("Arabic round-trip mismatch: got %q want %q", rd.Docx.Paragraphs[2].Text, arabicPara)
	}
	if len(rd.Docx.Tables) != 1 || rd.Docx.Tables[0].Rows[1][0] != "الهندسة" {
		t.Fatalf("unexpected docx table content: %+v", rd.Docx.Tables)
	}

	// Edit 1: append_paragraph (Arabic).
	ed1 := callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   docPath,
		"action": "append_paragraph",
		"text":   "الخلاصة النهائية: نجاح كامل",
		"style":  "Heading2",
		"rtl":    true,
	})
	if ed1.Changed != 1 {
		t.Fatalf("unexpected append_paragraph output: %+v", ed1)
	}

	// Verify <w:sectPr> remains the last child of <w:body> after append_paragraph AND RTL attributes are present.
	z, err := openSafeZip(docPath, defaultZipLimits)
	if err != nil {
		t.Fatalf("re-open edited docx: %v", err)
	}
	rawDoc, err := z.readXMLPart("word/document.xml")
	_ = z.Close()
	if err != nil {
		t.Fatalf("read edited document.xml: %v", err)
	}
	if !strings.Contains(string(rawDoc), `<w:bidi/>`) || !strings.Contains(string(rawDoc), `<w:rtl/>`) {
		t.Fatalf("expected w:bidi and w:rtl in Arabic RTL docx XML, got: %s", string(rawDoc))
	}
	_, _, _, _, bodyChildren, err := scanDirectChildren(rawDoc, "body")
	if err != nil || len(bodyChildren) == 0 || bodyChildren[len(bodyChildren)-1].LocalName != "sectPr" {
		t.Fatalf("expected w:sectPr to remain last child of w:body, got %+v (err=%v)", bodyChildren, err)
	}

	// Edit 2: replace_paragraph by 1-based index (preserves style).
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":            docPath,
		"action":          "replace_paragraph",
		"paragraph_index": 4,
		"new_text":        "Revenue grew 42% year-over-year.",
	})

	// Edit 3: replace_text across paragraph.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":     docPath,
		"action":   "replace_text",
		"old_text": "42%",
		"new_text": "50%",
	})

	// Edit 4: append_table.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   docPath,
		"action": "append_table",
		"rtl":    true,
		"rows": [][]string{
			{"المؤشر", "القيمة"},
			{"النمو", "50%"},
		},
	})

	rdAfter := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path": docPath,
	})
	if len(rdAfter.Docx.Paragraphs) != 5 {
		t.Fatalf("expected 5 paragraphs after edits, got %d", len(rdAfter.Docx.Paragraphs))
	}
	if rdAfter.Docx.Paragraphs[3].Text != "Revenue grew 50% year-over-year." {
		t.Fatalf("unexpected replaced paragraph: %+v", rdAfter.Docx.Paragraphs[3])
	}
	if rdAfter.Docx.Paragraphs[4].Text != "الخلاصة النهائية: نجاح كامل" || rdAfter.Docx.Paragraphs[4].Style != "Heading2" {
		t.Fatalf("unexpected appended paragraph: %+v", rdAfter.Docx.Paragraphs[4])
	}
	if len(rdAfter.Docx.Tables) != 2 || rdAfter.Docx.Tables[1].Rows[1][0] != "النمو" {
		t.Fatalf("expected 2 tables after append_table, got %+v", rdAfter.Docx.Tables)
	}

	// Range read: paragraphs 2..3 only.
	rdSlice := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":        docPath,
		"start_index": 2,
		"end_index":   3,
	})
	if len(rdSlice.Docx.Paragraphs) != 2 || rdSlice.Docx.Paragraphs[0].Index != 2 || !rdSlice.Truncated {
		t.Fatalf("unexpected sliced docx read: %+v", rdSlice)
	}
}

func TestDocxSplitRunsTrackedDeletionsAndUntouchedPartPreservation(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)
	docPath := filepath.Join(root, "split_runs.docx")

	docXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:body>` +
		`<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr>` +
		`<w:r><w:t>Hel</w:t></w:r><w:r><w:t>lo </w:t></w:r><w:del><w:r><w:delText>OLD</w:delText></w:r></w:del><w:r><w:t>World</w:t></w:r>` +
		`</w:p><w:sectPr/></w:body></w:document>`
	customPayload := []byte("<custom>preserve-me-100%</custom>")

	zipBytes, err := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(docxContentTypesXML)},
		{Name: "_rels/.rels", Data: []byte(docxRootRelsXML)},
		{Name: "word/_rels/document.xml.rels", Data: []byte(docxDocRelsXML)},
		{Name: "word/styles.xml", Data: []byte(docxStylesXML)},
		{Name: "word/document.xml", Data: []byte(docXML)},
		{Name: "customXml/item1.xml", Data: customPayload},
	})
	if err != nil {
		t.Fatalf("buildZipArchive: %v", err)
	}
	if err := os.WriteFile(docPath, zipBytes, 0o644); err != nil {
		t.Fatalf("write split_runs.docx: %v", err)
	}

	// Read must coalesce split runs and ignore <w:delText>.
	rd := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": docPath})
	if len(rd.Docx.Paragraphs) != 1 || rd.Docx.Paragraphs[0].Text != "Hello World" {
		t.Fatalf("expected coalesced 'Hello World' without deleted text, got %+v", rd.Docx.Paragraphs)
	}

	// Cross-run replace_text must match "Hello World" even though it spanned 3 <w:r> elements.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":     docPath,
		"action":   "replace_text",
		"old_text": "Hello World",
		"new_text": "Hello Harmony",
	})

	rd2 := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": docPath})
	if rd2.Docx.Paragraphs[0].Text != "Hello Harmony" || rd2.Docx.Paragraphs[0].Style != "Heading1" {
		t.Fatalf("cross-run replace failed: %+v", rd2.Docx.Paragraphs[0])
	}

	// Untouched customXml/item1.xml must be preserved verbatim.
	z, err := openSafeZip(docPath, defaultZipLimits)
	if err != nil {
		t.Fatalf("re-open docx: %v", err)
	}
	gotCustom, err := z.readEntry("customXml/item1.xml")
	_ = z.Close()
	if err != nil || !bytes.Equal(gotCustom, customPayload) {
		t.Fatalf("untouched zip entry lost or altered: err=%v got=%q", err, string(gotCustom))
	}
}

func TestXlsxCreateInspectReadEditRoundTripSharedStringsAndArabic(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	xlsxPath := filepath.Join(root, "sheets", "budget.xlsx")
	created := callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":  xlsxPath,
		"title": "ميزانية ٢٠٢٦",
		"rtl":   true,
		"sheets": []map[string]any{
			{
				"name": "البيانات",
				"rows": [][]string{
					{"البند", "الكود", "المبلغ"},
					{"خوادم", "00123", "1500.5"},
					{"تراخيص", "00456", "250"},
				},
			},
			{
				"name": "Summary",
				"rows": [][]string{
					{"Metric", "Value"},
					{"Total", "1750.5"},
				},
			},
		},
	})
	if created.Format != "xlsx" || created.BytesWritten <= 0 {
		t.Fatalf("unexpected xlsx create: %+v", created)
	}

	insp := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": xlsxPath})
	if insp.Xlsx == nil || insp.Xlsx.SheetCount != 2 {
		t.Fatalf("unexpected xlsx inspect: %+v", insp)
	}
	if insp.Xlsx.Sheets[0].Name != "البيانات" || insp.Xlsx.Sheets[0].Dimension != "A1:C3" || insp.Xlsx.Sheets[0].Headers[0] != "البند" {
		t.Fatalf("unexpected sheet 1 summary: %+v", insp.Xlsx.Sheets[0])
	}
	// Verify rightToLeft="1" XML attribute on RTL Arabic worksheet.
	xz, err := openSafeZip(xlsxPath, defaultZipLimits)
	if err != nil {
		t.Fatalf("openSafeZip(xlsx): %v", err)
	}
	rawWS, err := xz.readXMLPart("xl/worksheets/sheet1.xml")
	_ = xz.Close()
	if err != nil || !strings.Contains(string(rawWS), `rightToLeft="1"`) {
		t.Fatalf("expected rightToLeft=\"1\" in RTL xlsx worksheet XML (err=%v): %s", err, string(rawWS))
	}

	// Read by Arabic sheet name + A1 range.
	rd := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  xlsxPath,
		"sheet": "البيانات",
		"range": "A1:C3",
	})
	if rd.Xlsx == nil || len(rd.Xlsx.Rows) != 3 || rd.Xlsx.Rows[1][1] != "00123" || rd.Xlsx.Rows[1][2] != "1500.5" {
		t.Fatalf("unexpected xlsx read: %+v", rd.Xlsx)
	}

	// Read second sheet by 1-based index string "2" and single cell B2.
	rd2 := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  xlsxPath,
		"sheet": "2",
		"range": "B2",
	})
	if rd2.Xlsx.Sheet != "Summary" || len(rd2.Xlsx.Rows) != 1 || rd2.Xlsx.Rows[0][0] != "1750.5" {
		t.Fatalf("unexpected xlsx sheet-2 read: %+v", rd2.Xlsx)
	}

	// Edit 1: set_cell with formula on Arabic sheet.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":    xlsxPath,
		"action":  "set_cell",
		"sheet":   "البيانات",
		"cell":    "C4",
		"formula": "SUM(C2:C3)",
	})

	// Edit 2: append_row on Summary sheet.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   xlsxPath,
		"action": "append_row",
		"sheet":  "Summary",
		"values": []string{"حالة", "مكتمل"},
	})

	// Edit 3: add_sheet.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   xlsxPath,
		"action": "add_sheet",
		"sheet":  "Q4_Notes",
		"rows": [][]string{
			{"Author", "Note"},
			{"Harmony", "All verified"},
		},
	})

	rdFormula := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  xlsxPath,
		"sheet": "البيانات",
		"range": "C4",
	})
	if rdFormula.Xlsx.Formulas["C4"] != "SUM(C2:C3)" {
		t.Fatalf("expected formula SUM(C2:C3) in C4, got %+v", rdFormula.Xlsx)
	}

	rdSum := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  xlsxPath,
		"sheet": "Summary",
	})
	if len(rdSum.Xlsx.Rows) != 3 || rdSum.Xlsx.Rows[2][1] != "مكتمل" {
		t.Fatalf("unexpected Summary rows after append_row: %+v", rdSum.Xlsx.Rows)
	}

	inspAfter := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": xlsxPath})
	if inspAfter.Xlsx.SheetCount != 3 || inspAfter.Xlsx.Sheets[2].Name != "Q4_Notes" {
		t.Fatalf("expected 3rd sheet Q4_Notes, got %+v", inspAfter.Xlsx.Sheets)
	}

	// Duplicate or invalid sheet names must fail.
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   xlsxPath,
		"action": "add_sheet",
		"sheet":  "summary",
	})
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   xlsxPath,
		"action": "add_sheet",
		"sheet":  "Bad/Name",
	})
}

func TestXlsxSharedStringsAndStylePreservation(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)
	xlsxPath := filepath.Join(root, "shared_strings.xlsx")

	ctXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
		`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>` +
		`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
		`</Types>`
	wbXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<sheets><sheet name="Main" sheetId="1" r:id="rId1"/></sheets></workbook>`
	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>` +
		`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
		`</Relationships>`
	sstXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="2" uniqueCount="2">` +
		`<si><t>اسم المشروع</t></si>` +
		`<si><r><t>Rich </t></r><r><t>Arabic هارموني</t></r><rPh sb="0" eb="1"><t>PHONETIC</t></rPh></si>` +
		`</sst>`
	wsXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:x14ac="http://schemas.microsoft.com/office/spreadsheetml/2009/9/ac">` +
		`<dimension ref="A1:C1"/>` +
		`<sheetData>` +
		`<row r="1" x14ac:dyDescent="0.25"><c r="A1" t="s" s="1"><v>0</v></c><c r="B1" t="s" s="2"><v>1</v></c><c r="C1" t="b"><v>1</v></c></row>` +
		`</sheetData></worksheet>`

	rawZip, err := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(ctXML)},
		{Name: "_rels/.rels", Data: []byte(xlsxRootRelsXML)},
		{Name: "xl/workbook.xml", Data: []byte(wbXML)},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(wbRels)},
		{Name: "xl/sharedStrings.xml", Data: []byte(sstXML)},
		{Name: "xl/styles.xml", Data: []byte(xlsxStylesXML)},
		{Name: "xl/worksheets/sheet1.xml", Data: []byte(wsXML)},
	})
	if err != nil {
		t.Fatalf("buildZipArchive: %v", err)
	}
	if err := os.WriteFile(xlsxPath, rawZip, 0o644); err != nil {
		t.Fatalf("write xlsx: %v", err)
	}

	rd := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": xlsxPath})
	if len(rd.Xlsx.Rows) != 1 || rd.Xlsx.Rows[0][0] != "اسم المشروع" || rd.Xlsx.Rows[0][1] != "Rich Arabic هارموني" || rd.Xlsx.Rows[0][2] != "TRUE" {
		t.Fatalf("sharedStrings/richText/bool read mismatch: %+v", rd.Xlsx.Rows)
	}

	// Edit B1 -> untouched A1 (t="s") and B1's style s="2" must survive.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   xlsxPath,
		"action": "set_cell",
		"cell":   "B1",
		"value":  "Updated",
	})
	rdAfter := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": xlsxPath})
	if rdAfter.Xlsx.Rows[0][0] != "اسم المشروع" || rdAfter.Xlsx.Rows[0][1] != "Updated" {
		t.Fatalf("after set_cell mismatch: %+v", rdAfter.Xlsx.Rows)
	}

	z, err := openSafeZip(xlsxPath, defaultZipLimits)
	if err != nil {
		t.Fatalf("openSafeZip: %v", err)
	}
	gotWS, err := z.readXMLPart("xl/worksheets/sheet1.xml")
	_ = z.Close()
	if err != nil {
		t.Fatalf("read edited sheet1.xml: %v", err)
	}
	if !strings.Contains(string(gotWS), `r="B1" s="2"`) || !strings.Contains(string(gotWS), `x14ac:dyDescent="0.25"`) {
		t.Fatalf("expected style s=2 and x14ac attr preserved, got: %s", string(gotWS))
	}
}

func TestPptxCreateInspectReadEditRoundTripAndArabic(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	pptxPath := filepath.Join(root, "decks", "launch.pptx")
	created := callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":  pptxPath,
		"title": "عرض هارموني",
		"rtl":   true,
		"slides": []map[string]any{
			{
				"title": "الإطلاق الرسمي v1.3",
				"body":  []string{"أدوات Office أصلية بلغة Go", "حماية كاملة من Zip-Bomb و XXE"},
				"notes": "ملاحظات المتحدث للشريحة الأولى",
			},
			{
				"title": "Architecture",
				"body":  []string{"Pure standard library", "Zero CGO"},
			},
		},
	})
	if created.Format != "pptx" || created.BytesWritten <= 0 {
		t.Fatalf("unexpected pptx create: %+v", created)
	}

	insp := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": pptxPath})
	if insp.Pptx == nil || insp.Pptx.SlideCount != 2 {
		t.Fatalf("unexpected pptx inspect: %+v", insp)
	}
	if insp.Pptx.Slides[0].Title != "الإطلاق الرسمي v1.3" || !insp.Pptx.Slides[0].HasNotes {
		t.Fatalf("unexpected slide 1 summary: %+v", insp.Pptx.Slides[0])
	}
	if insp.Pptx.Slides[1].Title != "Architecture" || insp.Pptx.Slides[1].HasNotes {
		t.Fatalf("unexpected slide 2 summary: %+v", insp.Pptx.Slides[1])
	}

	// Read all slides with notes.
	rd := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": pptxPath})
	if len(rd.Pptx.Slides) != 2 || rd.Pptx.Slides[0].Notes != "ملاحظات المتحدث للشريحة الأولى" {
		t.Fatalf("unexpected pptx read: %+v", rd.Pptx)
	}

	// Read slide 1 without notes.
	rdNoNotes := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":          pptxPath,
		"slide_index":   1,
		"include_notes": false,
	})
	if len(rdNoNotes.Pptx.Slides) != 1 || rdNoNotes.Pptx.Slides[0].Notes != "" {
		t.Fatalf("expected notes omitted when include_notes=false, got %+v", rdNoNotes.Pptx)
	}

	// Edit 1: append_slide with notes.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   pptxPath,
		"action": "append_slide",
		"title":  "النتائج النهائية",
		"body":   []string{"أداء مستقر", "توافق مع Windows و Linux و macOS"},
		"notes":  "تأكيد الاختبارات",
		"rtl":    true,
	})

	// Edit 2: update_slide on slide 2 (title + body + newly created notesSlide!).
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":        pptxPath,
		"action":      "update_slide",
		"slide_index": 2,
		"title":       "Updated Architecture",
		"body":        []string{"archive/zip + encoding/xml", "Atomic writes"},
		"notes":       "Added speaker notes to slide 2",
	})

	// Edit 3: update_slide find-and-replace on slide 1.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":        pptxPath,
		"action":      "update_slide",
		"slide_index": 1,
		"old_text":    "v1.3",
		"new_text":    "v1.3.0",
	})

	rdAfter := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": pptxPath})
	if rdAfter.Pptx.TotalSlides != 3 || len(rdAfter.Pptx.Slides) != 3 {
		t.Fatalf("expected 3 slides after edits, got %+v", rdAfter.Pptx)
	}
	if rdAfter.Pptx.Slides[0].Title != "الإطلاق الرسمي v1.3.0" {
		t.Fatalf("expected slide 1 title updated, got %+v", rdAfter.Pptx.Slides[0])
	}
	if rdAfter.Pptx.Slides[1].Title != "Updated Architecture" || rdAfter.Pptx.Slides[1].Notes != "Added speaker notes to slide 2" {
		t.Fatalf("expected slide 2 title+notes updated, got %+v", rdAfter.Pptx.Slides[1])
	}
	if rdAfter.Pptx.Slides[2].Title != "النتائج النهائية" || rdAfter.Pptx.Slides[2].Notes != "تأكيد الاختبارات" {
		t.Fatalf("expected slide 3 appended with Arabic text+notes, got %+v", rdAfter.Pptx.Slides[2])
	}
	// Verify rtl="1" XML attribute on Arabic RTL slide.
	pz, err := openSafeZip(pptxPath, defaultZipLimits)
	if err != nil {
		t.Fatalf("openSafeZip(pptx): %v", err)
	}
	rawSlide1, err := pz.readXMLPart("ppt/slides/slide1.xml")
	_ = pz.Close()
	if err != nil || !strings.Contains(string(rawSlide1), `rtl="1"`) {
		t.Fatalf("expected rtl=\"1\" in RTL pptx slide1 XML (err=%v): %s", err, string(rawSlide1))
	}
}

func TestSecurityPathConfinementTraversalAndSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	denied := filepath.Join(workspace, "secret")
	for _, d := range []string{workspace, outside, denied} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Create a valid docx outside the workspace and inside denied subdir.
	outsideDoc := filepath.Join(outside, "confidential.docx")
	deniedDoc := filepath.Join(denied, "private.docx")
	insideDoc := filepath.Join(workspace, "ok.docx")
	for _, p := range []string{outsideDoc, deniedDoc, insideDoc} {
		if _, _, err := createDocx(p, officeCreateInput{Path: p, Paragraphs: []string{"secret"}, Overwrite: true}); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}

	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{workspace}, []string{denied})

	// 1. Reject ".." path traversal segments (POSIX & Windows separators).
	for _, bad := range []string{
		filepath.Join(workspace, "..", "outside", "confidential.docx"),
		workspace + `/../outside/confidential.docx`,
		workspace + `\..\outside\confidential.docx`,
		workspace + `/sub/../../outside/confidential.docx`,
		workspace + "/evil\x00.docx",
	} {
		msg := callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": bad})
		if !strings.Contains(msg, "traversal") && !strings.Contains(msg, "forbidden") && !strings.Contains(msg, "permitted") {
			t.Fatalf("unexpected error for traversal %q: %q", bad, msg)
		}
		callOfficeToolExpectError(t, sess, "office_create", map[string]any{"path": bad, "paragraphs": []string{"x"}})
	}

	// 2. Reject outside allowed_paths & inside denied_paths.
	callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": outsideDoc})
	callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": deniedDoc})
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   deniedDoc,
		"action": "append_paragraph",
		"text":   "nope",
	})

	// 3. Reject unsupported non-office extensions.
	callOfficeToolExpectError(t, sess, "office_create", map[string]any{
		"path":       filepath.Join(workspace, "script.sh"),
		"paragraphs": []string{"#!/bin/sh"},
	})
	callOfficeToolExpectError(t, sess, "office_read", map[string]any{
		"path": filepath.Join(workspace, "notes.txt"),
	})

	// 4. Symlink escape & leaf-symlink write protection.
	escapeLink := filepath.Join(workspace, "escape.docx")
	if err := os.Symlink(outsideDoc, escapeLink); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}
	callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": escapeLink})
	callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": escapeLink})
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   escapeLink,
		"action": "append_paragraph",
		"text":   "escape",
	})

	// Leaf symlink even to an in-workspace file must be refused on write (office_edit / office_create).
	localLink := filepath.Join(workspace, "alias.docx")
	if err := os.Symlink(insideDoc, localLink); err != nil {
		t.Skipf("local symlink creation unavailable: %v", err)
	}
	msg := callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   localLink,
		"action": "append_paragraph",
		"text":   "via-symlink",
	})
	if !strings.Contains(msg, "symbolic link") {
		t.Fatalf("expected symbolic link write rejection, got %q", msg)
	}
	callOfficeToolExpectError(t, sess, "office_create", map[string]any{
		"path":       localLink,
		"overwrite":  true,
		"paragraphs": []string{"clobber"},
	})

	// Directory symlink into denied subdir must block creation inside it.
	dirLink := filepath.Join(workspace, "sneaky_dir")
	if err := os.Symlink(denied, dirLink); err == nil {
		callOfficeToolExpectError(t, sess, "office_create", map[string]any{
			"path":       filepath.Join(dirLink, "new.docx"),
			"paragraphs": []string{"escape"},
		})
	}
}

func writeRawZipWithArbitraryNames(t *testing.T, dst string, entries []struct {
	name string
	mode os.FileMode
	data []byte
}) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("CreateHeader(%q): %v", e.name, err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatalf("Write(%q): %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write zip %s: %v", dst, err)
	}
}

func TestSecurityZipSlipRejection(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	badEntryNames := []string{
		"../evil.txt",
		"word/../../evil.xml",
		"/etc/passwd",
		`word\document.xml`,
		"C:/Windows/win.ini",
		"word//document.xml",
	}
	for i, name := range badEntryNames {
		p := filepath.Join(root, fmt.Sprintf("zipslip_%d.docx", i))
		writeRawZipWithArbitraryNames(t, p, []struct {
			name string
			mode os.FileMode
			data []byte
		}{
			{name: name, data: []byte("boom")},
		})
		if _, err := openSafeZip(p, defaultZipLimits); !errors.Is(err, ErrZipSlip) {
			t.Fatalf("expected ErrZipSlip for entry %q, got %v", name, err)
		}
		callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": p})
		callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": p})
	}

	// Symlink entry inside ZIP archive must be rejected.
	symZip := filepath.Join(root, "symlink_entry.docx")
	writeRawZipWithArbitraryNames(t, symZip, []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{name: "word/document.xml", mode: os.ModeSymlink | 0o777, data: []byte("/etc/passwd")},
	})
	if _, err := openSafeZip(symZip, defaultZipLimits); !errors.Is(err, ErrZipSlip) {
		t.Fatalf("expected ErrZipSlip for symlink zip entry, got %v", err)
	}

	// Malicious relationship Target="../../etc/passwd" inside xlsx must be rejected.
	relSlip := filepath.Join(root, "rel_slip.xlsx")
	wbXML := `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S1" sheetId="1" r:id="rId1"/></sheets></workbook>`
	badRels := `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="../../../etc/passwd"/></Relationships>`
	raw, _ := buildZipArchive([]zipPart{
		{Name: "xl/workbook.xml", Data: []byte(wbXML)},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(badRels)},
	})
	if err := os.WriteFile(relSlip, raw, 0o644); err != nil {
		t.Fatalf("write rel_slip.xlsx: %v", err)
	}
	msg := callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": relSlip})
	if !strings.Contains(msg, "zip-slip") {
		t.Fatalf("expected zip-slip error for rel traversal, got %q", msg)
	}
}

func TestSecurityZipBombProtection(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	// 1. High compression ratio zip bomb (512 KiB zeros -> ~550 bytes compressed, ratio ~950:1 > 100:1).
	ratioBomb := filepath.Join(root, "ratio_bomb.docx")
	zeros := bytes.Repeat([]byte("0"), 512*1024)
	writeRawZipWithArbitraryNames(t, ratioBomb, []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{name: "word/document.xml", data: zeros},
	})
	if _, err := openSafeZip(ratioBomb, defaultZipLimits); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for high compression ratio, got %v", err)
	}
	msg := callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": ratioBomb})
	if !strings.Contains(msg, "zip-bomb") {
		t.Fatalf("expected zip-bomb error via MCP tool, got %q", msg)
	}

	// 2. Entry count cap (> 2000 entries against defaultZipLimits).
	manyEntries := filepath.Join(root, "many_entries.docx")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := 0; i < defaultZipLimits.MaxEntries+5; i++ {
		w, err := zw.Create(fmt.Sprintf("p/%d.xml", i))
		if err != nil {
			t.Fatalf("Create entry %d: %v", i, err)
		}
		_, _ = w.Write([]byte("x"))
	}
	_ = zw.Close()
	if err := os.WriteFile(manyEntries, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write many_entries.docx: %v", err)
	}
	if _, err := openSafeZip(manyEntries, defaultZipLimits); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for entry count cap, got %v", err)
	}

	// 3. Total uncompressed bytes cap (using low custom limits to test streaming & total limits fast).
	sizeBomb := filepath.Join(root, "size_bomb.docx")
	// Random-ish incompressible-looking data that stays well under ratio limit but exceeds custom byte cap.
	payload := make([]byte, 8192)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xFF)
	}
	writeRawZipWithArbitraryNames(t, sizeBomb, []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{name: "a.bin", data: payload},
		{name: "b.bin", data: payload},
	})
	tight := defaultZipLimits
	tight.MaxTotalUncompressed = 10000
	if _, err := openSafeZip(sizeBomb, tight); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for total uncompressed bytes cap, got %v", err)
	}
	tightEntry := defaultZipLimits
	tightEntry.MaxEntryBytes = 4096
	if _, err := openSafeZip(sizeBomb, tightEntry); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for single-entry bytes cap, got %v", err)
	}
	tightArchive := defaultZipLimits
	tightArchive.MaxArchiveBytes = 100
	if _, err := openSafeZip(sizeBomb, tightArchive); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for archive file size cap, got %v", err)
	}
}

func TestSecurityXXEAndXMLDoSRejection(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	// 1. Classic XXE external entity in word/document.xml.
	xxeDoc := filepath.Join(root, "xxe.docx")
	xxeXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<!DOCTYPE foo [ <!ENTITY xxe SYSTEM "file:///etc/passwd"> ]>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>&xxe;</w:t></w:r></w:p></w:body></w:document>`
	rawXXE, _ := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(docxContentTypesXML)},
		{Name: "_rels/.rels", Data: []byte(docxRootRelsXML)},
		{Name: "word/document.xml", Data: []byte(xxeXML)},
	})
	if err := os.WriteFile(xxeDoc, rawXXE, 0o644); err != nil {
		t.Fatalf("write xxe.docx: %v", err)
	}
	msg := callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": xxeDoc})
	if !strings.Contains(msg, "unsafe XML") && !strings.Contains(msg, "DOCTYPE") {
		t.Fatalf("expected XXE/DOCTYPE rejection, got %q", msg)
	}
	callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": xxeDoc})
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":   xxeDoc,
		"action": "append_paragraph",
		"text":   "x",
	})

	// 2. Billion laughs internal entity expansion in xlsx sharedStrings.xml.
	lolXlsx := filepath.Join(root, "billion_laughs.xlsx")
	lolXML := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<!DOCTYPE lolz [<!ENTITY lol "lol"><!ENTITY lol2 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">]>` +
		`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>&lol2;</t></si></sst>`
	if err := validateXMLSafe([]byte(lolXML), defaultZipLimits.MaxXMLDepth); !errors.Is(err, ErrUnsafeXML) {
		t.Fatalf("expected ErrUnsafeXML for billion laughs DTD, got %v", err)
	}
	rawLol, _ := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(docxContentTypesXML)},
		{Name: "xl/workbook.xml", Data: []byte(`<?xml version="1.0"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S1" sheetId="1" r:id="rId1"/></sheets></workbook>`)},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`)},
		{Name: "xl/worksheets/sheet1.xml", Data: buildXlsxWorksheetXML([][]string{{"ok"}}, false)},
		{Name: "xl/sharedStrings.xml", Data: []byte(lolXML)},
	})
	if err := os.WriteFile(lolXlsx, rawLol, 0o644); err != nil {
		t.Fatalf("write billion_laughs.xlsx: %v", err)
	}
	callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": lolXlsx})

	// 3. Deep XML nesting DoS (> 128 levels).
	var deep strings.Builder
	deep.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	for i := 0; i < 160; i++ {
		deep.WriteString("<a>")
	}
	deep.WriteString("x")
	for i := 0; i < 160; i++ {
		deep.WriteString("</a>")
	}
	if err := validateXMLSafe([]byte(deep.String()), defaultZipLimits.MaxXMLDepth); !errors.Is(err, ErrUnsafeXML) {
		t.Fatalf("expected ErrUnsafeXML for deep nesting, got %v", err)
	}

	// 4. Invalid UTF-8 bytes in XML.
	if err := validateXMLSafe([]byte("<root>\xff\xfe</root>"), defaultZipLimits.MaxXMLDepth); !errors.Is(err, ErrUnsafeXML) {
		t.Fatalf("expected ErrUnsafeXML for invalid UTF-8 XML, got %v", err)
	}

	// 5. XXE in docProps/core.xml must fail closed on office_inspect (never silently ignored).
	coreXXEDoc := filepath.Join(root, "core_xxe.docx")
	rawCoreXXE, _ := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(docxContentTypesXML)},
		{Name: "_rels/.rels", Data: []byte(docxRootRelsXML)},
		{Name: "word/document.xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>ok</w:t></w:r></w:p></w:body></w:document>`)},
		{Name: "docProps/core.xml", Data: []byte(`<?xml version="1.0"?><!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/passwd">]><cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties">&e;</cp:coreProperties>`)},
	})
	if err := os.WriteFile(coreXXEDoc, rawCoreXXE, 0o644); err != nil {
		t.Fatalf("write core_xxe.docx: %v", err)
	}
	coreMsg := callOfficeToolExpectError(t, sess, "office_inspect", map[string]any{"path": coreXXEDoc})
	if !strings.Contains(coreMsg, "unsafe XML") && !strings.Contains(coreMsg, "DOCTYPE") {
		t.Fatalf("expected fail-closed XXE error for docProps/core.xml, got %q", coreMsg)
	}
}

func TestEdgeCasesSelfClosingContainersSlideTablesAndOrdering(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	// 1. Blank Excel workbook with self-closing <sheetData/> (OfficeCLI BlankDocCreator format).
	blankXlsx := filepath.Join(root, "blank_selfclosing.xlsx")
	rawXlsx, err := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`)},
		{Name: "_rels/.rels", Data: []byte(xlsxRootRelsXML)},
		{Name: "xl/workbook.xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`)},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`)},
		{Name: "xl/worksheets/sheet1.xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>`)},
	})
	if err != nil {
		t.Fatalf("buildZipArchive(blank xlsx): %v", err)
	}
	if err := os.WriteFile(blankXlsx, rawXlsx, 0o644); err != nil {
		t.Fatalf("write blank xlsx: %v", err)
	}
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   blankXlsx,
		"action": "set_cell",
		"cell":   "B2",
		"value":  "بيانات",
	})
	rdBlank := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  blankXlsx,
		"range": "B2",
	})
	if len(rdBlank.Xlsx.Rows) != 1 || rdBlank.Xlsx.Rows[0][0] != "بيانات" {
		t.Fatalf("failed editing self-closing <sheetData/>: %+v", rdBlank.Xlsx)
	}

	// 2. Blank PowerPoint with self-closing <p:sldIdLst/> (OfficeCLI BlankDocCreator format) + append_slide.
	blankPptx := filepath.Join(root, "blank_selfclosing.pptx")
	rawPptx, err := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/><Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/><Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/></Types>`)},
		{Name: "_rels/.rels", Data: []byte(pptxRootRelsXML)},
		{Name: "ppt/presentation.xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst/><p:sldSz cx="12192000" cy="6858000"/></p:presentation>`)},
		{Name: "ppt/_rels/presentation.xml.rels", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/></Relationships>`)},
		{Name: "ppt/theme/theme1.xml", Data: []byte(pptxThemeXML)},
		{Name: "ppt/slideMasters/slideMaster1.xml", Data: []byte(pptxSlideMasterXML)},
		{Name: "ppt/slideMasters/_rels/slideMaster1.xml.rels", Data: []byte(pptxSlideMasterRelsXML)},
		{Name: "ppt/slideLayouts/slideLayout1.xml", Data: []byte(pptxSlideLayoutXML)},
		{Name: "ppt/slideLayouts/_rels/slideLayout1.xml.rels", Data: []byte(pptxSlideLayoutRelsXML)},
	})
	if err != nil {
		t.Fatalf("buildZipArchive(blank pptx): %v", err)
	}
	if err := os.WriteFile(blankPptx, rawPptx, 0o644); err != nil {
		t.Fatalf("write blank pptx: %v", err)
	}
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":   blankPptx,
		"action": "append_slide",
		"title":  "First Slide From Blank",
		"body":   []string{"Line 1"},
		"notes":  "Note 1",
	})
	rdPptx := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": blankPptx})
	if rdPptx.Pptx.TotalSlides != 1 || rdPptx.Pptx.Slides[0].Title != "First Slide From Blank" || rdPptx.Pptx.Slides[0].Notes != "Note 1" {
		t.Fatalf("failed append_slide on self-closing <p:sldIdLst/>: %+v", rdPptx.Pptx)
	}

	// 3. Multi-slide deck (11 slides) must preserve presentation.xml order (slide 2 before slide 10).
	deck11 := filepath.Join(root, "deck11.pptx")
	slides := make([]map[string]any, 11)
	for i := 0; i < 11; i++ {
		slides[i] = map[string]any{"title": fmt.Sprintf("Slide %02d", i+1)}
	}
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":   deck11,
		"slides": slides,
	})
	insp11 := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": deck11})
	if insp11.Pptx.SlideCount != 11 || insp11.Pptx.Slides[1].Title != "Slide 02" || insp11.Pptx.Slides[9].Title != "Slide 10" || insp11.Pptx.Slides[10].Title != "Slide 11" {
		t.Fatalf("slide ordering mismatch on 11-slide deck: %+v", insp11.Pptx.Slides)
	}

	// 4. Zip-slip inside slide notesSlide relationship must fail closed.
	badNotesPptx := filepath.Join(root, "bad_notes_rel.pptx")
	rawBadNotes, _ := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/></Types>`)},
		{Name: "ppt/presentation.xml", Data: []byte(`<?xml version="1.0"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`)},
		{Name: "ppt/_rels/presentation.xml.rels", Data: []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/></Relationships>`)},
		{Name: "ppt/slides/slide1.xml", Data: buildPptxSlideXML("T1", nil, nil)},
		{Name: "ppt/slides/_rels/slide1.xml.rels", Data: []byte(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/notesSlide" Target="../../../../etc/passwd"/></Relationships>`)},
	})
	if err := os.WriteFile(badNotesPptx, rawBadNotes, 0o644); err != nil {
		t.Fatalf("write bad_notes_rel.pptx: %v", err)
	}
	notesSlipMsg := callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": badNotesPptx})
	if !strings.Contains(notesSlipMsg, "zip-slip") {
		t.Fatalf("expected zip-slip error for notesSlide rel traversal, got %q", notesSlipMsg)
	}
}

func TestAutoRTLArabicScriptDetectionAndExplicitOverride(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	// 1. Omitting rtl on Arabic .docx, .xlsx, .pptx must auto-emit w:bidi/w:rtl, rightToLeft="1", and rtl="1".
	arDocx := filepath.Join(root, "auto_ar.docx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       arDocx,
		"title":      "تقرير تلقائي",
		"paragraphs": []string{"نص عربي بدون تمرير rtl"},
	})
	dz, err := openSafeZip(arDocx, defaultZipLimits)
	if err != nil {
		t.Fatalf("open auto_ar.docx: %v", err)
	}
	arDocXML, err := dz.readXMLPart("word/document.xml")
	_ = dz.Close()
	if err != nil || !strings.Contains(string(arDocXML), `<w:bidi/>`) || !strings.Contains(string(arDocXML), `<w:rtl/>`) {
		t.Fatalf("expected auto-RTL w:bidi/w:rtl when rtl omitted on Arabic docx (err=%v): %s", err, string(arDocXML))
	}

	arXlsx := filepath.Join(root, "auto_ar.xlsx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       arXlsx,
		"sheet_name": "ملخص",
		"rows":       [][]string{{"العنوان", "القيمة"}, {"اختبار", "100"}},
	})
	xz, err := openSafeZip(arXlsx, defaultZipLimits)
	if err != nil {
		t.Fatalf("open auto_ar.xlsx: %v", err)
	}
	arWSXML, err := xz.readXMLPart("xl/worksheets/sheet1.xml")
	_ = xz.Close()
	if err != nil || !strings.Contains(string(arWSXML), `rightToLeft="1"`) {
		t.Fatalf("expected auto-RTL rightToLeft=\"1\" when rtl omitted on Arabic xlsx (err=%v): %s", err, string(arWSXML))
	}

	arPptx := filepath.Join(root, "auto_ar.pptx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": arPptx,
		"slides": []map[string]any{
			{"title": "شريحة عربية تلقائية", "body": []string{"نقطة أولى"}, "notes": "ملاحظة عربية"},
		},
	})
	pz, err := openSafeZip(arPptx, defaultZipLimits)
	if err != nil {
		t.Fatalf("open auto_ar.pptx: %v", err)
	}
	arSlideXML, err := pz.readXMLPart("ppt/slides/slide1.xml")
	arNotesXML, errN := pz.readXMLPart("ppt/notesSlides/notesSlide1.xml")
	_ = pz.Close()
	if err != nil || !strings.Contains(string(arSlideXML), `rtl="1"`) || errN != nil || !strings.Contains(string(arNotesXML), `rtl="1"`) {
		t.Fatalf("expected auto-RTL rtl=\"1\" on Arabic pptx slide & notes (err=%v, errN=%v)", err, errN)
	}

	// 2. Explicitly passing rtl=false on Arabic content must suppress RTL attributes.
	noRtlDocx := filepath.Join(root, "explicit_ltr_ar.docx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       noRtlDocx,
		"rtl":        false,
		"paragraphs": []string{"نص عربي مع rtl=false"},
	})
	dz2, _ := openSafeZip(noRtlDocx, defaultZipLimits)
	ltrDocXML, _ := dz2.readXMLPart("word/document.xml")
	_ = dz2.Close()
	if strings.Contains(string(ltrDocXML), `<w:bidi/>`) || strings.Contains(string(ltrDocXML), `<w:rtl/>`) {
		t.Fatalf("expected rtl=false to suppress w:bidi/w:rtl, got: %s", string(ltrDocXML))
	}

	// 3. Pure English content with omitted rtl must stay LTR (no RTL attributes).
	enDocx := filepath.Join(root, "pure_en.docx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       enDocx,
		"title":      "English Report",
		"paragraphs": []string{"Hello world"},
	})
	dz3, _ := openSafeZip(enDocx, defaultZipLimits)
	enDocXML, _ := dz3.readXMLPart("word/document.xml")
	_ = dz3.Close()
	if strings.Contains(string(enDocXML), `<w:bidi/>`) || strings.Contains(string(enDocXML), `<w:rtl/>`) {
		t.Fatalf("expected pure English docx to omit RTL tags, got: %s", string(enDocXML))
	}
}

func TestSecuritySpoofedCompressedSizeDuplicateEntriesADSAndOutputBounds(t *testing.T) {
	root := t.TempDir()
	sess, _ := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)

	// 1. Spoofed CompressedSize64 in ZIP central directory must be rejected even if header ratio claims 1:1.
	spoofPath := filepath.Join(root, "spoofed_csize.docx")
	bombPayload := bytes.Repeat([]byte("A"), 512*1024)
	var rawBuf bytes.Buffer
	zw := zip.NewWriter(&rawBuf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := w.Write(bombPayload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	zipBytes := rawBuf.Bytes()
	// Patch central directory header CompressedSize (offset +20 from PK\x01\x02) to match 512 KiB.
	cdSig := []byte{0x50, 0x4b, 0x01, 0x02}
	cdIdx := bytes.Index(zipBytes, cdSig)
	if cdIdx < 0 || cdIdx+24 > len(zipBytes) {
		t.Fatalf("central directory signature not found")
	}
	binary.LittleEndian.PutUint32(zipBytes[cdIdx+20:cdIdx+24], uint32(len(bombPayload)))
	if err := os.WriteFile(spoofPath, zipBytes, 0o644); err != nil {
		t.Fatalf("write spoofed zip: %v", err)
	}
	if _, err := openSafeZip(spoofPath, defaultZipLimits); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for spoofed CompressedSize64 > archive size, got %v", err)
	}

	// 2. Padded archive + spoofed CompressedSize64 <= archive size: exact deflate byte counter catches true 500:1+ ratio!
	paddedSpoofPath := filepath.Join(root, "padded_spoof.docx")
	var padBuf bytes.Buffer
	pzw := zip.NewWriter(&padBuf)
	// First write an uncompressed 128 KiB padding entry so archive size > 128 KiB.
	padData := make([]byte, 128*1024)
	for i := range padData {
		padData[i] = byte((i*73 + 19) & 0xFF)
	}
	pw, _ := pzw.CreateHeader(&zip.FileHeader{Name: "media/pad.bin", Method: zip.Store})
	_, _ = pw.Write(padData)
	bw, _ := pzw.CreateHeader(&zip.FileHeader{Name: "word/document.xml", Method: zip.Deflate})
	_, _ = bw.Write(bytes.Repeat([]byte("Z"), 256*1024))
	_ = pzw.Close()
	paddedBytes := padBuf.Bytes()
	// Locate second CD header (word/document.xml) and spoof its CompressedSize to 20 KiB (within archive size, header ratio 12:1 < 100:1, true ratio > 900:1!).
	firstCD := bytes.Index(paddedBytes, cdSig)
	secondCD := bytes.Index(paddedBytes[firstCD+4:], cdSig)
	if firstCD < 0 || secondCD < 0 {
		t.Fatalf("expected two CD headers")
	}
	secondCD += firstCD + 4
	binary.LittleEndian.PutUint32(paddedBytes[secondCD+20:secondCD+24], 20*1024)
	if err := os.WriteFile(paddedSpoofPath, paddedBytes, 0o644); err != nil {
		t.Fatalf("write padded spoof zip: %v", err)
	}
	if z, err := openSafeZip(paddedSpoofPath, defaultZipLimits); err == nil {
		_, rErr := z.readEntry("word/document.xml")
		_ = z.Close()
		if !errors.Is(rErr, ErrZipBomb) {
			t.Fatalf("expected ErrZipBomb from exact compressed-byte accounting on padded spoof, got %v", rErr)
		}
	} else if !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb on padded spoof zip, got %v", err)
	}

	// 2b. Overlapping ZIP entries sharing the same compressed payload inside a padded archive must be rejected.
	overlapPath := filepath.Join(root, "overlapping_entries.docx")
	var ovBuf bytes.Buffer
	ozw := zip.NewWriter(&ovBuf)
	ow1, _ := ozw.CreateHeader(&zip.FileHeader{Name: "word/a.xml", Method: zip.Deflate})
	_, _ = ow1.Write(bytes.Repeat([]byte("X"), 8192))
	ow2, _ := ozw.CreateHeader(&zip.FileHeader{Name: "word/b.xml", Method: zip.Deflate})
	_, _ = ow2.Write(bytes.Repeat([]byte("Y"), 8192))
	_ = ozw.Close()
	ovBytes := ovBuf.Bytes()
	ovCD1 := bytes.Index(ovBytes, cdSig)
	ovCD2 := bytes.Index(ovBytes[ovCD1+4:], cdSig)
	if ovCD1 < 0 || ovCD2 < 0 {
		t.Fatalf("expected two CD headers for overlap test")
	}
	ovCD2 += ovCD1 + 4
	// Point entry 2's local header offset (+42 from PK\x01\x02) to entry 1's offset (0) so payloads overlap.
	binary.LittleEndian.PutUint32(ovBytes[ovCD2+42:ovCD2+46], 0)
	if err := os.WriteFile(overlapPath, ovBytes, 0o644); err != nil {
		t.Fatalf("write overlap zip: %v", err)
	}
	if _, err := openSafeZip(overlapPath, defaultZipLimits); !errors.Is(err, ErrZipBomb) {
		t.Fatalf("expected ErrZipBomb for overlapping zip entry payloads, got %v", err)
	}

	// 3. Duplicate case-insensitive ZIP entry names must be rejected (prevents shadowing).
	dupPath := filepath.Join(root, "duplicate_entries.docx")
	writeRawZipWithArbitraryNames(t, dupPath, []struct {
		name string
		mode os.FileMode
		data []byte
	}{
		{name: "word/document.xml", data: []byte("<a/>")},
		{name: "WORD/Document.XML", data: []byte("<b/>")},
	})
	if _, err := openSafeZip(dupPath, defaultZipLimits); !errors.Is(err, ErrZipSlip) {
		t.Fatalf("expected ErrZipSlip for duplicate case-insensitive zip entries, got %v", err)
	}

	// 4. Windows NTFS Alternate Data Stream (ADS) and invalid colons must be rejected.
	for _, adsPath := range []string{
		filepath.Join(root, "secret.txt:evil.docx"),
		`C:\workspace\secret.txt:hidden.xlsx`,
		"secret.txt:evil.pptx",
		"C:relative.docx",
	} {
		msg := callOfficeToolExpectError(t, sess, "office_read", map[string]any{"path": adsPath})
		if !strings.Contains(msg, "colon") && !strings.Contains(msg, "alternate data stream") && !strings.Contains(msg, "permitted") {
			t.Fatalf("expected ADS/colon rejection for %q, got %q", adsPath, msg)
		}
		callOfficeToolExpectError(t, sess, "office_create", map[string]any{"path": adsPath, "paragraphs": []string{"x"}})
	}

	// 5. Invalid value_type=number / value_type=bool / unknown value_type must fail instead of emitting corrupt xlsx XML.
	numXlsx := filepath.Join(root, "num_validate.xlsx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": numXlsx,
		"rows": [][]string{{"Val"}, {"10"}},
	})
	for _, badVal := range []string{"abc", "", "NaN", "Inf"} {
		msg := callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
			"path":       numXlsx,
			"action":     "set_cell",
			"cell":       "A2",
			"value":      badVal,
			"value_type": "number",
		})
		if !strings.Contains(msg, "invalid numeric value") {
			t.Fatalf("expected invalid numeric value error for %q, got %q", badVal, msg)
		}
	}
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":       numXlsx,
		"action":     "set_cell",
		"cell":       "A2",
		"value":      "maybe",
		"value_type": "bool",
	})
	callOfficeToolExpectError(t, sess, "office_edit", map[string]any{
		"path":       numXlsx,
		"action":     "set_cell",
		"cell":       "A2",
		"value":      "42",
		"value_type": "unknown_type",
	})
	// Valid numeric & bool overrides succeed.
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":       numXlsx,
		"action":     "set_cell",
		"cell":       "A2",
		"value":      " -3.14159 ",
		"value_type": "number",
	})
	callOfficeTool[officeEditOutput](t, sess, "office_edit", map[string]any{
		"path":       numXlsx,
		"action":     "set_cell",
		"cell":       "B2",
		"value":      "true",
		"value_type": "bool",
	})

	// 6. Strict MaxOutputBytes bounding on large first paragraph, large first table, large first xlsx row, and large first pptx slide.
	tinyCfg := config.DefaultConfig().Policy
	tinyCfg.AuditLogPath = ""
	tinyCfg.MaxOutputBytes = 256
	tinyCfg.AllowedPaths = []string{root}
	tinyPol, err := policy.New(tinyCfg)
	if err != nil {
		t.Fatalf("policy.New tiny: %v", err)
	}
	t.Cleanup(func() { _ = tinyPol.Close() })
	tinySrv := mcp.NewServer(&mcp.Implementation{Name: "office-tiny", Version: "1.3.0"}, nil)
	Register(tinySrv, tools.Dependencies{
		Policy:    tinyPol,
		Platform:  platform.New(),
		Transport: "http",
		Registry:  tools.NewRegistry(),
		Tracker:   tools.NewExecutionTracker(),
	})
	ct, st := mcp.NewInMemoryTransports()
	_, _ = tinySrv.Connect(context.Background(), st, nil)
	tinyClient := mcp.NewClient(&mcp.Implementation{Name: "office-tiny-client", Version: "1.3.0"}, nil)
	tinySess, err := tinyClient.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("tiny client connect: %v", err)
	}
	t.Cleanup(func() { _ = tinySess.Close() })

	bigArabic := strings.Repeat("مرحبا_العالم_", 100) // ~2.5 KB UTF-8

	// 6a. Large first paragraph in .docx returns UTF-8 truncated prefix (NOT empty!).
	bigParaDoc := filepath.Join(root, "big_para.docx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       bigParaDoc,
		"paragraphs": []string{bigArabic},
	})
	rdBigPara := callOfficeTool[officeReadOutput](t, tinySess, "office_read", map[string]any{"path": bigParaDoc})
	if !rdBigPara.Truncated || len(rdBigPara.Docx.Paragraphs) != 1 || rdBigPara.Docx.Paragraphs[0].Text == "" || !utf8.ValidString(rdBigPara.Docx.Paragraphs[0].Text) || len(rdBigPara.Docx.Paragraphs[0].Text) > 300 {
		t.Fatalf("expected non-empty UTF-8 bounded first paragraph, got %+v", rdBigPara)
	}

	// 6b. Large first table in .docx must NOT bypass MaxOutputBytes in StructuredContent.
	bigTblDoc := filepath.Join(root, "big_tbl.docx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":   bigTblDoc,
		"tables": [][][]string{{{bigArabic, bigArabic}}},
	})
	rdBigTbl := callOfficeTool[officeReadOutput](t, tinySess, "office_read", map[string]any{"path": bigTblDoc})
	rawBigTbl, _ := json.Marshal(rdBigTbl)
	if !rdBigTbl.Truncated || len(rawBigTbl) > 1024 {
		t.Fatalf("docx large first table bypassed MaxOutputBytes: truncated=%v jsonLen=%d", rdBigTbl.Truncated, len(rawBigTbl))
	}

	// 6c. Large first row in .xlsx must NOT bypass MaxOutputBytes in StructuredContent.
	bigXlsx := filepath.Join(root, "big_row.xlsx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": bigXlsx,
		"rows": [][]string{{bigArabic, bigArabic}},
	})
	rdBigXlsx := callOfficeTool[officeReadOutput](t, tinySess, "office_read", map[string]any{"path": bigXlsx})
	rawBigXlsx, _ := json.Marshal(rdBigXlsx)
	if !rdBigXlsx.Truncated || len(rawBigXlsx) > 1024 || !utf8.ValidString(rdBigXlsx.Xlsx.Rows[0][0]) {
		t.Fatalf("xlsx large first row bypassed MaxOutputBytes: truncated=%v jsonLen=%d", rdBigXlsx.Truncated, len(rawBigXlsx))
	}

	// 6c-ii. Exact-fit cached value (len(val) == maxBytes) + huge formula must NOT bypass MaxOutputBytes when rem <= 0.
	exactFitFormulaXlsx := filepath.Join(root, "exact_fit_formula.xlsx")
	exactVal := strings.Repeat("V", 256) // == tinyCfg.MaxOutputBytes
	hugeFormula := "CONCAT(" + strings.Repeat(`"X",`, 600) + `"Y")`
	wsExactFormula := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1"><c r="A1" t="str"><f>` + xmlEscapeText(hugeFormula) + `</f><v>` + exactVal + `</v></c></row>` +
		`</sheetData></worksheet>`
	rawExactFormula, err := buildZipArchive([]zipPart{
		{Name: "[Content_Types].xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`)},
		{Name: "_rels/.rels", Data: []byte(xlsxRootRelsXML)},
		{Name: "xl/workbook.xml", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`)},
		{Name: "xl/_rels/workbook.xml.rels", Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`)},
		{Name: "xl/worksheets/sheet1.xml", Data: []byte(wsExactFormula)},
	})
	if err != nil {
		t.Fatalf("buildZipArchive(exact_fit_formula.xlsx): %v", err)
	}
	if err := os.WriteFile(exactFitFormulaXlsx, rawExactFormula, 0o644); err != nil {
		t.Fatalf("write exact_fit_formula.xlsx: %v", err)
	}
	rdExactFormula := callOfficeTool[officeReadOutput](t, tinySess, "office_read", map[string]any{"path": exactFitFormulaXlsx})
	rawExactJSON, _ := json.Marshal(rdExactFormula)
	if !rdExactFormula.Truncated || len(rdExactFormula.Xlsx.Formulas["A1"]) > 0 || len(rawExactJSON) > 1024 {
		t.Fatalf("exact-fit cell value + huge formula bypassed MaxOutputBytes: truncated=%v formulaLen=%d jsonLen=%d",
			rdExactFormula.Truncated, len(rdExactFormula.Xlsx.Formulas["A1"]), len(rawExactJSON))
	}

	// 6d. Large first slide in .pptx must NOT bypass MaxOutputBytes in StructuredContent.
	bigPptx := filepath.Join(root, "big_slide.pptx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": bigPptx,
		"slides": []map[string]any{
			{"title": bigArabic, "body": []string{bigArabic}, "notes": bigArabic},
		},
	})
	rdBigPptx := callOfficeTool[officeReadOutput](t, tinySess, "office_read", map[string]any{"path": bigPptx})
	rawBigPptx, _ := json.Marshal(rdBigPptx)
	if !rdBigPptx.Truncated || len(rawBigPptx) > 1024 || !utf8.ValidString(rdBigPptx.Pptx.Slides[0].Title) {
		t.Fatalf("pptx large first slide bypassed MaxOutputBytes: truncated=%v jsonLen=%d", rdBigPptx.Truncated, len(rawBigPptx))
	}
}

func TestMCPPolicyReadOnlyKillSwitchBatchAndRaceSafety(t *testing.T) {
	root := t.TempDir()
	docPath := filepath.Join(root, "policy_doc.docx")
	if _, _, err := createDocx(docPath, officeCreateInput{
		Path:       docPath,
		Title:      "Policy Test",
		Paragraphs: []string{"Initial text"},
	}); err != nil {
		t.Fatalf("seed doc: %v", err)
	}

	// 1. Readonly profile: office_inspect & office_read visible, office_create & office_edit hidden!
	roSess, _ := setupOfficeTestSession(t, config.ProfileReadOnly, []string{root}, nil)
	listRes, err := roSess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	seen := map[string]bool{}
	for _, tl := range listRes.Tools {
		seen[tl.Name] = true
		if tl.OutputSchema != nil {
			t.Fatalf("tool %s unexpectedly has outputSchema", tl.Name)
		}
		if tl.Annotations != nil && tl.Annotations.Title != "" {
			t.Fatalf("tool %s unexpectedly duplicates annotations.title", tl.Name)
		}
	}
	if !seen["office_inspect"] || !seen["office_read"] {
		t.Fatalf("readonly profile must keep office_inspect and office_read, got %v", seen)
	}
	if seen["office_create"] || seen["office_edit"] {
		t.Fatalf("readonly profile must hide office_create and office_edit, got %v", seen)
	}

	// batch_read dispatches office_inspect + office_read cleanly and rejects office_edit.
	batchRes, err := roSess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "batch_read",
		Arguments: map[string]any{
			"calls": []map[string]any{
				{"tool": "office_inspect", "args": map[string]any{"path": docPath}},
				{"tool": "office_read", "args": map[string]any{"path": docPath}},
				{"tool": "office_edit", "args": map[string]any{"path": docPath, "action": "append_paragraph", "text": "nope"}},
			},
		},
	})
	if err != nil || batchRes.IsError {
		t.Fatalf("batch_read failed: err=%v res=%+v", err, batchRes)
	}
	var batchOut struct {
		Results []struct {
			Tool  string `json:"tool"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		} `json:"results"`
	}
	rawBatch, _ := json.Marshal(batchRes.StructuredContent)
	_ = json.Unmarshal(rawBatch, &batchOut)
	if len(batchOut.Results) != 3 || !batchOut.Results[0].OK || !batchOut.Results[1].OK || batchOut.Results[2].OK {
		t.Fatalf("unexpected batch_read results: %+v", batchOut.Results)
	}

	// 2. Kill-switch immediately blocks office tools.
	fullSess, pol := setupOfficeTestSession(t, config.ProfileFull, []string{root}, nil)
	pol.SetPaused(true)
	msg := callOfficeToolExpectError(t, fullSess, "office_read", map[string]any{"path": docPath})
	if !strings.Contains(msg, "paused") {
		t.Fatalf("expected kill-switch paused error, got %q", msg)
	}
	pol.SetPaused(false)

	// 3. Concurrent -race stress test across all 3 formats + shared read.
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for i := 0; i < 6; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			// Concurrent shared read on policy_doc.docx.
			if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
				Name:      "office_read",
				Arguments: map[string]any{"path": docPath},
			}); err != nil || res.IsError {
				errCh <- fmt.Errorf("worker %d shared read failed: err=%v res=%+v", idx, err, res)
				return
			}
			// Per-worker create + edit + inspect across formats.
			switch idx % 3 {
			case 0:
				p := filepath.Join(root, fmt.Sprintf("conc_%d.docx", idx))
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_create",
					Arguments: map[string]any{"path": p, "title": fmt.Sprintf("Doc %d", idx), "paragraphs": []string{"مرحبا"}},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("docx create %d: err=%v res=%+v", idx, err, res)
					return
				}
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_edit",
					Arguments: map[string]any{"path": p, "action": "append_paragraph", "text": "edited"},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("docx edit %d: err=%v res=%+v", idx, err, res)
					return
				}
			case 1:
				p := filepath.Join(root, fmt.Sprintf("conc_%d.xlsx", idx))
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_create",
					Arguments: map[string]any{"path": p, "rows": [][]string{{"K", "V"}, {"A", "1"}}},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("xlsx create %d: err=%v res=%+v", idx, err, res)
					return
				}
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_edit",
					Arguments: map[string]any{"path": p, "action": "append_row", "values": []string{"B", "2"}},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("xlsx edit %d: err=%v res=%+v", idx, err, res)
					return
				}
			case 2:
				p := filepath.Join(root, fmt.Sprintf("conc_%d.pptx", idx))
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_create",
					Arguments: map[string]any{"path": p, "slides": []map[string]any{{"title": "S1", "body": []string{"Hi"}}}},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("pptx create %d: err=%v res=%+v", idx, err, res)
					return
				}
				if res, err := fullSess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "office_edit",
					Arguments: map[string]any{"path": p, "action": "append_slide", "title": "S2", "notes": "N2"},
				}); err != nil || res.IsError {
					errCh <- fmt.Errorf("pptx edit %d: err=%v res=%+v", idx, err, res)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
