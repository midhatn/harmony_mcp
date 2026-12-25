// SPDX-License-Identifier: MIT

package office

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/midhatn/harmony_mcp/internal/policy"
)

var (
	// ErrPathTraversal indicates a raw path attempted parent-directory traversal ("..") or contained invalid characters.
	ErrPathTraversal = errors.New("path traversal or invalid path characters rejected")
	// ErrSymlinkEscape indicates a symbolic link target escapes workspace confinement or is refused on write.
	ErrSymlinkEscape = errors.New("symbolic link path rejected")
	// ErrUnsupportedFormat indicates the target file extension is not .docx, .xlsx, or .pptx.
	ErrUnsupportedFormat = errors.New("unsupported office format: expected .docx, .xlsx, or .pptx")
	// ErrZipSlip indicates a ZIP archive entry or OPC relationship attempted path traversal.
	ErrZipSlip = errors.New("zip-slip path rejected")
	// ErrZipBomb indicates a ZIP archive exceeded entry count, uncompressed byte, or compression ratio limits.
	ErrZipBomb = errors.New("zip-bomb protection triggered")
	// ErrUnsafeXML indicates an XML part contained forbidden DTD/ENTITY directives or exceeded nesting depth.
	ErrUnsafeXML = errors.New("unsafe XML rejected")
)

const (
	formatDocx = "docx"
	formatXlsx = "xlsx"
	formatPptx = "pptx"
)

type zipLimits struct {
	MaxArchiveBytes      int64
	MaxEntries           int
	MaxEntryBytes        int64
	MaxTotalUncompressed int64
	MaxCompressionRatio  uint64
	RatioFloorBytes      uint64
	MaxXMLDepth          int
}

var defaultZipLimits = zipLimits{
	MaxArchiveBytes:      64 * 1024 * 1024, // 64 MiB compressed archive cap
	MaxEntries:           2000,             // max ZIP entries per archive
	MaxEntryBytes:        16 * 1024 * 1024, // 16 MiB per single XML/part entry
	MaxTotalUncompressed: 64 * 1024 * 1024, // 64 MiB total uncompressed bytes
	MaxCompressionRatio:  100,              // max 100:1 expansion ratio
	RatioFloorBytes:      32 * 1024,        // apply ratio check at >= 32 KiB uncompressed
	MaxXMLDepth:          128,              // max XML element nesting depth
}

func detectFormat(filePath string) (string, error) {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filePath))) {
	case ".docx":
		return formatDocx, nil
	case ".xlsx":
		return formatXlsx, nil
	case ".pptx":
		return formatPptx, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedFormat, filepath.Ext(filePath))
	}
}

// hasDotDotSegment inspects raw path components across both POSIX and Windows separators
// before filepath.Clean can normalize away traversal segments.
func hasDotDotSegment(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	parts := strings.FieldsFunc(rawPath, func(r rune) bool {
		return r == '/' || r == '\\'
	})
	for _, seg := range parts {
		if seg == ".." {
			return true
		}
	}
	return false
}

