package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/d1n-go/dbf"
)

// kind is how a column's values are written.
type kind int

const (
	kindText       kind = iota // decoded text: C, V
	kindNumber                 // N, F; VFP I, B, Y
	kindBool                   // L
	kindDate                   // D, written as YYYY-MM-DD
	kindDateTime               // VFP T
	kindMemoText               // M: memo contents, decoded
	kindMemoBinary             // G, P, W, dBase B, binary M: memo contents, base64
	kindBinary                 // binary C and V, Q: base64
	kindDeleted                // the deletion flag, with -deleted
)

// column is one output column.
type column struct {
	name     string
	index    int // field index in the table; -1 for kindDeleted
	kind     kind
	nullable bool
	jsonKey  []byte // `"NAME":`, escaped
}

// Visual FoxPro field flags.
const (
	flagNullable = 0x02
	flagBinary   = 0x04
)

// planColumns chooses the output columns: the named fields in that order,
// or all fields except VFP system fields.
func planColumns(r *dbf.Reader, names []string, withDeleted bool) ([]column, error) {
	fields := r.Fields()
	vfp := isVFP(r.FileType())
	var idx []int
	if len(names) == 0 {
		for i, f := range fields {
			if f.Flags&0x01 == 0 { // system fields such as _NullFlags
				idx = append(idx, i)
			}
		}
	} else {
		for _, n := range names {
			i := r.FieldIndex(n)
			if i < 0 {
				return nil, fmt.Errorf("%w: no field %q in the table", errUsage, n)
			}
			idx = append(idx, i)
		}
	}

	cols := make([]column, 0, len(idx)+1)
	if withDeleted {
		cols = append(cols, newColumn("_deleted", -1, kindDeleted, false))
	}
	for _, i := range idx {
		f := fields[i]
		cols = append(cols, newColumn(f.Name, i, fieldKind(f, vfp), f.Flags&flagNullable != 0))
	}
	return cols, nil
}

func newColumn(name string, index int, k kind, nullable bool) column {
	key := appendJSONString(nil, []byte(name))
	return column{name: name, index: index, kind: k, nullable: nullable, jsonKey: append(key, ':')}
}

func isVFP(ft dbf.FileType) bool {
	return ft == dbf.VisualFoxPro || ft == dbf.VisualFoxProAI || ft == dbf.VisualFoxProVarchar
}

func fieldKind(f dbf.Field, vfp bool) kind {
	binary := vfp && f.Flags&flagBinary != 0
	switch f.Type {
	case 'C', 'V':
		if binary {
			return kindBinary
		}
		return kindText
	case 'N', 'F':
		return kindNumber
	case 'I', 'Y':
		if vfp {
			return kindNumber
		}
	case 'B':
		if vfp {
			return kindNumber
		}
		return kindMemoBinary
	case 'L':
		return kindBool
	case 'D':
		return kindDate
	case 'T':
		if vfp {
			return kindDateTime
		}
	case 'M':
		if binary {
			return kindMemoBinary
		}
		return kindMemoText
	case 'G', 'P', 'W':
		return kindMemoBinary
	case 'Q':
		return kindBinary
	}
	return kindText // unsupported types fail when read
}

// encoder writes records in one output format. Implementations are safe
// for concurrent use; per-goroutine state lives in scratch.
type encoder interface {
	header() []byte
	appendRecord(dst []byte, s *scratch, row dbf.Row) ([]byte, error)
}

// scratch holds per-goroutine buffers.
type scratch struct {
	tmp []byte
}

// memoWarning reports a missing memo file once per run.
type memoWarning struct {
	once sync.Once
	warn func()
}

// memoValue returns memo contents, or ok == false for an empty field or a
// missing memo file.
func memoValue(row dbf.Row, col *column, w *memoWarning) (s string, ok bool, err error) {
	if col.kind == kindMemoBinary {
		b, err := row.Memo(col.index)
		s = string(b)
		ok, err = memoResult(err, w)
		return s, ok, err
	}
	s, err = row.MemoString(col.index)
	ok, err = memoResult(err, w)
	return s, ok, err
}

