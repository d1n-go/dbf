package dbf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Memo errors.
var (
	ErrNoMemo      = errors.New("memo file not available")
	ErrInvalidMemo = errors.New("invalid memo file")
)

// Memo fields (M, G, P; W in Visual FoxPro; B in dBase) store a block number
// in a separate memo file: .fpt for FoxPro and Visual FoxPro tables, .dbt for
// dBase. Memo contents are read on demand, one ReadAt per value, so streaming
// the table stays sequential.

// memoFormat is the layout of a memo file.
type memoFormat int

const (
	memoDBT memoFormat = iota // dBase III (text ended by 0x1A) or dBase IV (length-prefixed blocks)
	memoFPT                   // FoxPro: big-endian header, length-prefixed blocks
)

// memoFile reads values from a memo file.
type memoFile struct {
	ra        io.ReaderAt
	size      int64
	format    memoFormat
	blockSize int64
}

// WithMemo sets the memo file (.dbt or .fpt) holding the contents of memo
// fields, with its size in bytes, as for zip.NewReader. NewFromFile finds the
// memo file next to the table by itself. A nil ra is ignored.
func WithMemo(ra io.ReaderAt, size int64) Option {
	return func(r *Reader) {
		if ra != nil {
			r.memo = &memoFile{ra: ra, size: size}
		}
	}
}

// memoFormatFor returns the memo file layout used by a table type.
func memoFormatFor(ft FileType) (memoFormat, error) {
	switch ft {
	case VisualFoxPro, VisualFoxProAI, VisualFoxProVarchar, FoxPro2, FoxBASE2:
		return memoFPT, nil
	case HiPerSix:
		return 0, fmt.Errorf("%w: SMT memo files are not supported", ErrInvalidMemo)
	default:
		return memoDBT, nil
	}
}

// init reads the memo file header.
func (m *memoFile) init(ft FileType) error {
	format, err := memoFormatFor(ft)
	if err != nil {
		return err
	}
	m.format = format

	var hdr [22]byte
	if m.size < int64(len(hdr)) {
		return fmt.Errorf("%w: %d-byte file is too small for a header", ErrInvalidMemo, m.size)
	}
	if _, err := m.ra.ReadAt(hdr[:], 0); err != nil {
		return fmt.Errorf("read memo header: %w", err)
	}

	switch {
	case format == memoFPT:
		m.blockSize = int64(binary.BigEndian.Uint16(hdr[6:8]))
		if m.blockSize == 0 {
			return fmt.Errorf("%w: block size 0", ErrInvalidMemo)
		}
	case ft == FoxBASEPlusMemo:
		m.blockSize = 512 // dBase III: fixed block size, header bytes are unused
	default:
		// dBase IV stores the block size at offset 20; older files leave it zero
		m.blockSize = int64(binary.LittleEndian.Uint16(hdr[20:22]))
		if m.blockSize == 0 {
			m.blockSize = 512
		}
	}
	return nil
}

// dBaseIVBlock starts every value in a dBase IV memo file.
var dBaseIVBlock = []byte{0xFF, 0xFF, 0x08, 0x00}

// appendBlock appends the value stored at block to dst.
func (m *memoFile) appendBlock(dst []byte, block int64) ([]byte, error) {
	off := block * m.blockSize
	if block <= 0 || off/m.blockSize != block || off >= m.size {
		return dst, fmt.Errorf("%w: block %d is outside the %d-byte file", ErrInvalidMemo, block, m.size)
	}

	var hdr [8]byte
	n, err := m.ra.ReadAt(hdr[:min(int64(len(hdr)), m.size-off)], off)
	if err != nil && !errors.Is(err, io.EOF) {
		return dst, fmt.Errorf("read memo block %d: %w", block, err)
	}

	switch {
	case m.format == memoFPT:
		if n < len(hdr) {
			return dst, fmt.Errorf("%w: block %d header is truncated", ErrInvalidMemo, block)
		}
		// hdr[0:4] is the value type: 0 picture, 1 text, 2 object
		return m.appendRange(dst, block, off+8, int64(binary.BigEndian.Uint32(hdr[4:8])))

	case n == len(hdr) && bytes.Equal(hdr[:4], dBaseIVBlock):
		length := int64(binary.LittleEndian.Uint32(hdr[4:8])) // includes the 8-byte header
		if length < 8 {
			return dst, fmt.Errorf("%w: block %d length %d", ErrInvalidMemo, block, length)
		}
		return m.appendRange(dst, block, off+8, length-8)

	default:
		return m.appendTerminated(dst, block, off)
	}
}

// maxMemoLength is the largest memo value appendRange allocates: the int
// limit, which a 4 GB memo length exceeds where int has 32 bits. A variable
// so that tests can lower it.
var maxMemoLength int64 = math.MaxInt

// appendRange appends n bytes at off to dst.
func (m *memoFile) appendRange(dst []byte, block, off, n int64) ([]byte, error) {
	if n > m.size-off {
		return dst, fmt.Errorf("%w: block %d length %d exceeds the %d-byte file", ErrInvalidMemo, block, n, m.size)
	}
	if n > maxMemoLength-int64(len(dst)) {
		return dst, fmt.Errorf("%w: block %d length %d is too large", ErrInvalidMemo, block, n)
	}
	start := len(dst)
	dst = slices.Grow(dst, int(n))[:start+int(n)]
	got, err := m.ra.ReadAt(dst[start:], off)
	if got < int(n) {
		// the data ends early: the size given to WithMemo was too large
		if err == nil || errors.Is(err, io.EOF) {
			return dst[:start], fmt.Errorf("%w: block %d is truncated: %w", ErrInvalidMemo, block, io.ErrUnexpectedEOF)
		}
		return dst[:start], fmt.Errorf("read memo block %d: %w", block, err)
	}
	return dst, nil
}

