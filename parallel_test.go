package dbf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/text/encoding/charmap"
)

// numberedDBF builds a dBase table whose records hold their own index in a
// CP1251 text field, so any slice of the table can be checked.
func numberedDBF(n int) []byte {
	fields := []testField{{"ID", 'N', 8, 0}, {"NAME", 'C', 12, 0}}
	records := make([][]byte, n)
	for i := range n {
		name, _ := charmap.Windows1251.NewEncoder().String(fmt.Sprintf("Имя%-9d", i))
		records[i] = []byte(fmt.Sprintf("%8d%s", i, name))
	}
	return buildDBF(0x03, fields, records...)
}

// collectIDs reads the remaining records and returns their ID values.
func collectIDs(t *testing.T, r *Reader) []int64 {
	t.Helper()
	var ids []int64
	for r.Next() {
		row, err := r.Row()
		if err != nil {
			t.Fatalf("Row() failed: %v", err)
		}
		id, err := row.Int64(0)
		if err != nil {
			t.Fatalf("Int64() failed: %v", err)
		}
		name, err := row.String(1)
		if want := fmt.Sprintf("Имя%d", id); err != nil || name != want {
			t.Fatalf("record %d NAME = %q, %v; want %q", id, name, err, want)
		}
		ids = append(ids, id)
	}
	if err := r.Err(); err != nil {
		t.Fatalf("Err() = %v", err)
	}
	return ids
}

func seq(lo, hi int) []int64 {
	s := make([]int64, 0, hi-lo)
	for i := lo; i < hi; i++ {
		s = append(s, int64(i))
	}
	return s
}

func TestChunkedReading(t *testing.T) {
	data := numberedDBF(1000)
	recordSize := 1 + 8 + 12
	for _, size := range []int{1, recordSize, recordSize + 1, 7 * recordSize, 1 << 20} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			r, err := New(bytes.NewReader(data), WithBufferSize(size))
			if err != nil {
				t.Fatalf("New() failed: %v", err)
			}
			if got := collectIDs(t, r); !slices.Equal(got, seq(0, 1000)) {
				t.Errorf("read %d records, want 0..999 in order", len(got))
			}
		})
	}
}

func TestChunkedTruncation(t *testing.T) {
	data := numberedDBF(100)
	recordSize := 1 + 8 + 12
	// cut inside record 60: records 0..59 are read, then the error names record 60
	cut := data[:len(data)-40*recordSize+5]
	r, err := New(bytes.NewReader(cut), WithBufferSize(32*recordSize))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	count := 0
	for r.Next() {
		count++
	}
	if count != 60 {
		t.Errorf("read %d records, want 60", count)
	}
	if err := r.Err(); !errors.Is(err, io.ErrUnexpectedEOF) || !bytes.Contains([]byte(err.Error()), []byte("record 60")) {
		t.Errorf("Err() = %v, want unexpected EOF at record 60", err)
	}
}

func TestSeekRecord(t *testing.T) {
	r, err := New(bytes.NewReader(numberedDBF(50)), WithBufferSize(64))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	for _, i := range []int64{42, 0, 49, 7} {
		if err := r.SeekRecord(i); err != nil {
			t.Fatalf("SeekRecord(%d) = %v", i, err)
		}
		if !r.Next() {
			t.Fatalf("Next() after SeekRecord(%d) = false: %v", i, r.Err())
		}
		row, _ := r.Row()
		if id, _ := row.Int64(0); id != i {
			t.Errorf("SeekRecord(%d) loaded record %d", i, id)
		}
	}
	if err := r.SeekRecord(45); err != nil {
		t.Fatal(err)
	}
	if got := collectIDs(t, r); !slices.Equal(got, seq(45, 50)) {
		t.Errorf("after SeekRecord(45) read %v", got)
	}
	if err := r.SeekRecord(50); err != nil || r.Next() {
		t.Errorf("SeekRecord(50) = %v, then Next() should be false", err)
	}
	for _, i := range []int64{-1, 51} {
		if err := r.SeekRecord(i); !errors.Is(err, ErrRecordOutOfRange) {
			t.Errorf("SeekRecord(%d) = %v, want ErrRecordOutOfRange", i, err)
		}
	}
}

