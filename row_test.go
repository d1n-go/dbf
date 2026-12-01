package dbf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/charmap"
)

// dBaseRowTable builds a dBase III table with one field of every plain type.
func dBaseRowTable(records ...string) []byte {
	fields := []testField{
		{"NAME", 'C', 8, 0},
		{"QTY", 'N', 6, 0},
		{"SUM", 'N', 8, 0},
		{"DT", 'D', 8, 0},
		{"OK", 'L', 1, 0},
		{"NOTE", 'M', 4, 0},
	}
	recs := make([][]byte, len(records))
	for i, r := range records {
		b, err := charmap.Windows1251.NewEncoder().Bytes([]byte(r))
		if err != nil || len(b) != 35 {
			panic(fmt.Sprintf("bad test record %q: %d bytes, %v", r, len(b), err))
		}
		recs[i] = b
	}
	return buildDBF(0x03, fields, recs...)
}

// Records for dBaseRowTable: NAME C8, QTY N6, SUM N8, DT D8, OK L1, NOTE M4.
const (
	dBaseRec1 = "Петров  " + "    42" + "  -12.50" + "20240229" + "T" + "  12"
	dBaseRec2 = "        " + "\x00\x00\x00\x00\x00\x00" + "        " + "        " + "?" + "    "
	dBaseRec3 = "x       " + "  1.25" + "  1.5E3 " + "20230231" + "X" + "    "
)

// vfpRowTable builds a VFP table with binary types and nullable fields.
// Null bits: QTY=0, NAME varlength=1, NAME null=2.
func vfpRowTable() []byte {
	fields := []testField{
		{"QTY", 'I', 4, flagNullable},
		{"DBL", 'B', 8, 0},
		{"CUR", 'Y', 8, 0},
		{"TS", 'T', 8, 0},
		{"MEMO", 'M', 4, 0},
		{"NAME", 'V', 6, flagNullable},
		{"_NullFlags", '0', 1, flagSystem},
	}
	jd := uint32(julianDayUnixEpoch + time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC).Unix()/86400)
	ms := uint32((10*3600+30*60)*1000 + 250)
	name, _ := charmap.Windows1251.NewEncoder().Bytes([]byte("Иван"))
	short := append(append([]byte{}, name...), 0, byte(len(name)))

	rec1 := slices.Concat(le32(42), le64(math.Float64bits(-2.5)), le64(123456), le32(jd), le32(ms), le32(7), short, []byte{0x02})
	rec2 := slices.Concat(le32(0), make([]byte, 8), make([]byte, 8), make([]byte, 8), le32(0), make([]byte, 6), []byte{0x05})
	return buildDBF(0x32, fields, rec1, rec2)
}

func loadRow(t *testing.T, data []byte, n int) (*Reader, Row) {
	t.Helper()
	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	for range n + 1 {
		if !r.Next() {
			t.Fatalf("Next() returned false: %v", r.Err())
		}
	}
	row, err := r.Row()
	if err != nil {
		t.Fatalf("Row() failed: %v", err)
	}
	return r, row
}

func TestTextTableMatchesDecoder(t *testing.T) {
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	for _, cm := range []*charmap.Charmap{
		charmap.CodePage866, charmap.CodePage852, charmap.Windows1251,
		charmap.Windows1252, charmap.CodePage437, charmap.CodePage850,
	} {
		want, err := cm.NewDecoder().Bytes(all)
		if err != nil {
			t.Fatal(err)
		}
		tbl := newTextTable(cm)
		if got := tbl.appendDecoded(nil, all); !bytes.Equal(got, want) {
			t.Errorf("%v: table decoding differs from x/text decoder", cm)
		}
		// appending keeps the prefix and works from a slice with spare capacity
		prefix := make([]byte, 3, 5)
		copy(prefix, "abc")
		if got := tbl.appendDecoded(prefix, all); string(got[:3]) != "abc" || !bytes.Equal(got[3:], want) {
			t.Errorf("%v: appending to a prefix corrupted the output", cm)
		}
	}
}

func TestCharacterTrimming(t *testing.T) {
	nbsp, _ := charmap.Windows1251.NewEncoder().Bytes([]byte("a "))
	tests := []struct {
		name, stored, want string
	}{
		{"trailing spaces", "ab      ", "ab"},
		{"leading spaces kept", "  ab    ", "  ab"},
		{"NBSP kept", string(nbsp) + "      ", "a "},
		{"NUL padding", "ab\x00\x00\x00\x00\x00\x00", "ab"},
		{"blank", "        ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readAllData(t, buildDBF(0x03, []testField{{"X", 'C', 8, 0}}, []byte(tt.stored)))
			if got[0]["X"] != tt.want {
				t.Errorf("X = %q, want %q", got[0]["X"], tt.want)
			}
		})
	}
}

