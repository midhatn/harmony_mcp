// SPDX-License-Identifier: MIT

package office

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOfficeArabicRTLFilenamesAndContentsRoundTrip(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	sess, _ := setupOfficeTestSession(t, "", []string{root}, nil)

	// 1. Arabic .xlsx with Arabic filename, Arabic sheet name, and Arabic RTL rows.
	xlsxPath := filepath.Join(root, "جدول_البيانات_العربي.xlsx")
	createX := callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": xlsxPath,
		"sheets": []map[string]any{
			{
				"name": "المبيعات",
				"rows": [][]string{
					{"المنتج", "السعر", "الحالة"},
					{"هارموني", "1250", "متاح"},
				},
			},
		},
	})
	if createX.Format != "xlsx" || createX.BytesWritten <= 0 {
		t.Fatalf("unexpected xlsx create output: %+v", createX)
	}
	inspX := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": xlsxPath})
	if inspX.Xlsx == nil || inspX.Xlsx.SheetCount != 1 || inspX.Xlsx.Sheets[0].Name != "المبيعات" {
		t.Fatalf("unexpected Arabic xlsx inspect: %+v", inspX.Xlsx)
	}
	readX := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{
		"path":  xlsxPath,
		"sheet": "المبيعات",
	})
	if readX.Xlsx == nil || len(readX.Xlsx.Rows) != 2 || readX.Xlsx.Rows[1][0] != "هارموني" {
		t.Fatalf("unexpected Arabic xlsx read: %+v", readX.Xlsx)
	}

	// 2. Arabic .docx with RTL auto-detection & Quranic U+06DD preservation.
	docxPath := filepath.Join(root, "مستند_عربي.docx")
	quranSample := "بِسْمِ ٱللَّهِ ٱلرَّحْمَـٰنِ ٱلرَّحِيمِ \u06dd١"
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path":       docxPath,
		"title":      "تقرير هارموني",
		"paragraphs": []string{quranSample},
	})
	inspD := callOfficeTool[officeInspectOutput](t, sess, "office_inspect", map[string]any{"path": docxPath})
	if inspD.Docx == nil || !inspD.Docx.HasRTL {
		t.Fatalf("expected HasRTL=true on Arabic docx: %+v", inspD.Docx)
	}
	readD := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": docxPath})
	if !strings.Contains(readD.PlainText, "\u06dd") || !utf8.ValidString(readD.PlainText) {
		t.Fatalf("Arabic docx lost Quranic U+06DD or corrupted UTF-8: %q", readD.PlainText)
	}

	// 3. Arabic .pptx create + read round-trip.
	pptxPath := filepath.Join(root, "عرض_تقديمي.pptx")
	callOfficeTool[officeCreateOutput](t, sess, "office_create", map[string]any{
		"path": pptxPath,
		"slides": []map[string]any{
			{
				"title": "خطة الإصدار ٤٫١",
				"body":  []string{"توافق كامل مع اللغة العربية", "أداء محلي بدون سحابة"},
				"notes": "ملاحظات المتحدث",
			},
		},
	})
	readP := callOfficeTool[officeReadOutput](t, sess, "office_read", map[string]any{"path": pptxPath})
	if readP.Pptx == nil || readP.Pptx.TotalSlides != 1 || !strings.Contains(readP.PlainText, "خطة الإصدار") {
		t.Fatalf("unexpected Arabic pptx read: %+v", readP)
	}

	// 4. Path traversal outside AllowedPaths must fail closed.
	escapeDoc := filepath.Join(root, "..", filepath.Base(outside), "escape.docx")
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "office_create",
		Arguments: map[string]any{"path": escapeDoc, "title": "blocked"},
	})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected office_create path traversal %q to be blocked", escapeDoc)
	}
}
