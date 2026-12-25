// SPDX-License-Identifier: MIT

// Package office implements pure-Go standard-library (archive/zip + encoding/xml)
// OOXML Office document MCP tools (.docx, .xlsx, .pptx) inspired by OfficeCLI,
// strictly confined to Harmony MCP's policy workspace sandbox with zip-bomb,
// zip-slip, XXE, and atomic-write hardening.
package office

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/midhatn/harmony_mcp/pkg/tools"
)

// Register adds all native OOXML Office tools (office_inspect, office_read,
// office_create, office_edit) to the MCP server.
func Register(srv *mcp.Server, deps tools.Dependencies) {
	registerInspect(srv, deps)
	registerRead(srv, deps)
	registerCreate(srv, deps)
	registerEdit(srv, deps)
}

type officeInspectInput struct {
	Path string `json:"path" jsonschema:"Path to the .docx, .xlsx, or .pptx file to inspect"`
}

type officeInspectOutput struct {
	Path       string           `json:"path"`
	Format     string           `json:"format"`
	SizeBytes  int64            `json:"size_bytes"`
	EntryCount int              `json:"entry_count"`
	Metadata   *OfficeMetadata  `json:"metadata,omitempty"`
	Docx       *DocxInspectInfo `json:"docx,omitempty"`
	Xlsx       *XlsxInspectInfo `json:"xlsx,omitempty"`
	Pptx       *PptxInspectInfo `json:"pptx,omitempty"`
}

func registerInspect(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "office_inspect",
		Title:       "Inspect Office Document",
		Description: "Inspect the structure/outline of a Word (.docx), Excel (.xlsx), or PowerPoint (.pptx) document: headings and tables, sheet names and dimensions, or slide count and titles.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Inspect Office Document",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in officeInspectInput) (officeInspectOutput, error) {
		var out officeInspectOutput
		absPath, format, err := resolveOfficePath(deps.Policy, in.Path, false)
		if err != nil {
			return out, err
		}
		z, err := openSafeZip(absPath, defaultZipLimits)
		if err != nil {
			return out, err
		}
		defer z.Close()

		out.Path = absPath
		out.Format = format
		out.SizeBytes = z.sizeBytes
		out.EntryCount = len(z.rc.File)
		out.Metadata, err = parseCoreMetadata(z)
		if err != nil {
			return out, err
		}

		switch format {
		case formatDocx:
			out.Docx, err = inspectDocx(z)
		case formatXlsx:
			out.Xlsx, err = inspectXlsx(z)
		case formatPptx:
			out.Pptx, err = inspectPptx(z)
		default:
			return out, fmt.Errorf("%w: %s", ErrUnsupportedFormat, format)
		}
		if err != nil {
			return out, err
		}
		return out, nil
	})
}

type officeReadInput struct {
	Path         string `json:"path" jsonschema:"Path to the .docx, .xlsx, or .pptx file to read"`
	Sheet        string `json:"sheet,omitempty" jsonschema:"For .xlsx: worksheet name or 1-based sheet index (defaults to first sheet)"`
	Range        string `json:"range,omitempty" jsonschema:"For .xlsx: cell range in A1 notation (e.g. A1:D20, B2, 1:10)"`
	SlideIndex   int    `json:"slide_index,omitempty" jsonschema:"For .pptx: 1-based single slide number to read"`
	StartIndex   int    `json:"start_index,omitempty" jsonschema:"1-based start index (paragraph for .docx, row for .xlsx, slide for .pptx)"`
	EndIndex     int    `json:"end_index,omitempty" jsonschema:"1-based inclusive end index (paragraph for .docx, row for .xlsx, slide for .pptx)"`
	IncludeNotes *bool  `json:"include_notes,omitempty" jsonschema:"For .pptx: include speaker notes (default true)"`
}

type officeReadOutput struct {
	Path      string        `json:"path"`
	Format    string        `json:"format"`
	Truncated bool          `json:"truncated,omitempty"`
	Docx      *DocxReadData `json:"docx,omitempty"`
	Xlsx      *XlsxReadData `json:"xlsx,omitempty"`
	Pptx      *PptxReadData `json:"pptx,omitempty"`
	PlainText string        `json:"plain_text"`
}

