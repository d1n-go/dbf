package dbf

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"sync/atomic"
	"testing"
)

// noPanic runs f and fails the test if it panics.
func noPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("%s panicked: %v", name, p)
		}
	}()
	f()
}

func TestRowMisuse(t *testing.T) {
	var zero Row
	noPanic(t, "zero Row", func() {
		if zero.Deleted() || zero.Raw(0) != nil || zero.IsNull(0) {
			t.Error("zero Row reports data")
		}
		for name, err := range map[string]error{
			"String":     second(zero.String(0)),
			"Append":     second(zero.AppendString(nil, 0)),
			"Int64":      second(zero.Int64(0)),
			"Float64":    second(zero.Float64(0)),
			"Bool":       second(zero.Bool(0)),
			"Time":       second(zero.Time(0)),
			"Memo":       second(zero.Memo(0)),
			"MemoString": second(zero.MemoString(0)),
			"Scan":       zero.Scan(&struct{ A int }{}),
		} {
			if !errors.Is(err, ErrReadBeforeNext) {
				t.Errorf("zero Row %s = %v, want ErrReadBeforeNext", name, err)
			}
		}
	})

	_, row := loadRow(t, vfpRowTable(), 0)
	for _, i := range []int{-1, 7, math.MaxInt, math.MinInt} {
		noPanic(t, "bad index", func() {
			if row.Raw(i) != nil || row.IsNull(i) {
				t.Errorf("Raw/IsNull(%d) report data", i)
			}
			for name, err := range map[string]error{
				"String":     second(row.String(i)),
				"Append":     second(row.AppendString(nil, i)),
				"Int64":      second(row.Int64(i)),
				"Float64":    second(row.Float64(i)),
				"Bool":       second(row.Bool(i)),
				"Time":       second(row.Time(i)),
				"Memo":       second(row.Memo(i)),
				"MemoString": second(row.MemoString(i)),
			} {
				if !errors.Is(err, ErrFieldIndex) {
					t.Errorf("%s(%d) = %v, want ErrFieldIndex", name, i, err)
				}
			}
		})
	}
}

func second[T any](_ T, err error) error { return err }

func TestZeroReader(t *testing.T) {
	var r Reader
	noPanic(t, "zero Reader", func() {
		if r.Next() {
			t.Error("Next() = true")
		}
		if _, err := r.Read(); !errors.Is(err, ErrReadBeforeNext) {
			t.Errorf("Read() = %v", err)
		}
		if _, err := r.Row(); !errors.Is(err, ErrReadBeforeNext) {
			t.Errorf("Row() = %v", err)
		}
		if records, err := r.ReadAll(); len(records) != 0 || err != nil {
			t.Errorf("ReadAll() = %v, %v", records, err)
		}
		for range r.Rows() {
			t.Error("Rows() yielded a row")
		}
		if err := r.ReadParallel(2, func(int, Row) error { return nil }); !errors.Is(err, ErrNoRandomAccess) {
			t.Errorf("ReadParallel() = %v", err)
		}
		_, _ = r.Fields(), r.String()
		if r.FieldIndex("X") != -1 || r.Close() != nil {
			t.Error("FieldIndex or Close")
		}
	})
}

func TestConstructorMisuse(t *testing.T) {
	noPanic(t, "New(nil)", func() {
		if _, err := New(nil); err == nil {
			t.Error("New(nil) = nil error")
		}
	})
	noPanic(t, "nil Option", func() {
		if _, err := New(bytes.NewReader(vfpRowTable()), nil, WithStrict()); err != nil {
			t.Errorf("New() with nil options = %v", err)
		}
	})
	noPanic(t, "huge Split and Range", func() {
		r, _ := New(bytes.NewReader(vfpRowTable()))
		if parts, err := r.Split(math.MaxInt); err != nil || len(parts) != 2 {
			t.Errorf("Split(MaxInt) = %d parts, %v", len(parts), err)
		}
		if _, err := r.Range(0, math.MaxInt64); !errors.Is(err, ErrRecordOutOfRange) {
			t.Errorf("Range(0, MaxInt64) = %v", err)
		}
		if err := r.SeekRecord(math.MinInt64); !errors.Is(err, ErrRecordOutOfRange) {
			t.Errorf("SeekRecord(MinInt64) = %v", err)
		}
	})
}