func memoResult(err error, w *memoWarning) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, dbf.ErrNull):
		return false, nil
	case errors.Is(err, dbf.ErrNoMemo):
		w.once.Do(w.warn)
		return false, nil
	}
	return false, err
}

// isoDate rewrites a YYYYMMDD date as YYYY-MM-DD; ok is false for anything else.
func isoDate(dst, d []byte) ([]byte, bool) {
	if len(d) != 8 {
		return dst, false
	}
	for _, c := range d {
		if c < '0' || c > '9' {
			return dst, false
		}
	}
	return append(dst, d[0], d[1], d[2], d[3], '-', d[4], d[5], '-', d[6], d[7]), true
}

// csvEncoder writes RFC 4180 CSV with a header row.
type csvEncoder struct {
	cols      []column
	delimiter byte
	noHeader  bool
	memo      *memoWarning
}

func (e *csvEncoder) header() []byte {
	if e.noHeader {
		return nil
	}
	var b []byte
	for i, c := range e.cols {
		if i > 0 {
			b = append(b, e.delimiter)
		}
		b = e.appendField(b, []byte(c.name))
	}
	return append(b, '\n')
}

func (e *csvEncoder) appendRecord(dst []byte, s *scratch, row dbf.Row) ([]byte, error) {
	for i := range e.cols {
		col := &e.cols[i]
		if i > 0 {
			dst = append(dst, e.delimiter)
		}
		if col.kind == kindDeleted {
			dst = strconv.AppendBool(dst, row.Deleted())
			continue
		}
		if col.nullable && row.IsNull(col.index) {
			continue
		}
		var err error
		switch col.kind {
		case kindMemoText, kindMemoBinary:
			v, ok, err := memoValue(row, col, e.memo)
			if err != nil {
				return dst, err
			}
			if !ok {
				continue
			}
			if col.kind == kindMemoBinary {
				dst = base64.StdEncoding.AppendEncode(dst, []byte(v))
			} else {
				dst = e.appendField(dst, []byte(v))
			}
		case kindBinary:
			dst = base64.StdEncoding.AppendEncode(dst, row.Raw(col.index))
		case kindDate:
			s.tmp, err = row.AppendString(s.tmp[:0], col.index)
			if err != nil {
				return dst, err
			}
			var ok bool
			if dst, ok = isoDate(dst, s.tmp); !ok {
				dst = e.appendField(dst, s.tmp)
			}
		default:
			start := len(dst)
			dst, err = row.AppendString(dst, col.index)
			if err != nil {
				return dst, err
			}
			if e.needsQuotes(dst[start:]) {
				s.tmp = append(s.tmp[:0], dst[start:]...)
				dst = e.appendQuoted(dst[:start], s.tmp)
			}
		}
	}
	return append(dst, '\n'), nil
}

// appendField appends v, quoted if needed.
func (e *csvEncoder) appendField(dst, v []byte) []byte {
	if e.needsQuotes(v) {
		return e.appendQuoted(dst, v)
	}
	return append(dst, v...)
}

func (e *csvEncoder) needsQuotes(v []byte) bool {
	for _, c := range v {
		if c == e.delimiter || c == '"' || c == '\n' || c == '\r' {
			return true
		}
	}
	return false
}

func (e *csvEncoder) appendQuoted(dst, v []byte) []byte {
	dst = append(dst, '"')
	for _, c := range v {
		if c == '"' {
			dst = append(dst, '"')
		}
		dst = append(dst, c)
	}
	return append(dst, '"')
}

// jsonlEncoder writes one JSON object per line. Numbers are written as they
// are stored, so decimal values keep their exact digits.
type jsonlEncoder struct {
	cols []column
	memo *memoWarning
}

func (e *jsonlEncoder) header() []byte { return nil }