func registerRead(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "office_read",
		Title:       "Read Office Document",
		Description: "Extract paragraphs and tables from .docx, worksheet/cell ranges from .xlsx, or slide text and speaker notes from .pptx.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Read Office Document",
			ReadOnlyHint:    true,
			DestructiveHint: tools.BoolPtr(false),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in officeReadInput) (officeReadOutput, error) {
		var out officeReadOutput
		absPath, format, err := resolveOfficePath(deps.Policy, in.Path, false)
		if err != nil {
			return out, err
		}
		z, err := openSafeZip(absPath, defaultZipLimits)
		if err != nil {
			return out, err
		}
		defer z.Close()

		maxBytes := 32768
		if deps.Policy != nil && deps.Policy.Config().MaxOutputBytes > 0 {
			maxBytes = deps.Policy.Config().MaxOutputBytes
		}

		out.Path = absPath
		out.Format = format

		switch format {
		case formatDocx:
			out.Docx, out.PlainText, out.Truncated, err = readDocx(z, in.StartIndex, in.EndIndex, maxBytes)
		case formatXlsx:
			out.Xlsx, out.PlainText, out.Truncated, err = readXlsx(z, in.Sheet, in.Range, in.StartIndex, in.EndIndex, maxBytes)
		case formatPptx:
			includeNotes := true
			if in.IncludeNotes != nil {
				includeNotes = *in.IncludeNotes
			}
			out.Pptx, out.PlainText, out.Truncated, err = readPptx(z, in.SlideIndex, in.StartIndex, in.EndIndex, includeNotes, maxBytes)
		default:
			return out, fmt.Errorf("%w: %s", ErrUnsupportedFormat, format)
		}
		if err != nil {
			return out, err
		}
		return out, nil
	})
}

type officeCreateInput struct {
	Path       string           `json:"path" jsonschema:"Destination path ending in .docx, .xlsx, or .pptx"`
	Overwrite  bool             `json:"overwrite,omitempty" jsonschema:"Allow overwriting an existing file (default false)"`
	Title      string           `json:"title,omitempty" jsonschema:"Document or presentation title (sets core metadata and initial heading/slide title)"`
	RTL        *bool            `json:"rtl,omitempty" jsonschema:"Optional right-to-left (RTL) override; when omitted, auto-enabled whenever Arabic/Hebrew script is detected; set false to disable"`
	Blocks     []DocxBlockInput `json:"blocks,omitempty" jsonschema:"For .docx: ordered styled paragraphs ({text, style})"`
	Paragraphs []string         `json:"paragraphs,omitempty" jsonschema:"For .docx: plain paragraph strings to include"`
	Tables     [][][]string     `json:"tables,omitempty" jsonschema:"For .docx: tables as lists of rows of cell strings"`
	SheetName  string           `json:"sheet_name,omitempty" jsonschema:"For .xlsx: single-sheet name (default Sheet1)"`
	Rows       [][]string       `json:"rows,omitempty" jsonschema:"For .xlsx: 2D array of rows for the initial sheet"`
	Sheets     []XlsxSheetInput `json:"sheets,omitempty" jsonschema:"For .xlsx: multiple sheets ({name, rows})"`
	Slides     []PptxSlideInput `json:"slides,omitempty" jsonschema:"For .pptx: slides ({title, body, notes})"`
}

type officeCreateOutput struct {
	Path         string `json:"path"`
	Format       string `json:"format"`
	BytesWritten int    `json:"bytes_written"`
	Summary      string `json:"summary"`
}

func registerCreate(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "office_create",
		Title:       "Create Office Document",
		Description: "Create a valid Word (.docx), Excel (.xlsx), or PowerPoint (.pptx) file atomically within the allowed workspace.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Create Office Document",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in officeCreateInput) (officeCreateOutput, error) {
		var out officeCreateOutput
		absPath, format, err := resolveOfficePath(deps.Policy, in.Path, true)
		if err != nil {
			return out, err
		}

		var n int
		var summary string
		switch format {
		case formatDocx:
			n, summary, err = createDocx(absPath, in)
		case formatXlsx:
			n, summary, err = createXlsx(absPath, in)
		case formatPptx:
			n, summary, err = createPptx(absPath, in)
		default:
			return out, fmt.Errorf("%w: %s", ErrUnsupportedFormat, format)
		}
		if err != nil {
			return out, err
		}
		return officeCreateOutput{
			Path:         absPath,
			Format:       format,
			BytesWritten: n,
			Summary:      summary,
		}, nil
	})
}