// hasInvalidColon rejects ':' anywhere outside a valid leading Windows drive prefix
// (e.g. "C:\" or "C:/"), blocking Windows NTFS Alternate Data Streams such as
// "C:\workspace\secret.txt:evil.docx" and drive-relative paths like "C:foo.docx".
func hasInvalidColon(rawPath string) bool {
	first := strings.IndexByte(rawPath, ':')
	if first < 0 {
		return false
	}
	if first != 1 {
		return true
	}
	drive := rawPath[0]
	if !((drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')) {
		return true
	}
	if strings.IndexByte(rawPath[2:], ':') >= 0 {
		return true
	}
	if len(rawPath) < 3 || (rawPath[2] != '\\' && rawPath[2] != '/') {
		return true
	}
	return false
}

// resolveOfficePath validates extension, rejects raw ".." traversal, NTFS ADS colons & control
// characters, enforces Harmony's policy.CheckPath workspace sandbox (allowed_paths, denied_paths,
// readonly profile, kill-switch, and symlink/junction ancestor resolution), and blocks
// leaf symlink writes or symlink escapes.
func resolveOfficePath(pol *policy.Engine, rawPath string, write bool) (absPath string, format string, err error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", "", errors.New("path is required")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", "", fmt.Errorf("%w: path contains forbidden control character", ErrPathTraversal)
	}
	if hasInvalidColon(trimmed) {
		return "", "", fmt.Errorf("%w: %q contains forbidden colon or NTFS alternate data stream", ErrPathTraversal, rawPath)
	}
	if hasDotDotSegment(trimmed) {
		return "", "", fmt.Errorf("%w: %q contains parent directory traversal (..)", ErrPathTraversal, rawPath)
	}
	format, err = detectFormat(trimmed)
	if err != nil {
		return "", "", err
	}

	if pol != nil {
		if err := pol.CheckPath(trimmed, write); err != nil {
			return "", "", err
		}
	}

	absPath, err = filepath.Abs(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("resolve path %q: %w", rawPath, err)
	}
	if pol != nil {
		if err := pol.CheckPath(absPath, write); err != nil {
			return "", "", err
		}
	}

	if fi, lErr := os.Lstat(absPath); lErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if write {
				return "", "", fmt.Errorf("%w: refusing to write through symbolic link %q", ErrSymlinkEscape, rawPath)
			}
			resolved, eErr := filepath.EvalSymlinks(absPath)
			if eErr != nil {
				return "", "", fmt.Errorf("%w: unresolved symbolic link %q: %v", ErrSymlinkEscape, rawPath, eErr)
			}
			if pol != nil {
				if err := pol.CheckPath(resolved, false); err != nil {
					return "", "", fmt.Errorf("%w: %v", ErrSymlinkEscape, err)
				}
			}
			st, sErr := os.Stat(resolved)
			if sErr != nil {
				return "", "", sErr
			}
			if st.IsDir() {
				return "", "", fmt.Errorf("%q is a directory", absPath)
			}
			if !st.Mode().IsRegular() {
				return "", "", fmt.Errorf("%q is not a regular file", absPath)
			}
		} else if fi.IsDir() {
			return "", "", fmt.Errorf("%q is a directory", absPath)
		} else if !fi.Mode().IsRegular() {
			return "", "", fmt.Errorf("%q is not a regular file", absPath)
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", "", lErr
	}

	return absPath, format, nil
}

// validateZipEntryName enforces strict ECMA-376 OPC entry names and rejects zip-slip paths.
func validateZipEntryName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty zip entry name", ErrZipSlip)
	}
	if strings.ContainsAny(name, "\x00\r\n\\") {
		return fmt.Errorf("%w: invalid character in entry %q", ErrZipSlip, name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("%w: absolute path in entry %q", ErrZipSlip, name)
	}
	if len(name) >= 2 && name[1] == ':' {
		return fmt.Errorf("%w: drive-prefixed entry %q", ErrZipSlip, name)
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return fmt.Errorf("%w: root directory entry %q", ErrZipSlip, name)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid path segment %q in entry %q", ErrZipSlip, seg, name)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") || cleaned != trimmed {
		return fmt.Errorf("%w: non-canonical entry %q", ErrZipSlip, name)
	}
	return nil
}