func TestSeekRecordClearsError(t *testing.T) {
	data := buildDBF(0x03, []testField{{"X", '@', 1, 0}}, []byte{1}, []byte{2})
	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	r.Next()
	if _, err := r.Read(); !errors.Is(err, ErrUnsupportedType) {
		t.Fatalf("Read() = %v, want ErrUnsupportedType", err)
	}
	if err := r.SeekRecord(1); err != nil {
		t.Fatal(err)
	}
	if !r.Next() || r.Err() != nil {
		t.Errorf("Next() after SeekRecord = false, %v; want the next record", r.Err())
	}
}

func TestSeekRecordWithOffset(t *testing.T) {
	// the table starts after a prefix in the input
	prefix := []byte("garbage!")
	br := bytes.NewReader(append(prefix, numberedDBF(10)...))
	if _, err := br.Seek(int64(len(prefix)), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	r, err := New(br)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if err := r.SeekRecord(8); err != nil {
		t.Fatal(err)
	}
	if got := collectIDs(t, r); !slices.Equal(got, seq(8, 10)) {
		t.Errorf("read %v, want [8 9]", got)
	}
}

func TestNoRandomAccess(t *testing.T) {
	r, err := New(struct{ io.Reader }{bytes.NewReader(numberedDBF(3))})
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if err := r.SeekRecord(1); !errors.Is(err, ErrNoRandomAccess) {
		t.Errorf("SeekRecord() = %v, want ErrNoRandomAccess", err)
	}
	if _, err := r.Range(0, 1); !errors.Is(err, ErrNoRandomAccess) {
		t.Errorf("Range() = %v, want ErrNoRandomAccess", err)
	}
	if _, err := r.Split(2); !errors.Is(err, ErrNoRandomAccess) {
		t.Errorf("Split() = %v, want ErrNoRandomAccess", err)
	}
	if err := r.ReadParallel(2, func(int, Row) error { return nil }); !errors.Is(err, ErrNoRandomAccess) {
		t.Errorf("ReadParallel() = %v, want ErrNoRandomAccess", err)
	}
	// sequential reading still works
	if got := collectIDs(t, r); !slices.Equal(got, seq(0, 3)) {
		t.Errorf("read %v", got)
	}
}

func TestRange(t *testing.T) {
	r, err := New(bytes.NewReader(numberedDBF(20)))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	p, err := r.Range(5, 9)
	if err != nil {
		t.Fatal(err)
	}
	if got := collectIDs(t, p); !slices.Equal(got, seq(5, 9)) {
		t.Errorf("Range(5, 9) read %v", got)
	}
	// the parent is not moved
	if got := collectIDs(t, r); !slices.Equal(got, seq(0, 20)) {
		t.Errorf("parent read %d records, want all", len(got))
	}
	// SeekRecord within a range is bounded by its end
	if err := p.SeekRecord(9); err != nil || p.Next() {
		t.Errorf("SeekRecord(9) on Range(5, 9) = %v, then Next() should be false", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("Close() on a range = %v", err)
	}
	for _, bad := range [][2]int64{{-1, 3}, {4, 3}, {0, 21}} {
		if _, err := r.Range(bad[0], bad[1]); !errors.Is(err, ErrRecordOutOfRange) {
			t.Errorf("Range(%d, %d) = %v, want ErrRecordOutOfRange", bad[0], bad[1], err)
		}
	}
}

func TestSplit(t *testing.T) {
	tests := []struct {
		records, skip, n, parts int
	}{
		{100, 0, 4, 4},
		{100, 0, 7, 7},
		{100, 30, 3, 3},
		{3, 0, 8, 3},
		{0, 0, 4, 1},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%d-%d-%d", tt.records, tt.skip, tt.n), func(t *testing.T) {
			r, err := New(bytes.NewReader(numberedDBF(tt.records)))
			if err != nil {
				t.Fatalf("New() failed: %v", err)
			}
			for range tt.skip {
				r.Next()
			}
			parts, err := r.Split(tt.n)
			if err != nil {
				t.Fatal(err)
			}
			if len(parts) != tt.parts {
				t.Errorf("Split(%d) returned %d parts, want %d", tt.n, len(parts), tt.parts)
			}
			var all []int64
			for _, p := range parts {
				all = append(all, collectIDs(t, p)...)
			}
			if !slices.Equal(all, seq(tt.skip, tt.records)) {
				t.Errorf("parts read %v, want %d..%d", all, tt.skip, tt.records-1)
			}
		})
	}
}