type officeEditInput struct {
	Path           string     `json:"path" jsonschema:"Path to the existing .docx, .xlsx, or .pptx file to edit"`
	Action         string     `json:"action" jsonschema:"Edit action: docx (append_paragraph, replace_paragraph, replace_text, append_table); xlsx (set_cell, append_row, add_sheet); pptx (append_slide, update_slide)"`
	Text           string     `json:"text,omitempty" jsonschema:"Paragraph text (.docx), slide body text (.pptx), or cell value fallback (.xlsx)"`
	Style          string     `json:"style,omitempty" jsonschema:"For .docx: paragraph style (e.g. Heading1, Heading2, Normal)"`
	RTL            *bool      `json:"rtl,omitempty" jsonschema:"Optional right-to-left (RTL) override; when omitted, auto-enabled whenever Arabic/Hebrew script is detected; set false to disable"`
	ParagraphIndex int        `json:"paragraph_index,omitempty" jsonschema:"For .docx: 1-based paragraph index for replace_paragraph or scoped replace_text"`
	OldText        string     `json:"old_text,omitempty" jsonschema:"Exact text to find for replace_paragraph, replace_text, or pptx update_slide"`
	NewText        string     `json:"new_text,omitempty" jsonschema:"Replacement text"`
	ReplaceAll     bool       `json:"replace_all,omitempty" jsonschema:"Replace all occurrences instead of requiring a single match"`
	Rows           [][]string `json:"rows,omitempty" jsonschema:"Rows for .docx append_table or initial rows for .xlsx add_sheet"`
	Sheet          string     `json:"sheet,omitempty" jsonschema:"For .xlsx: target sheet name or 1-based index (or new sheet name for add_sheet)"`
	Cell           string     `json:"cell,omitempty" jsonschema:"For .xlsx set_cell: A1 cell reference (e.g. B2)"`
	Value          string     `json:"value,omitempty" jsonschema:"For .xlsx set_cell: cell value"`
	ValueType      string     `json:"value_type,omitempty" jsonschema:"For .xlsx set_cell: auto (default), string, number, bool, or formula"`
	Formula        string     `json:"formula,omitempty" jsonschema:"For .xlsx set_cell: Excel formula without leading = (e.g. SUM(B2:B5))"`
	Values         []string   `json:"values,omitempty" jsonschema:"For .xlsx append_row: ordered cell values for the new row"`
	SlideIndex     int        `json:"slide_index,omitempty" jsonschema:"For .pptx update_slide: 1-based slide index"`
	Title          string     `json:"title,omitempty" jsonschema:"For .pptx append_slide/update_slide: slide title"`
	Body           []string   `json:"body,omitempty" jsonschema:"For .pptx append_slide/update_slide: body paragraph lines"`
	Notes          string     `json:"notes,omitempty" jsonschema:"For .pptx append_slide/update_slide: speaker notes"`
}

type officeEditOutput struct {
	Path         string `json:"path"`
	Format       string `json:"format"`
	Action       string `json:"action"`
	BytesWritten int    `json:"bytes_written"`
	Changed      int    `json:"changed"`
	Detail       string `json:"detail"`
}

func registerEdit(srv *mcp.Server, deps tools.Dependencies) {
	tools.Register(srv, deps, &mcp.Tool{
		Name:        "office_edit",
		Title:       "Edit Office Document",
		Description: "Edit an existing .docx (append/replace paragraph, replace text, append table), .xlsx (set cell, append row, add sheet), or .pptx (append/update slide) atomically while preserving untouched document parts.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Edit Office Document",
			ReadOnlyHint:    false,
			DestructiveHint: tools.BoolPtr(true),
			OpenWorldHint:   tools.BoolPtr(false),
		},
	}, func(_ context.Context, in officeEditInput) (officeEditOutput, error) {
		var out officeEditOutput
		absPath, format, err := resolveOfficePath(deps.Policy, in.Path, true)
		if err != nil {
			return out, err
		}

		var n, changed int
		var detail string
		switch format {
		case formatDocx:
			n, changed, detail, err = editDocx(absPath, in, defaultZipLimits)
		case formatXlsx:
			n, changed, detail, err = editXlsx(absPath, in, defaultZipLimits)
		case formatPptx:
			n, changed, detail, err = editPptx(absPath, in, defaultZipLimits)
		default:
			return out, fmt.Errorf("%w: %s", ErrUnsupportedFormat, format)
		}
		if err != nil {
			return out, err
		}
		return officeEditOutput{
			Path:         absPath,
			Format:       format,
			Action:       in.Action,
			BytesWritten: n,
			Changed:      changed,
			Detail:       detail,
		}, nil
	})
}