// resolveRelTarget resolves an OPC relationship target relative to basePart and validates
// the result against zip-slip escape.
func resolveRelTarget(basePart, target string) (string, error) {
	if target == "" {
		return "", fmt.Errorf("%w: empty relationship target", ErrZipSlip)
	}
	if strings.ContainsAny(target, "\x00\r\n\\") {
		return "", fmt.Errorf("%w: invalid character in relationship target %q", ErrZipSlip, target)
	}
	if len(target) >= 2 && target[1] == ':' {
		return "", fmt.Errorf("%w: drive-prefixed relationship target %q", ErrZipSlip, target)
	}
	var joined string
	if strings.HasPrefix(target, "/") {
		joined = strings.TrimPrefix(target, "/")
	} else {
		baseDir := path.Dir(basePart)
		if baseDir == "." {
			joined = target
		} else {
			joined = baseDir + "/" + target
		}
	}
	cleaned := path.Clean(joined)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: relationship target %q escapes archive root", ErrZipSlip, target)
	}
	if err := validateZipEntryName(cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

type safeZipArchive struct {
	rc        *zip.ReadCloser
	files     map[string]*zip.File
	lower     map[string]*zip.File
	limits    zipLimits
	bytesRead int64
	sizeBytes int64
}

func openSafeZip(absPath string, limits zipLimits) (*safeZipArchive, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", absPath)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", absPath)
	}
	if info.Size() > limits.MaxArchiveBytes {
		return nil, fmt.Errorf("%w: archive size %d exceeds limit %d", ErrZipBomb, info.Size(), limits.MaxArchiveBytes)
	}

	rc, err := zip.OpenReader(absPath)
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	if len(rc.File) > limits.MaxEntries {
		_ = rc.Close()
		return nil, fmt.Errorf("%w: entry count %d exceeds limit %d", ErrZipBomb, len(rc.File), limits.MaxEntries)
	}

	files := make(map[string]*zip.File, len(rc.File))
	lower := make(map[string]*zip.File, len(rc.File))
	var declaredTotal uint64
	var declaredCompressedTotal uint64
	archiveSize := uint64(info.Size())

	type byteRange struct {
		start uint64
		end   uint64
		name  string
	}
	ranges := make([]byteRange, 0, len(rc.File))

	for _, f := range rc.File {
		if err := validateZipEntryName(f.Name); err != nil {
			_ = rc.Close()
			return nil, err
		}
		lowerKey := strings.ToLower(f.Name)
		if _, dup := lower[lowerKey]; dup {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: duplicate zip entry %q rejected", ErrZipSlip, f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: symbolic link entry %q rejected", ErrZipSlip, f.Name)
		}
		if f.CompressedSize64 > archiveSize {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: entry %q compressed size %d exceeds archive size %d", ErrZipBomb, f.Name, f.CompressedSize64, archiveSize)
		}
		if declaredCompressedTotal > ^uint64(0)-f.CompressedSize64 {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: cumulative compressed size overflow", ErrZipBomb)
		}
		declaredCompressedTotal += f.CompressedSize64
		if declaredCompressedTotal > archiveSize {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: cumulative compressed size %d exceeds archive size %d", ErrZipBomb, declaredCompressedTotal, archiveSize)
		}
		if f.CompressedSize64 > 0 {
			dataOff, offErr := f.DataOffset()
			if offErr != nil {
				_ = rc.Close()
				return nil, fmt.Errorf("inspect zip entry %q offset: %w", f.Name, offErr)
			}
			if dataOff < 0 || uint64(dataOff) > archiveSize || f.CompressedSize64 > archiveSize-uint64(dataOff) {
				_ = rc.Close()
				return nil, fmt.Errorf("%w: entry %q payload range exceeds archive size", ErrZipBomb, f.Name)
			}
			ranges = append(ranges, byteRange{
				start: uint64(dataOff),
				end:   uint64(dataOff) + f.CompressedSize64,
				name:  f.Name,
			})
		}
		if f.UncompressedSize64 > uint64(limits.MaxEntryBytes) {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: entry %q declared size %d exceeds limit %d", ErrZipBomb, f.Name, f.UncompressedSize64, limits.MaxEntryBytes)
		}
		if declaredTotal > ^uint64(0)-f.UncompressedSize64 {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: total uncompressed size overflow", ErrZipBomb)
		}
		declaredTotal += f.UncompressedSize64
		if declaredTotal > uint64(limits.MaxTotalUncompressed) {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: total declared uncompressed bytes %d exceeds limit %d", ErrZipBomb, declaredTotal, limits.MaxTotalUncompressed)
		}
		if err := checkCompressionRatio(f.Name, f.UncompressedSize64, f.CompressedSize64, limits); err != nil {
			_ = rc.Close()
			return nil, err
		}
		files[f.Name] = f
		lower[lowerKey] = f
	}

	// Reject overlapping ZIP entry payload ranges (blocks overlapping-entry zip bombs even inside padded archives).
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].start == ranges[j].start {
			return ranges[i].end < ranges[j].end
		}
		return ranges[i].start < ranges[j].start
	})
	for i := 1; i < len(ranges); i++ {
		if ranges[i].start < ranges[i-1].end {
			_ = rc.Close()
			return nil, fmt.Errorf("%w: overlapping zip entry payloads (%q and %q)", ErrZipBomb, ranges[i-1].name, ranges[i].name)
		}
	}

	return &safeZipArchive{
		rc:        rc,
		files:     files,
		lower:     lower,
		limits:    limits,
		sizeBytes: info.Size(),
	}, nil
}

