package dbf

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"time"
)

// Row is a view of the record loaded by the last successful Next. It decodes
// field values on demand, straight from the record bytes, so reading only the
// fields needed is cheap and typed accessors do not go through strings.
//
// A Row is valid only until the next call to Next: its methods then see the
// next record, and slices returned by Raw are overwritten. Field positions are
// indexes into Fields; FieldIndex looks one up by name. An index out of range
// gives ErrFieldIndex (Raw returns nil and IsNull false), and methods of the
// zero Row give ErrReadBeforeNext.
//
// Typed accessors return ErrNull, unwrapped, for a VFP null and for a blank
// value (spaces or NULs, '?' in a logical field, an all-zero VFP datetime or
// memo block number). They return an error wrapping ErrUnsupportedType when
// the field type cannot be converted to the requested Go type.
type Row struct {
	r   *Reader
	rec []byte
}

// Row returns a view of the record loaded by the last successful Next.
// Unlike Read, it does not consume the record: Read may still be called.
// It returns ErrReadBeforeNext if Next was not called or returned false.
func (r *Reader) Row() (Row, error) {
	if r.err != nil {
		return Row{}, r.err
	}
	if !r.loaded {
		return Row{}, ErrReadBeforeNext
	}
	return Row{r: r, rec: r.buf}, nil
}

// check reports a zero Row or a field index out of range.
func (row Row) check(i int) error {
	if row.r == nil {
		return ErrReadBeforeNext
	}
	if i < 0 || i >= len(row.r.fields) {
		return fmt.Errorf("%w: %d not in [0, %d)", ErrFieldIndex, i, len(row.r.fields))
	}
	return nil
}

// Deleted reports whether the record is marked as deleted.
func (row Row) Deleted() bool {
	return len(row.rec) > 0 && row.rec[0] == 0x2A
}

// Raw returns the bytes stored for field i, without decoding or trimming,
// or nil for an invalid index. The slice aliases the reader's buffer and
// must not be modified.
func (row Row) Raw(i int) []byte {
	if row.check(i) != nil {
		return nil
	}
	start := row.r.offsets[i]
	return row.rec[start : start+int(row.r.fields[i].Length)]
}

// IsNull reports whether field i holds a VFP null. Fields of other formats
// are never null; see ErrNull for blank values.
func (row Row) IsNull(i int) bool {
	if row.check(i) != nil {
		return false
	}
	_, null, err := row.r.fieldData(row.rec, i)
	return err == nil && null
}

// String returns field i decoded as in Record.Data: "" for a null value.
func (row Row) String(i int) (string, error) {
	if err := row.check(i); err != nil {
		return "", err
	}
	b, err := row.AppendString(row.r.scratch[:0], i)
	row.r.scratch = b[:0]
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// AppendString appends field i, decoded as in Record.Data, to dst. It does not
// allocate when dst has enough capacity.
func (row Row) AppendString(dst []byte, i int) ([]byte, error) {
	if err := row.check(i); err != nil {
		return dst, err
	}
	data, null, err := row.r.fieldData(row.rec, i)
	if err != nil || null {
		return dst, err
	}
	field := &row.r.fields[i]
	dst, err = row.r.appendValue(dst, field, data)
	if err != nil {
		return dst, fmt.Errorf("decode field %s: %w", field.Name, err)
	}
	return dst, nil
}

// value returns field i's data, or ErrNull for a VFP null.
func (row Row) value(i int) (*Field, []byte, error) {
	if err := row.check(i); err != nil {
		return nil, nil, err
	}
	data, null, err := row.r.fieldData(row.rec, i)
	if err != nil {
		return nil, nil, err
	}
	if null {
		return nil, nil, ErrNull
	}
	return &row.r.fields[i], data, nil
}

// unsupported reports a field type that cannot be converted to a Go type.
func unsupported(f *Field, to string) error {
	return fmt.Errorf("%w: %s of field %s of type %q", ErrUnsupportedType, to, f.Name, f.Type)
}

// fieldError wraps a conversion error with the field name.
func fieldError(f *Field, err error) error {
	return fmt.Errorf("field %s: %w", f.Name, err)
}

// Int64 returns field i as an integer. Supported types: N and F holding an
// integer (a fractional part of zeros is allowed), VFP I, and memo block
// numbers (M, G, P, W; B in non-VFP tables).
func (row Row) Int64(i int) (int64, error) {
	f, data, err := row.value(i)
	if err != nil {
		return 0, err
	}
	vfp := row.r.vfp
	switch {
	case vfp && f.Type == 'I':
		v, err := vfpInt(data)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return int64(v), nil

	case vfp && (f.Type == 'M' || f.Type == 'G' || f.Type == 'P' || f.Type == 'W'):
		if len(data) != 4 {
			return 0, fieldError(f, fmt.Errorf("memo field length %d, want 4", len(data)))
		}
		block := binary.LittleEndian.Uint32(data)
		if block == 0 {
			return 0, ErrNull
		}
		return int64(block), nil

	case vfp && f.Type == 'B', vfp && f.Type == 'Y':
		return 0, unsupported(f, "Int64")

	case f.Type == 'N', f.Type == 'F', f.Type == 'M', f.Type == 'G', f.Type == 'P', f.Type == 'B':
		b := trimBlank(data)
		if len(b) == 0 {
			return 0, ErrNull
		}
		v, err := parseInt(b)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return v, nil
	}
	return 0, unsupported(f, "Int64")
}

// Float64 returns field i as a float. Supported types: N, F, and VFP B, Y
// (currency) and I.
func (row Row) Float64(i int) (float64, error) {
	f, data, err := row.value(i)
	if err != nil {
		return 0, err
	}
	vfp := row.r.vfp
	switch {
	case vfp && f.Type == 'B':
		v, err := vfpDouble(data)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return v, nil

	case vfp && f.Type == 'Y':
		v, err := vfpCurrency(data)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return float64(v) / 10000, nil

	case vfp && f.Type == 'I':
		v, err := vfpInt(data)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return float64(v), nil

	case f.Type == 'N', f.Type == 'F':
		b := trimBlank(data)
		if len(b) == 0 {
			return 0, ErrNull
		}
		v, err := parseFloat(b)
		if err != nil {
			return 0, fieldError(f, err)
		}
		return v, nil
	}
	return 0, unsupported(f, "Float64")
}

// Bool returns logical field i: T/t/Y/y is true, F/f/N/n is false, and an
// unset value ('?' or blank) is ErrNull.
func (row Row) Bool(i int) (bool, error) {
	f, data, err := row.value(i)
	if err != nil {
		return false, err
	}
	if f.Type != 'L' {
		return false, unsupported(f, "Bool")
	}
	b := trimBlank(data)
	if len(b) == 0 || b[0] == '?' {
		return false, ErrNull
	}
	v, ok := parseLogical(b)
	if !ok {
		return false, fieldError(f, fmt.Errorf("invalid logical value %q", b))
	}
	return v, nil
}

// Time returns date field i (D, as midnight UTC) or VFP datetime field i (T,
// in UTC with millisecond precision). An empty or all-zero date is ErrNull.
func (row Row) Time(i int) (time.Time, error) {
	f, data, err := row.value(i)
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case f.Type == 'D':
		b := trimBlank(data)
		if len(b) == 0 || string(b) == "00000000" {
			return time.Time{}, ErrNull
		}
		t, err := parseDate(b)
		if err != nil {
			return time.Time{}, fieldError(f, err)
		}
		return t, nil

	case row.r.vfp && f.Type == 'T':
		if len(data) != 8 {
			return time.Time{}, fieldError(f, fmt.Errorf("datetime field length %d, want 8", len(data)))
		}
		day := int64(int32(binary.LittleEndian.Uint32(data[:4])))
		ms := int64(int32(binary.LittleEndian.Uint32(data[4:])))
		if day == 0 && ms == 0 {
			return time.Time{}, ErrNull
		}
		return time.UnixMilli((day-julianDayUnixEpoch)*86400*1000 + ms).UTC(), nil
	}
	return time.Time{}, unsupported(f, "Time")
}