// appendTerminated appends a dBase III value: text from off up to the first
// 0x1A end-of-text marker, or to the end of the file.
func (m *memoFile) appendTerminated(dst []byte, block, off int64) ([]byte, error) {
	const step = 512
	for off < m.size {
		n := int(min(step, m.size-off))
		start := len(dst)
		dst = slices.Grow(dst, n)[:start+n]
		got, err := m.ra.ReadAt(dst[start:], off)
		if err != nil && !errors.Is(err, io.EOF) {
			return dst[:start], fmt.Errorf("read memo block %d: %w", block, err)
		}
		dst = dst[:start+got] // never return bytes that were not read
		if i := bytes.IndexByte(dst[start:], 0x1A); i >= 0 {
			return dst[:start+i], nil
		}
		if got < n {
			return dst, nil // the data ends early: the text runs to the end
		}
		off += int64(n)
	}
	return dst, nil
}

// isMemoField reports whether f stores a memo block number.
func (r *Reader) isMemoField(f *Field) bool {
	switch f.Type {
	case 'M', 'G', 'P':
		return true
	case 'W':
		return r.vfp
	case 'B':
		return !r.vfp // a double in Visual FoxPro, a binary memo in dBase
	}
	return false
}

// hasMemoFields reports whether the table has any memo field.
func (r *Reader) hasMemoFields() bool {
	for i := range r.fields {
		if r.isMemoField(&r.fields[i]) {
			return true
		}
	}
	return false
}

// openSiblingMemo opens the memo file next to the table at path, matching
// the extension case-insensitively. A missing memo file is not an error:
// reading a memo value then returns ErrNoMemo.
func (r *Reader) openSiblingMemo(path string) error {
	format, err := memoFormatFor(r.fileType)
	if err != nil {
		// an unsupported memo format behaves like a missing memo file
		return nil
	}
	ext := ".dbt"
	if format == memoFPT {
		ext = ".fpt"
	}
	memoPath := findSibling(strings.TrimSuffix(path, filepath.Ext(path)), ext)
	if memoPath == "" {
		return nil
	}

	f, err := os.Open(memoPath)
	if err != nil {
		return fmt.Errorf("open memo file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("stat memo file: %w", err)
	}
	m := &memoFile{ra: f, size: info.Size()}
	if err := m.init(r.fileType); err != nil {
		_ = f.Close()
		return fmt.Errorf("%s: %w", memoPath, err)
	}
	r.memo, r.memoFile = m, f
	return nil
}

// findSibling returns the existing file base+ext, trying the extension in
// lower and upper case and then any case; "" if there is none.
func findSibling(base, ext string) string {
	for _, p := range []string{base + ext, base + strings.ToUpper(ext)} {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p
		}
	}
	dir, name := filepath.Split(base)
	entries, err := os.ReadDir(filepath.Clean(dir + "."))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.Type().IsRegular() && strings.EqualFold(e.Name(), name+ext) {
			return filepath.Join(dir, e.Name())
		}
	}
	return ""
}

// memoBlock returns the memo block number stored in field i.
func (row Row) memoBlock(i int) (int64, error) {
	if err := row.check(i); err != nil {
		return 0, err
	}
	f := &row.r.fields[i]
	if !row.r.isMemoField(f) {
		return 0, unsupported(f, "Memo")
	}
	return row.Int64(i)
}

// AppendMemo appends the contents of memo field i, read from the memo file,
// to dst. It returns ErrNull for an empty memo field and ErrNoMemo if the
// Reader has no memo file.
func (row Row) AppendMemo(dst []byte, i int) ([]byte, error) {
	block, err := row.memoBlock(i)
	if err != nil {
		return dst, err
	}
	if row.r.memo == nil {
		return dst, ErrNoMemo
	}
	dst, err = row.r.memo.appendBlock(dst, block)
	if err != nil {
		return dst, fieldError(&row.r.fields[i], err)
	}
	return dst, nil
}

// Memo returns the contents of memo field i as stored, in a new slice. See
// AppendMemo.
func (row Row) Memo(i int) ([]byte, error) {
	return row.AppendMemo(nil, i)
}

// MemoString returns the contents of memo field i: text of an M field
// decoded to UTF-8, the stored bytes for binary memos (G, P, W, dBase B, and
// M with the VFP binary flag). See AppendMemo.
func (row Row) MemoString(i int) (string, error) {
	if err := row.check(i); err != nil {
		return "", err
	}
	raw, err := row.AppendMemo(row.r.memoBuf[:0], i)
	row.r.memoBuf = raw[:0]
	if err != nil {
		return "", err
	}
	f := &row.r.fields[i]
	if f.Type != 'M' || f.Flags&flagBinary != 0 {
		return string(raw), nil
	}
	text, err := row.r.appendText(row.r.scratch[:0], raw)
	row.r.scratch = text[:0]
	if err != nil {
		return "", fieldError(f, err)
	}
	return string(text), nil
}