// exactByteCountingReader wraps an io.Reader with a small read buffer and implements
// io.ByteReader so compress/flate consumes bytes directly from it, letting us measure
// the exact number of compressed stream bytes consumed down to the single byte
// (defeating padded/spoofed CompressedSize64 headers).
type exactByteCountingReader struct {
	r        io.Reader
	buf      [4096]byte
	pos      int
	end      int
	consumed uint64
}

func (c *exactByteCountingReader) refill() error {
	n, err := c.r.Read(c.buf[:])
	c.pos = 0
	c.end = n
	if n > 0 {
		return nil
	}
	return err
}

func (c *exactByteCountingReader) Read(p []byte) (int, error) {
	if c.pos >= c.end {
		if err := c.refill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, c.buf[c.pos:c.end])
	c.pos += n
	c.consumed += uint64(n)
	return n, nil
}

func (c *exactByteCountingReader) ReadByte() (byte, error) {
	if c.pos >= c.end {
		if err := c.refill(); err != nil {
			return 0, err
		}
	}
	b := c.buf[c.pos]
	c.pos++
	c.consumed++
	return b, nil
}

func checkCompressionRatio(name string, uncompressed, compressed uint64, limits zipLimits) error {
	if uncompressed < limits.RatioFloorBytes || limits.MaxCompressionRatio == 0 {
		return nil
	}
	if compressed == 0 {
		return fmt.Errorf("%w: entry %q has zero compressed size with %d uncompressed bytes", ErrZipBomb, name, uncompressed)
	}
	// Overflow-safe check for uncompressed > compressed * MaxCompressionRatio.
	if uncompressed/compressed > limits.MaxCompressionRatio ||
		(uncompressed/compressed == limits.MaxCompressionRatio && uncompressed%compressed > 0) {
		return fmt.Errorf("%w: entry %q compression ratio %d:1 exceeds limit %d:1",
			ErrZipBomb, name, uncompressed/compressed, limits.MaxCompressionRatio)
	}
	return nil
}

func (z *safeZipArchive) Close() error {
	if z == nil || z.rc == nil {
		return nil
	}
	return z.rc.Close()
}

func (z *safeZipArchive) lookup(name string) *zip.File {
	if f, ok := z.files[name]; ok {
		return f
	}
	return z.lower[strings.ToLower(name)]
}

func (z *safeZipArchive) hasEntry(name string) bool {
	return z.lookup(name) != nil
}