func TestHugeBufferSize(t *testing.T) {
	// 2^32 records per chunk used to truncate to zero in a uint32 conversion;
	// that size only exists where int has 64 bits
	sizes := []int{math.MaxInt}
	if truncating := int64(1<<32) * 40; truncating <= math.MaxInt {
		sizes = append(sizes, int(truncating))
	}
	for _, size := range sizes {
		noPanic(t, "WithBufferSize", func() {
			r, err := New(bytes.NewReader(vfpRowTable()), WithBufferSize(size))
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for r.Next() {
				n++
			}
			if n != 2 || r.Err() != nil {
				t.Errorf("WithBufferSize(%d): read %d records, %v", size, n, r.Err())
			}
		})
	}
}

func TestReadParallelPanic(t *testing.T) {
	r, _ := New(bytes.NewReader(numberedDBF(10000)))
	var calls atomic.Int64
	defer func() {
		if p := recover(); p != "boom" {
			t.Errorf("recovered %v, want the panic from fn", p)
		}
		if calls.Load() == 10000 {
			t.Error("other workers kept going after the panic")
		}
	}()
	_ = r.ReadParallel(4, func(_ int, row Row) error {
		calls.Add(1)
		if id, _ := row.Int64(0); id == 100 {
			panic("boom")
		}
		return nil
	})
	t.Error("ReadParallel returned instead of panicking")
}

func TestMemoShortRead(t *testing.T) {
	// the size given to WithMemo is larger than the data, so ReadAt returns
	// fewer bytes than asked: that must be an error, not stale buffer bytes
	memo, blocks := fptFile(64, []byte("SECRET-previous-value"), []byte("new"))
	bad := append([]byte{}, memo...)
	off := blocks[1] * 64
	bad[off+7] = 30 // the second value claims 30 bytes
	bad = bad[:off+8+3]
	r, err := New(bytes.NewReader(memoTable(0x30, blocks)), WithMemo(bytes.NewReader(bad), int64(len(bad))+100))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if v, err := row.MemoString(0); err != nil || v != "SECRET-previous-value" {
		t.Fatalf("first memo = %q, %v", v, err)
	}
	r.Next()
	row, _ = r.Row()
	v, err := row.MemoString(0)
	if !errors.Is(err, ErrInvalidMemo) || !errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(v, "SECRET") {
		t.Errorf("truncated memo = %q, %v; want ErrInvalidMemo and no stale bytes", v, err)
	}

	// dBase III text that ends with the data: only the bytes read are returned
	dbt := concat(make([]byte, 512), []byte("abc"))
	r, err = New(bytes.NewReader(memoTable(0x83, []int64{1})), WithMemo(bytes.NewReader(dbt), int64(len(dbt))+1000))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ = r.Row()
	if got, err := row.Memo(0); err != nil || string(got) != "abc" {
		t.Errorf("dBase III memo past the data = %q, %v; want abc", got, err)
	}
}

// shortReaderAt violates the io.ReaderAt contract: short reads with a nil error.
type shortReaderAt struct{ data []byte }

func (s shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(s.data)) {
		return 0, nil
	}
	return copy(p, s.data[off:]), nil
}

func TestMemoLengthLimits(t *testing.T) {
	memo, blocks := fptFile(64, []byte("0123456789"))

	// a short read without an error is still a truncated value
	r, err := New(bytes.NewReader(memoTable(0x30, blocks)), WithMemo(shortReaderAt{memo[:len(memo)-60]}, int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if _, err := row.Memo(0); !errors.Is(err, ErrInvalidMemo) {
		t.Errorf("Memo() from a short ReaderAt = %v, want ErrInvalidMemo", err)
	}

	// lengths beyond what int can hold are rejected before allocating
	defer func(old int64) { maxMemoLength = old }(maxMemoLength)
	maxMemoLength = 5
	r, _ = New(bytes.NewReader(memoTable(0x30, blocks)), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	r.Next()
	row, _ = r.Row()
	if _, err := row.Memo(0); !errors.Is(err, ErrInvalidMemo) || !strings.Contains(err.Error(), "too large") {
		t.Errorf("Memo() over the limit = %v, want ErrInvalidMemo", err)
	}
}