func (e *jsonlEncoder) appendRecord(dst []byte, s *scratch, row dbf.Row) ([]byte, error) {
	dst = append(dst, '{')
	for i := range e.cols {
		col := &e.cols[i]
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, col.jsonKey...)
		if col.kind == kindDeleted {
			dst = strconv.AppendBool(dst, row.Deleted())
			continue
		}
		if col.nullable && row.IsNull(col.index) {
			dst = append(dst, "null"...)
			continue
		}
		var err error
		switch col.kind {
		case kindMemoText, kindMemoBinary:
			v, ok, err := memoValue(row, col, e.memo)
			if err != nil {
				return dst, err
			}
			switch {
			case !ok:
				dst = append(dst, "null"...)
			case col.kind == kindMemoBinary:
				dst = appendJSONBase64(dst, []byte(v))
			default:
				dst = appendJSONString(dst, []byte(v))
			}
		case kindBinary:
			dst = appendJSONBase64(dst, row.Raw(col.index))
		case kindNumber, kindBool, kindDate, kindDateTime:
			s.tmp, err = row.AppendString(s.tmp[:0], col.index)
			if err != nil {
				return dst, err
			}
			dst = appendJSONScalar(dst, col.kind, s.tmp)
		default:
			start := len(dst)
			dst = append(dst, '"')
			dst, err = row.AppendString(dst, col.index)
			if err != nil {
				return dst, err
			}
			if needsJSONEscape(dst[start+1:]) {
				s.tmp = append(s.tmp[:0], dst[start+1:]...)
				dst = appendJSONString(dst[:start], s.tmp)
			} else {
				dst = append(dst, '"')
			}
		}
	}
	return append(dst, '}', '\n'), nil
}

// appendJSONScalar writes a number, logical, date or datetime given as text.
// Blank values are null; text that is not valid for the kind is a string.
func appendJSONScalar(dst []byte, k kind, v []byte) []byte {
	if len(v) == 0 {
		return append(dst, "null"...)
	}
	switch k {
	case kindNumber:
		if isJSONNumber(v) {
			return append(dst, v...)
		}
	case kindBool:
		return append(dst, v...) // "true" or "false"
	case kindDate:
		dst = append(dst, '"')
		if d, ok := isoDate(dst, v); ok {
			return append(d, '"')
		}
		dst = dst[:len(dst)-1]
	}
	return appendJSONString(dst, v)
}

// isJSONNumber reports whether v matches the JSON number grammar.
func isJSONNumber(v []byte) bool {
	i := 0
	if i < len(v) && v[i] == '-' {
		i++
	}
	digits := func() int {
		n := 0
		for i < len(v) && v[i] >= '0' && v[i] <= '9' {
			i++
			n++
		}
		return n
	}
	start := i
	if n := digits(); n == 0 || (n > 1 && v[start] == '0') {
		return false
	}
	if i < len(v) && v[i] == '.' {
		i++
		if digits() == 0 {
			return false
		}
	}
	if i < len(v) && (v[i] == 'e' || v[i] == 'E') {
		i++
		if i < len(v) && (v[i] == '+' || v[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == len(v)
}

// needsJSONEscape reports whether v cannot be written between quotes as is.
func needsJSONEscape(v []byte) bool {
	nonASCII := false
	for _, c := range v {
		switch {
		case c < 0x20 || c == '"' || c == '\\':
			return true
		case c >= utf8.RuneSelf:
			nonASCII = true
		}
	}
	return nonASCII && !utf8.Valid(v)
}

// appendJSONString appends v as a JSON string. Invalid UTF-8 becomes U+FFFD.
func appendJSONString(dst, v []byte) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(v); {
		c := v[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				dst = append(dst, '\\', c)
			case c == '\n':
				dst = append(dst, '\\', 'n')
			case c == '\r':
				dst = append(dst, '\\', 'r')
			case c == '\t':
				dst = append(dst, '\\', 't')
			case c < 0x20:
				dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xF])
			default:
				dst = append(dst, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(v[i:])
		if r == utf8.RuneError && size == 1 {
			dst = append(dst, "�"...)
		} else {
			dst = append(dst, v[i:i+size]...)
		}
		i += size
	}
	return append(dst, '"')
}

func appendJSONBase64(dst, v []byte) []byte {
	dst = append(dst, '"')
	dst = base64.StdEncoding.AppendEncode(dst, v)
	return append(dst, '"')
}