// readEntry decompresses a single ZIP entry with streaming byte caps, exact compressed
// stream byte accounting, and both per-entry and archive-wide compression-ratio enforcement
// so forged CompressedSize64/UncompressedSize64 headers or padded payloads cannot bypass limits.
func (z *safeZipArchive) readEntry(name string) ([]byte, error) {
	f := z.lookup(name)
	if f == nil {
		return nil, os.ErrNotExist
	}
	if f.FileInfo().IsDir() {
		return nil, fmt.Errorf("%q is a directory entry", name)
	}
	remaining := z.limits.MaxTotalUncompressed - z.bytesRead
	if remaining < 0 {
		remaining = 0
	}
	capBytes := z.limits.MaxEntryBytes
	if remaining < capBytes {
		capBytes = remaining
	}

	var (
		data             []byte
		compressedDenom  uint64 = f.CompressedSize64
		usedExactDeflate bool
	)

	if f.Method == zip.Deflate {
		raw, err := f.OpenRaw()
		if err != nil {
			return nil, fmt.Errorf("open raw zip entry %q: %w", f.Name, err)
		}
		cr := &exactByteCountingReader{r: raw}
		fr := flate.NewReader(cr)
		data, err = io.ReadAll(io.LimitReader(fr, capBytes+1))
		closeErr := fr.Close()
		if err != nil {
			return nil, fmt.Errorf("read zip entry %q: %w", f.Name, err)
		}
		if int64(len(data)) > capBytes {
			return nil, fmt.Errorf("%w: entry %q decompressed size exceeds limit (%d bytes)", ErrZipBomb, f.Name, capBytes)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close deflate stream for %q: %w", f.Name, closeErr)
		}
		if crc32.ChecksumIEEE(data) != f.CRC32 {
			return nil, fmt.Errorf("zip entry %q: %w", f.Name, zip.ErrChecksum)
		}
		usedExactDeflate = true
		compressedDenom = cr.consumed
	} else {
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("open zip entry %q: %w", f.Name, err)
		}
		defer rc.Close()

		data, err = io.ReadAll(io.LimitReader(rc, capBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read zip entry %q: %w", f.Name, err)
		}
		if int64(len(data)) > capBytes {
			return nil, fmt.Errorf("%w: entry %q decompressed size exceeds limit (%d bytes)", ErrZipBomb, f.Name, capBytes)
		}
	}

	archiveSize := uint64(z.sizeBytes)
	if !usedExactDeflate && f.CompressedSize64 < compressedDenom {
		compressedDenom = f.CompressedSize64
	}
	if compressedDenom > archiveSize {
		compressedDenom = archiveSize
	}
	if err := checkCompressionRatio(f.Name, uint64(len(data)), compressedDenom, z.limits); err != nil {
		return nil, err
	}
	nextTotal := z.bytesRead + int64(len(data))
	if err := checkCompressionRatio("<archive>", uint64(nextTotal), archiveSize, z.limits); err != nil {
		return nil, err
	}
	z.bytesRead = nextTotal
	return data, nil
}

// readXMLPart reads a ZIP entry and validates it against XXE/DTD directives and XML nesting depth.
func (z *safeZipArchive) readXMLPart(name string) ([]byte, error) {
	data, err := z.readEntry(name)
	if err != nil {
		return nil, err
	}
	if err := validateXMLSafe(data, z.limits.MaxXMLDepth); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return data, nil
}

func newSafeXMLDecoder(data []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = map[string]string{}
	return dec
}

// validateXMLSafe performs strict XXE-safe XML validation:
//   - forbids all XML Directives (<!DOCTYPE ...>, <!ENTITY ...>),
//   - uses empty custom entity table (disabling entity expansion),
//   - requires valid UTF-8 and well-formed XML,
//   - bounds element nesting depth.
func validateXMLSafe(data []byte, maxDepth int) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: XML payload is not valid UTF-8", ErrUnsafeXML)
	}
	if maxDepth <= 0 {
		maxDepth = defaultZipLimits.MaxXMLDepth
	}
	dec := newSafeXMLDecoder(data)
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnsafeXML, err)
		}
		switch tok.(type) {
		case xml.Directive:
			return fmt.Errorf("%w: XML DOCTYPE/ENTITY directives are forbidden", ErrUnsafeXML)
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return fmt.Errorf("%w: XML nesting depth exceeds limit %d", ErrUnsafeXML, maxDepth)
			}
		case xml.EndElement:
			depth--
		}
	}
}

// xmlEscapeText strips illegal XML 1.0 control characters and escapes text for safe embedding.
func xmlEscapeText(s string) string {
	var clean strings.Builder
	clean.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' ||
			(r >= 0x20 && r <= 0xD7FF) ||
			(r >= 0xE000 && r <= 0xFFFD) ||
			(r >= 0x10000 && r <= 0x10FFFF) {
			clean.WriteRune(r)
		}
	}
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(clean.String()))
	return buf.String()
}

// xmlEscapeAttr escapes s for safe use inside a double-quoted XML attribute value.
func xmlEscapeAttr(s string) string {
	escaped := xmlEscapeText(s)
	escaped = strings.ReplaceAll(escaped, "\n", "&#xA;")
	escaped = strings.ReplaceAll(escaped, "\r", "&#xD;")
	escaped = strings.ReplaceAll(escaped, "\t", "&#x9;")
	return escaped
}