func TestNumericNULPadding(t *testing.T) {
	got := readAllData(t, buildDBF(0x03, []testField{{"N", 'N', 4, 0}, {"D", 'D', 8, 0}},
		slices.Concat([]byte("\x00\x0042"), make([]byte, 8))))
	if got[0]["N"] != "42" || got[0]["D"] != "" {
		t.Errorf("Data = %q, want N=42 and empty D", got[0])
	}
}

func TestRowMatchesRead(t *testing.T) {
	tables := map[string][]byte{
		"dBase": dBaseRowTable(dBaseRec1, dBaseRec2),
		"VFP":   vfpRowTable(),
	}
	for name, data := range tables {
		t.Run(name, func(t *testing.T) {
			r, err := New(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("New() failed: %v", err)
			}
			for r.Next() {
				row, err := r.Row()
				if err != nil {
					t.Fatalf("Row() failed: %v", err)
				}
				record, err := r.Read()
				if err != nil {
					t.Fatalf("Read() failed: %v", err)
				}
				if row.Deleted() != record.Deleted {
					t.Errorf("Deleted() = %v, want %v", row.Deleted(), record.Deleted)
				}
				for i, f := range r.Fields() {
					if f.Flags&flagSystem != 0 {
						continue
					}
					got, err := row.String(i)
					if err != nil || got != record.Data[f.Name] {
						t.Errorf("String(%s) = %q, %v; want %q", f.Name, got, err, record.Data[f.Name])
					}
					if row.IsNull(i) != record.Null[f.Name] {
						t.Errorf("IsNull(%s) = %v, want %v", f.Name, row.IsNull(i), record.Null[f.Name])
					}
					appended, err := row.AppendString([]byte("x"), i)
					if err != nil || string(appended) != "x"+got {
						t.Errorf("AppendString(%s) = %q, %v", f.Name, appended, err)
					}
				}
			}
			if err := r.Err(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRowTypedDBase(t *testing.T) {
	data := dBaseRowTable(dBaseRec1, dBaseRec2, dBaseRec3)
	_, row := loadRow(t, data, 0)
	r := row.r
	qty, sum, dt, ok, note, name := r.FieldIndex("QTY"), r.FieldIndex("SUM"), r.FieldIndex("DT"), r.FieldIndex("OK"), r.FieldIndex("NOTE"), r.FieldIndex("NAME")

	if v, err := row.Int64(qty); v != 42 || err != nil {
		t.Errorf("Int64(QTY) = %d, %v", v, err)
	}
	if v, err := row.Int64(sum); err == nil {
		t.Errorf("Int64(SUM) of -12.50 = %d, want error", v)
	}
	if v, err := row.Float64(sum); v != -12.5 || err != nil {
		t.Errorf("Float64(SUM) = %v, %v", v, err)
	}
	if v, err := row.Float64(qty); v != 42 || err != nil {
		t.Errorf("Float64(QTY) = %v, %v", v, err)
	}
	if v, err := row.Time(dt); !v.Equal(time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)) || err != nil {
		t.Errorf("Time(DT) = %v, %v", v, err)
	}
	if v, err := row.Bool(ok); !v || err != nil {
		t.Errorf("Bool(OK) = %v, %v", v, err)
	}
	if v, err := row.Int64(note); v != 12 || err != nil {
		t.Errorf("Int64(NOTE) = %d, %v", v, err)
	}
	if v, err := row.String(name); v != "Петров" || err != nil {
		t.Errorf("String(NAME) = %q, %v", v, err)
	}
	if raw := row.Raw(qty); string(raw) != "    42" {
		t.Errorf("Raw(QTY) = %q", raw)
	}
	for _, check := range []func() error{
		func() error { _, err := row.Int64(name); return err },
		func() error { _, err := row.Float64(dt); return err },
		func() error { _, err := row.Bool(qty); return err },
		func() error { _, err := row.Time(ok); return err },
	} {
		if err := check(); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("conversion error = %v, want ErrUnsupportedType", err)
		}
	}

	// blank values are ErrNull, unwrapped
	_, row = loadRow(t, data, 1)
	for _, check := range []func() error{
		func() error { _, err := row.Int64(qty); return err },
		func() error { _, err := row.Float64(sum); return err },
		func() error { _, err := row.Time(dt); return err },
		func() error { _, err := row.Bool(ok); return err },
		func() error { _, err := row.Int64(note); return err },
	} {
		if err := check(); err != ErrNull { //nolint:errorlint // ErrNull is documented as unwrapped
			t.Errorf("blank value error = %v, want ErrNull", err)
		}
	}

	// malformed values
	_, row = loadRow(t, data, 2)
	if v, err := row.Int64(qty); v != 0 || err == nil {
		t.Errorf("Int64(QTY) of 1.25 = %d, %v; want error", v, err)
	}
	if v, err := row.Float64(sum); v != 1500 || err != nil {
		t.Errorf("Float64(SUM) of 1.5E3 = %v, %v", v, err)
	}
	if _, err := row.Time(dt); err == nil || !strings.Contains(err.Error(), "field DT") {
		t.Errorf("Time(DT) of 20230231 = %v, want invalid date error", err)
	}
	if _, err := row.Bool(ok); err == nil {
		t.Error("Bool(OK) of X: want error")
	}
}

func TestRowTypedVFP(t *testing.T) {
	_, row := loadRow(t, vfpRowTable(), 0)
	r := row.r
	qty, dbl, cur, ts, memo, name := r.FieldIndex("QTY"), r.FieldIndex("DBL"), r.FieldIndex("CUR"), r.FieldIndex("TS"), r.FieldIndex("MEMO"), r.FieldIndex("NAME")

	if v, err := row.Int64(qty); v != 42 || err != nil {
		t.Errorf("Int64(QTY) = %d, %v", v, err)
	}
	if v, err := row.Float64(qty); v != 42 || err != nil {
		t.Errorf("Float64(QTY) = %v, %v", v, err)
	}
	if v, err := row.Float64(dbl); v != -2.5 || err != nil {
		t.Errorf("Float64(DBL) = %v, %v", v, err)
	}
	if v, err := row.Float64(cur); v != 12.3456 || err != nil {
		t.Errorf("Float64(CUR) = %v, %v", v, err)
	}
	if _, err := row.Int64(cur); !errors.Is(err, ErrUnsupportedType) {
		t.Errorf("Int64(CUR) = %v, want ErrUnsupportedType", err)
	}
	want := time.Date(2024, 1, 15, 10, 30, 0, 250e6, time.UTC)
	if v, err := row.Time(ts); !v.Equal(want) || err != nil {
		t.Errorf("Time(TS) = %v, %v; want %v", v, err, want)
	}
	if v, err := row.Int64(memo); v != 7 || err != nil {
		t.Errorf("Int64(MEMO) = %d, %v", v, err)
	}
	if v, err := row.String(name); v != "Иван" || err != nil {
		t.Errorf("String(NAME) = %q, %v", v, err)
	}

	_, row = loadRow(t, vfpRowTable(), 1)
	if !row.IsNull(qty) || !row.IsNull(name) || row.IsNull(dbl) {
		t.Error("IsNull: want QTY and NAME null, DBL not")
	}
	for _, check := range []func() error{
		func() error { _, err := row.Int64(qty); return err },
		func() error { _, err := row.Time(ts); return err },
		func() error { _, err := row.Int64(memo); return err },
	} {
		if err := check(); err != ErrNull { //nolint:errorlint // ErrNull is documented as unwrapped
			t.Errorf("null value error = %v, want ErrNull", err)
		}
	}
	if v, err := row.String(name); v != "" || err != nil {
		t.Errorf("String(NAME) of null = %q, %v", v, err)
	}
}

func TestRowLifecycle(t *testing.T) {
	r, err := New(bytes.NewReader(dBaseRowTable("a       " + "     1" + "        " + "        " + "T" + "    ")))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if _, err := r.Row(); !errors.Is(err, ErrReadBeforeNext) {
		t.Errorf("Row() before Next() = %v, want ErrReadBeforeNext", err)
	}
	if !r.Next() {
		t.Fatal(r.Err())
	}
	if _, err := r.Read(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Row(); err != nil {
		t.Errorf("Row() after Read() = %v, want the record", err)
	}
	if r.Next() {
		t.Fatal("Next() past the last record")
	}
	if _, err := r.Row(); !errors.Is(err, ErrReadBeforeNext) {
		t.Errorf("Row() after Next() = false: %v, want ErrReadBeforeNext", err)
	}
	if r.FieldIndex("MISSING") != -1 {
		t.Error("FieldIndex(MISSING) != -1")
	}
}

func TestWithEncodingNil(t *testing.T) {
	r, err := New(bytes.NewReader(createMinimalDBF()), WithEncoding(nil), WithCP866())
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if r.text == nil {
		t.Error("WithCP866 should enable the table decoder")
	}
	r, err = New(bytes.NewReader(createMinimalDBF()), WithCP866(), WithDecoder(charmap.CodePage866.NewDecoder()))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if r.text != nil {
		t.Error("WithDecoder should disable the table decoder")
	}
}

func TestParseNumbers(t *testing.T) {
	ints := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"0", 0, true}, {"-17", -17, true}, {"+5", 5, true}, {"12.00", 12, true},
		{"123456789012345678", 123456789012345678, true},
		{"9223372036854775807", math.MaxInt64, true},
		{"9223372036854775808", 0, false},
		{"12.5", 0, false}, {"-", 0, false}, {"1x", 0, false}, {".0", 0, false},
	}
	for _, tt := range ints {
		got, err := parseInt([]byte(tt.in))
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("parseInt(%q) = %d, %v", tt.in, got, err)
		}
	}
	floats := []string{"0", "-0.5", "3.14", "123456789.12345", "0.1", "99999999999999.9", "1234567890.123456789", "1e10", ".5", "5."}
	for _, in := range floats {
		got, err := parseFloat([]byte(in))
		want, _ := strconv.ParseFloat(in, 64)
		if err != nil || got != want {
			t.Errorf("parseFloat(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-", "1.2.3", "abc", "*****"} {
		if _, err := parseFloat([]byte(in)); err == nil {
			t.Errorf("parseFloat(%q): want error", in)
		}
	}
}

func BenchmarkRowString(b *testing.B) {
	data := createLargeDBF(1000)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		r, _ := New(bytes.NewReader(data), WithCP866())
		var buf []byte
		for r.Next() {
			row, _ := r.Row()
			for i := range r.FieldsCount() {
				buf, _ = row.AppendString(buf[:0], i)
			}
		}
	}
}

func TestZeroLengthVarchar(t *testing.T) {
	// var-length bit set on a zero-length field: the length byte does not exist
	data := buildDBF(0x32, []testField{{"V", 'V', 0, 0}, {"_NullFlags", '0', 1, flagSystem}}, []byte{0x01})
	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if _, err := r.ReadAll(); !errors.Is(err, ErrFieldOutOfBounds) {
		t.Errorf("ReadAll() = %v, want ErrFieldOutOfBounds", err)
	}
}

func TestRowErrors(t *testing.T) {
	t.Run("VFP field lengths", func(t *testing.T) {
		fields := []testField{{"I", 'I', 3, 0}, {"B", 'B', 3, 0}, {"Y", 'Y', 3, 0}, {"T", 'T', 3, 0}, {"M", 'M', 3, 0}}
		_, row := loadRow(t, buildDBF(0x30, fields, bytes.Repeat([]byte{1}, 15)), 0)
		for _, check := range []func() error{
			func() error { _, err := row.Int64(0); return err },
			func() error { _, err := row.Float64(0); return err },
			func() error { _, err := row.Float64(1); return err },
			func() error { _, err := row.Float64(2); return err },
			func() error { _, err := row.Time(3); return err },
			func() error { _, err := row.Int64(4); return err },
			func() error { _, err := row.String(0); return err },
		} {
			if err := check(); err == nil || !strings.Contains(err.Error(), "length 3") {
				t.Errorf("error = %v, want field length error", err)
			}
		}
	})

	t.Run("malformed text values", func(t *testing.T) {
		fields := []testField{{"D1", 'D', 8, 0}, {"D2", 'D', 7, 0}, {"N", 'N', 4, 0}}
		_, row := loadRow(t, buildDBF(0x03, fields, []byte("2024AB012024011 abc")), 0)
		for i := range 2 {
			if _, err := row.Time(i); err == nil || !strings.Contains(err.Error(), "invalid date") {
				t.Errorf("Time(%d) = %v, want invalid date", i, err)
			}
		}
		if _, err := row.Float64(2); err == nil {
			t.Error("Float64 of abc: want error")
		}
	})

	t.Run("invalid var length", func(t *testing.T) {
		fields := []testField{{"V", 'V', 2, flagNullable}, {"_NullFlags", '0', 1, flagSystem}}
		_, row := loadRow(t, buildDBF(0x32, fields, []byte{'a', 9, 0x01}), 0)
		if _, err := row.Bool(0); !errors.Is(err, ErrFieldOutOfBounds) {
			t.Errorf("Bool() = %v, want ErrFieldOutOfBounds", err)
		}
		if _, err := row.String(0); !errors.Is(err, ErrFieldOutOfBounds) {
			t.Errorf("String() = %v, want ErrFieldOutOfBounds", err)
		}
		if row.IsNull(0) {
			t.Error("IsNull() = true for an invalid value")
		}
	})

	t.Run("unsupported type", func(t *testing.T) {
		_, row := loadRow(t, buildDBF(0x03, []testField{{"X", '@', 1, 0}}, []byte{1}), 0)
		if _, err := row.String(0); !errors.Is(err, ErrUnsupportedType) || !strings.Contains(err.Error(), "field X") {
			t.Errorf("String() = %v, want ErrUnsupportedType for field X", err)
		}
	})

	t.Run("Row after a read error", func(t *testing.T) {
		data := createMinimalDBF()
		r, err := New(bytes.NewReader(data[:len(data)-5]), WithCP866())
		if err != nil {
			t.Fatalf("New() failed: %v", err)
		}
		for r.Next() {
		}
		if _, err := r.Row(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("Row() = %v, want the read error", err)
		}
	})
}