// parseDate parses a YYYYMMDD date and rejects impossible ones such as February 30.
func parseDate(b []byte) (time.Time, error) {
	if len(b) != 8 {
		return time.Time{}, fmt.Errorf("invalid date %q", b)
	}
	var n [3]int
	for k, part := range [][]byte{b[:4], b[4:6], b[6:]} {
		for _, c := range part {
			if c < '0' || c > '9' {
				return time.Time{}, fmt.Errorf("invalid date %q", b)
			}
			n[k] = n[k]*10 + int(c-'0')
		}
	}
	t := time.Date(n[0], time.Month(n[1]), n[2], 0, 0, 0, 0, time.UTC)
	if t.Year() != n[0] || int(t.Month()) != n[1] || t.Day() != n[2] {
		return time.Time{}, fmt.Errorf("invalid date %q", b)
	}
	return t, nil
}

// parseInt parses a decimal integer, allowing a fractional part of zeros
// ("12.00"), as stored in N fields with decimals. Plain digits up to 18 long
// are parsed without allocating.
func parseInt(b []byte) (int64, error) {
	s := b
	neg := false
	if len(s) > 0 && (s[0] == '-' || s[0] == '+') {
		neg = s[0] == '-'
		s = s[1:]
	}
	for k, c := range s {
		if c == '.' {
			for _, z := range s[k+1:] {
				if z != '0' {
					return 0, fmt.Errorf("%q is not an integer", b)
				}
			}
			s = s[:k]
			break
		}
	}
	if len(s) == 0 || len(s) > 18 {
		return parseIntSlow(b, neg, s)
	}
	var v int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return parseIntSlow(b, neg, s)
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	return v, nil
}

// parseIntSlow parses the integer digits s with strconv, for overflow
// detection and error messages; b is the whole value for errors.
func parseIntSlow(b []byte, neg bool, s []byte) (int64, error) {
	str := string(s)
	if neg {
		str = "-" + str
	}
	v, err := strconv.ParseInt(str, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q: %w", b, err)
	}
	return v, nil
}

// pow10 holds the powers of ten that are exact in a float64.
var pow10 = [...]float64{1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10, 1e11, 1e12, 1e13, 1e14, 1e15}

// parseFloat parses a decimal number. Plain values with at most 15 digits are
// parsed without allocating: both the digits and the power of ten are exact
// in a float64, so one division rounds correctly. Anything else (exponents,
// more digits) goes through strconv.
func parseFloat(b []byte) (float64, error) {
	s := b
	neg := false
	if len(s) > 0 && (s[0] == '-' || s[0] == '+') {
		neg = s[0] == '-'
		s = s[1:]
	}
	var mant uint64
	digits, frac := 0, 0
	dot := false
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			mant = mant*10 + uint64(c-'0')
			digits++
			if dot {
				frac++
			}
		case c == '.' && !dot:
			dot = true
		default:
			return parseFloatSlow(b)
		}
	}
	if digits == 0 || digits >= len(pow10) {
		return parseFloatSlow(b)
	}
	v := float64(mant) / pow10[frac]
	if neg {
		v = -v
	}
	return v, nil
}

func parseFloatSlow(b []byte) (float64, error) {
	v, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number %q: %w", b, err)
	}
	return v, nil
}