// containsRTLScript reports whether s contains any Arabic or Hebrew script codepoint
// (Arabic, Arabic Supplement, Arabic Extended-A/B, Arabic Presentation Forms-A/B, Hebrew).
func containsRTLScript(s string) bool {
	for _, r := range s {
		if (r >= 0x0590 && r <= 0x05FF) ||
			(r >= 0x0600 && r <= 0x06FF) ||
			(r >= 0x0750 && r <= 0x077F) ||
			(r >= 0x0870 && r <= 0x08FF) ||
			(r >= 0xFB50 && r <= 0xFDFF) ||
			(r >= 0xFE70 && r <= 0xFEFF) {
			return true
		}
	}
	return false
}

// effectiveRTL honors an explicit *bool when provided; when nil (omitted), it auto-enables
// RTL if any of texts contain Arabic or Hebrew script.
func effectiveRTL(explicit *bool, texts ...string) bool {
	if explicit != nil {
		return *explicit
	}
	for _, s := range texts {
		if containsRTLScript(s) {
			return true
		}
	}
	return false
}

func effectiveRTLRows(explicit *bool, extra string, rows [][]string) bool {
	if explicit != nil {
		return *explicit
	}
	if containsRTLScript(extra) {
		return true
	}
	for _, r := range rows {
		for _, c := range r {
			if containsRTLScript(c) {
				return true
			}
		}
	}
	return false
}

// atomicWriteFile writes data to a temporary sibling file, syncs it, verifies the target is
// not a symbolic link, and atomically renames it into place.
func atomicWriteFile(absPath string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if fi, lErr := os.Lstat(absPath); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: refusing to overwrite symbolic link %q", ErrSymlinkEscape, absPath)
	}

	tmpFile, err := os.CreateTemp(dir, ".harmony-office-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return err
	}
	if fi, lErr := os.Lstat(absPath); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
		cleanup()
		return fmt.Errorf("%w: target became symbolic link %q", ErrSymlinkEscape, absPath)
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		cleanup()
		return err
	}
	return nil
}

// rewriteZipArchive builds an in-memory ZIP buffer from an existing safeZipArchive,
// replacing entries in replacements, appending entries in additions, and copying all
// other entries verbatim.
func rewriteZipArchive(src *safeZipArchive, replacements map[string][]byte, additions map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	written := make(map[string]bool, len(src.rc.File)+len(additions))
	for _, f := range src.rc.File {
		lowerName := strings.ToLower(f.Name)
		var repData []byte
		var hasRep bool
		if d, ok := replacements[f.Name]; ok {
			repData, hasRep = d, true
		} else {
			for rk, rv := range replacements {
				if strings.ToLower(rk) == lowerName {
					repData, hasRep = rv, true
					break
				}
			}
		}

		if hasRep {
			if err := writeZipEntry(zw, f.Name, repData); err != nil {
				_ = zw.Close()
				return nil, err
			}
		} else {
			if err := zw.Copy(f); err != nil {
				_ = zw.Close()
				return nil, fmt.Errorf("copy zip entry %q: %w", f.Name, err)
			}
		}
		written[lowerName] = true
	}

	for name, data := range additions {
		if err := validateZipEntryName(name); err != nil {
			_ = zw.Close()
			return nil, err
		}
		if written[strings.ToLower(name)] {
			continue
		}
		if err := writeZipEntry(zw, name, data); err != nil {
			_ = zw.Close()
			return nil, err
		}
		written[strings.ToLower(name)] = true
	}

	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finalize zip archive: %w", err)
	}
	return buf.Bytes(), nil
}

func writeZipEntry(zw *zip.Writer, name string, data []byte) error {
	if err := validateZipEntryName(name); err != nil {
		return err
	}
	hdr := &zip.FileHeader{
		Name:   name,
		Method: zip.Deflate,
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("create zip entry %q: %w", name, err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write zip entry %q: %w", name, err)
	}
	return nil
}

type zipPart struct {
	Name string
	Data []byte
}

func buildZipArchive(parts []zipPart) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range parts {
		if err := writeZipEntry(zw, p.Name, p.Data); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zip archive: %w", err)
	}
	return buf.Bytes(), nil
}