func TestReadParallel(t *testing.T) {
	const n = 5000
	data := numberedDBF(n)
	for _, opts := range [][]Option{
		{WithBufferSize(1000)},
		// the generic decoder is shared and must be serialized
		{WithDecoder(charmap.Windows1251.NewDecoder())},
	} {
		r, err := New(bytes.NewReader(data), opts...)
		if err != nil {
			t.Fatalf("New() failed: %v", err)
		}
		r.Next() // record 0 is consumed and must not be passed to fn

		const workers = 4
		perWorker := make([][]int64, workers)
		err = r.ReadParallel(workers, func(w int, row Row) error {
			id, err := row.Int64(0)
			if err != nil {
				return err
			}
			name, err := row.String(1)
			if err != nil {
				return err
			}
			if want := fmt.Sprintf("Имя%d", id); name != want {
				return fmt.Errorf("record %d NAME = %q, want %q", id, name, want)
			}
			perWorker[w] = append(perWorker[w], id)
			return nil
		})
		if err != nil {
			t.Fatalf("ReadParallel() = %v", err)
		}
		var all []int64
		for _, ids := range perWorker {
			if !slices.IsSorted(ids) {
				t.Error("records within a worker are out of order")
			}
			all = append(all, ids...)
		}
		slices.Sort(all)
		if !slices.Equal(all, seq(1, n)) {
			t.Errorf("ReadParallel visited %d records, want 1..%d once each", len(all), n-1)
		}
		if r.Next() {
			t.Error("Next() after ReadParallel should be false")
		}
	}
}

func TestReadParallelErrors(t *testing.T) {
	data := numberedDBF(1000)
	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	errStop := errors.New("stop")
	var mu sync.Mutex
	calls := 0
	err = r.ReadParallel(0, func(_ int, row Row) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if id, _ := row.Int64(0); id == 10 {
			return errStop
		}
		return nil
	})
	if !errors.Is(err, errStop) {
		t.Errorf("ReadParallel() = %v, want errStop", err)
	}
	if calls == 1000 {
		t.Error("ReadParallel kept going after an error")
	}

	// a truncated input fails the worker that reaches the cut
	r, err = New(bytes.NewReader(data[:len(data)-100]))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if err := r.ReadParallel(3, func(int, Row) error { return nil }); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("ReadParallel() on truncated input = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestRangeOnFile(t *testing.T) {
	path := writeTempDBF(t, numberedDBF(300))
	r, err := NewFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	var mu sync.Mutex
	var all []int64
	err = r.ReadParallel(3, func(_ int, row Row) error {
		id, err := row.Int64(0)
		mu.Lock()
		all = append(all, id)
		mu.Unlock()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(all)
	if !slices.Equal(all, seq(0, 300)) {
		t.Errorf("visited %d records, want 300", len(all))
	}
}

func BenchmarkReadParallel(b *testing.B) {
	data := createLargeDBF(100_000)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		r, _ := New(bytes.NewReader(data), WithCP866())
		bufs := make([][]byte, 8)
		err := r.ReadParallel(8, func(w int, row Row) error {
			for i := range 3 {
				var err error
				if bufs[w], err = row.AppendString(bufs[w][:0], i); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestChunkedTruncationAtChunkBoundary(t *testing.T) {
	data := numberedDBF(100)
	recordSize := 1 + 8 + 12
	// 60 complete records and chunks of 10: the seventh chunk read gets no bytes at all
	r, err := New(bytes.NewReader(data[:len(data)-40*recordSize]), WithBufferSize(10*recordSize))
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	count := 0
	for r.Next() {
		count++
	}
	if err := r.Err(); count != 60 || !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "record 60") {
		t.Errorf("read %d records, Err() = %v; want 60 and unexpected EOF at record 60", count, err)
	}
}