// OfficeMetadata captures basic Dublin Core properties from docProps/core.xml when present.
type OfficeMetadata struct {
	Title   string `json:"title,omitempty"`
	Creator string `json:"creator,omitempty"`
}

func parseCoreMetadata(z *safeZipArchive) (*OfficeMetadata, error) {
	if !z.hasEntry("docProps/core.xml") {
		return nil, nil
	}
	data, err := z.readXMLPart("docProps/core.xml")
	if err != nil {
		return nil, fmt.Errorf("docProps/core.xml: %w", err)
	}
	dec := newSafeXMLDecoder(data)
	meta := &OfficeMetadata{}
	var cur string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			cur = t.Name.Local
		case xml.EndElement:
			cur = ""
		case xml.CharData:
			text := strings.TrimSpace(string(t))
			if text == "" {
				continue
			}
			switch cur {
			case "title":
				meta.Title += text
			case "creator":
				meta.Creator += text
			}
		}
	}
	if meta.Title == "" && meta.Creator == "" {
		return nil, nil
	}
	return meta, nil
}

type opcRelationship struct {
	ID         string
	Type       string
	Target     string
	TargetMode string
}

// parseRelationships parses an OPC .rels XML part into a slice of relationships.
func parseRelationships(data []byte) ([]opcRelationship, error) {
	dec := newSafeXMLDecoder(data)
	var rels []opcRelationship
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return rels, nil
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "Relationship" {
			var rel opcRelationship
			for _, a := range se.Attr {
				switch a.Name.Local {
				case "Id":
					rel.ID = a.Value
				case "Type":
					rel.Type = a.Value
				case "Target":
					rel.Target = a.Value
				case "TargetMode":
					rel.TargetMode = a.Value
				}
			}
			rels = append(rels, rel)
		}
	}
}

func buildCorePropsXML(title string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" `)
	b.WriteString(`xmlns:dc="http://purl.org/dc/elements/1.1/">`)
	if title != "" {
		b.WriteString(`<dc:title>`)
		b.WriteString(xmlEscapeText(title))
		b.WriteString(`</dc:title>`)
	}
	b.WriteString(`<dc:creator>harmony-mcp</dc:creator>`)
	b.WriteString(`</cp:coreProperties>`)
	return []byte(b.String())
}

// xmlSpan represents a byte range [Start, End) of an XML element inside a raw UTF-8 XML slice.
type xmlSpan struct {
	Start int
	End   int
}

// findDirectChildSpans scans data with xml.Decoder.RawToken and finds exact byte spans for
// direct children of a container element (matched by local name, ignoring namespace prefix).
// Returns the container's inner start/end offsets and matching child spans with their local names.
type xmlChildElement struct {
	LocalName string
	Span      xmlSpan
	Raw       []byte
}

func splitQName(name xml.Name) string {
	// With RawToken, prefixed tags like "w:p" have Space="w", Local="p".
	return name.Local
}

// scanDirectChildren finds the first container element matching containerLocal and returns
// its exact byte span, its closing-tag start offset (or self-closing tag end), whether it
// was self-closing, its original qualified tag name (preserving namespace prefix), and
// every direct child element span.
func scanDirectChildren(data []byte, containerLocal string) (containerSpan xmlSpan, closeTagStart int, selfClosing bool, containerQName string, children []xmlChildElement, err error) {
	dec := newSafeXMLDecoder(data)
	depth := 0
	inContainer := false
	containerDepth := 0
	childActive := false
	var curChild xmlChildElement

	for {
		before := int(dec.InputOffset())
		tok, tErr := dec.RawToken()
		after := int(dec.InputOffset())
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return xmlSpan{}, 0, false, "", nil, tErr
		}
		switch t := tok.(type) {
		case xml.Directive:
			return xmlSpan{}, 0, false, "", nil, fmt.Errorf("%w: XML directive forbidden", ErrUnsafeXML)
		case xml.StartElement:
			depth++
			local := splitQName(t.Name)
			tagStart := before
			if idx := bytes.IndexByte(data[before:after], '<'); idx >= 0 {
				tagStart = before + idx
			}
			if !inContainer && local == containerLocal {
				inContainer = true
				containerDepth = depth
				containerSpan.Start = tagStart
				if t.Name.Space != "" {
					containerQName = t.Name.Space + ":" + t.Name.Local
				} else {
					containerQName = t.Name.Local
				}
				continue
			}
			if inContainer && depth == containerDepth+1 {
				childActive = true
				curChild = xmlChildElement{
					LocalName: local,
					Span:      xmlSpan{Start: tagStart},
				}
			}
		case xml.EndElement:
			if inContainer && childActive && depth == containerDepth+1 {
				curChild.Span.End = after
				curChild.Raw = data[curChild.Span.Start:curChild.Span.End]
				children = append(children, curChild)
				childActive = false
			}
			if inContainer && depth == containerDepth {
				containerSpan.End = after
				if before == after {
					// Self-closing container tag like <sheetData/> or <p:sldIdLst/>
					selfClosing = true
					closeTagStart = after
				} else {
					closeTagStart = before
					if idx := bytes.IndexByte(data[before:after], '<'); idx >= 0 {
						closeTagStart = before + idx
					}
				}
				return containerSpan, closeTagStart, selfClosing, containerQName, children, nil
			}
			depth--
		}
	}
	return xmlSpan{}, 0, false, "", nil, fmt.Errorf("XML element <%s> not found", containerLocal)
}

// insertIntoContainer inserts snippet before the closing tag of containerLocal, expanding
// self-closing tags (e.g. <p:sldIdLst/>) using the element's original qualified tag name.
func insertIntoContainer(data []byte, containerLocal, snippet string) ([]byte, error) {
	cSpan, closeStart, selfClosing, qname, _, err := scanDirectChildren(data, containerLocal)
	if err != nil {
		return nil, err
	}
	if selfClosing {
		openTag := strings.TrimSuffix(string(data[cSpan.Start:cSpan.End]), "/>") + ">"
		var out bytes.Buffer
		out.Grow(len(data) + len(snippet) + len(qname) + 4)
		out.Write(data[:cSpan.Start])
		out.WriteString(openTag)
		out.WriteString(snippet)
		out.WriteString("</" + qname + ">")
		out.Write(data[cSpan.End:])
		return out.Bytes(), nil
	}
	var out bytes.Buffer
	out.Grow(len(data) + len(snippet))
	out.Write(data[:closeStart])
	out.WriteString(snippet)
	out.Write(data[closeStart:])
	return out.Bytes(), nil
}

// ensureContentTypeOverride inserts an <Override PartName="..." ContentType="..."/> entry
// into [Content_Types].xml if no override for that PartName already exists.
func ensureContentTypeOverride(ctXML []byte, partName, contentType string) ([]byte, error) {
	if !strings.HasPrefix(partName, "/") {
		partName = "/" + partName
	}
	dec := newSafeXMLDecoder(ctXML)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "Override" {
			for _, a := range se.Attr {
				if a.Name.Local == "PartName" && strings.EqualFold(a.Value, partName) {
					return ctXML, nil
				}
			}
		}
	}
	snippet := fmt.Sprintf(`<Override PartName="%s" ContentType="%s"/>`, xmlEscapeAttr(partName), xmlEscapeAttr(contentType))
	return insertIntoContainer(ctXML, "Types", snippet)
}

// appendRelationship inserts a new <Relationship .../> entry into a .rels XML document and returns the updated XML.
func appendRelationship(relsXML []byte, id, relType, target string) ([]byte, error) {
	snippet := fmt.Sprintf(`<Relationship Id="%s" Type="%s" Target="%s"/>`,
		xmlEscapeAttr(id), xmlEscapeAttr(relType), xmlEscapeAttr(target))
	return insertIntoContainer(relsXML, "Relationships", snippet)
}

func nextRelID(rels []opcRelationship) string {
	used := make(map[string]bool, len(rels))
	for _, r := range rels {
		used[strings.ToLower(r.ID)] = true
	}
	for i := 1; ; i++ {
		cand := fmt.Sprintf("rId%d", i)
		if !used[strings.ToLower(cand)] {
			return cand
		}
	}
}
