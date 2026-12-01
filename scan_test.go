package dbf

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type dBaseItem struct {
	Name    string `dbf:"NAME"`
	Qty     int
	Sum     float64
	Date    time.Time `dbf:"DT"`
	OK      bool
	Note    int64  `dbf:"NOTE"`
	Ignored string `dbf:"-"`
	Extra   string // no such field: left alone
	hidden  int    //nolint:unused // unexported fields are never scanned
}

type dBaseItemPtr struct {
	Name *string    `dbf:"NAME"`
	Qty  *int       `dbf:"QTY"`
	Sum  *float64   `dbf:"SUM"`
	Date *time.Time `dbf:"DT"`
	OK   *bool      `dbf:"OK"`
}

func TestRowScan(t *testing.T) {
	data := dBaseRowTable(dBaseRec1, dBaseRec2)

	_, row := loadRow(t, data, 0)
	got := dBaseItem{Ignored: "keep", Extra: "keep"}
	if err := row.Scan(&got); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	want := dBaseItem{
		Name: "Петров", Qty: 42, Sum: -12.5, Date: time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC),
		OK: true, Note: 12, Ignored: "keep", Extra: "keep",
	}
	if got != want {
		t.Errorf("Scan() = %+v\nwant %+v", got, want)
	}

	var ptr dBaseItemPtr
	if err := row.Scan(&ptr); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	if ptr.Name == nil || *ptr.Name != "Петров" || ptr.Qty == nil || *ptr.Qty != 42 || ptr.OK == nil || !*ptr.OK {
		t.Errorf("Scan() into pointers = %+v", ptr)
	}

	// blank values: zero values and nil pointers; a blank C field is ""
	_, row = loadRow(t, data, 1)
	got = dBaseItem{Name: "x", Qty: 1, Sum: 1, OK: true, Note: 1}
	if err := row.Scan(&got); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	if got != (dBaseItem{}) {
		t.Errorf("Scan() of blank record = %+v, want zero values", got)
	}
	if err := row.Scan(&ptr); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	if ptr.Name == nil || *ptr.Name != "" || ptr.Qty != nil || ptr.Sum != nil || ptr.Date != nil || ptr.OK != nil {
		t.Errorf("Scan() of blank record into pointers = %+v, want nil except Name", ptr)
	}
}

type vfpName string

type vfpItem struct {
	Qty  *int32 `dbf:"QTY"`
	Dbl  float32
	Cur  float64
	TS   time.Time
	Memo uint32
	Name *vfpName `dbf:"NAME"`
}

func TestRowScanVFP(t *testing.T) {
	_, row := loadRow(t, vfpRowTable(), 0)
	var got vfpItem
	if err := row.Scan(&got); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	if got.Qty == nil || *got.Qty != 42 || got.Dbl != -2.5 || got.Cur != 12.3456 || got.Memo != 7 ||
		got.Name == nil || *got.Name != "Иван" || !got.TS.Equal(time.Date(2024, 1, 15, 10, 30, 0, 250e6, time.UTC)) {
		t.Errorf("Scan() = %+v", got)
	}

	_, row = loadRow(t, vfpRowTable(), 1)
	if err := row.Scan(&got); err != nil {
		t.Fatalf("Scan() = %v", err)
	}
	if got.Qty != nil || got.Name != nil || !got.TS.IsZero() || got.Memo != 0 {
		t.Errorf("Scan() of nulls = %+v, want nil pointers and zero values", got)
	}
}

// upperCode records the text it was given, upper-cased.
type upperCode struct{ s string }

func (c *upperCode) UnmarshalText(b []byte) error {
	if bytes.ContainsRune(b, '!') {
		return errors.New("bad code")
	}
	c.s = strings.ToUpper(string(b))
	return nil
}

func TestRowScanTextUnmarshaler(t *testing.T) {
	data := buildDBF(0x03, []testField{{"CODE", 'C', 4, 0}}, []byte("ab  "), []byte("    "), []byte("x!  "))
	type item struct {
		Code    upperCode  `dbf:"CODE"`
		CodePtr *upperCode `dbf:"CODE"`
	}
	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var got []item
	var scanErr error
	for v, err := range Scan[item](r) {
		if err != nil {
			scanErr = err
			break
		}
		got = append(got, v)
	}
	if len(got) != 2 || got[0].Code.s != "AB" || got[0].CodePtr == nil || got[0].CodePtr.s != "AB" ||
		got[1].Code.s != "" || got[1].CodePtr != nil {
		t.Errorf("scanned %+v", got)
	}
	if scanErr == nil || !strings.Contains(scanErr.Error(), "bad code") || !strings.Contains(scanErr.Error(), "CODE into Code") {
		t.Errorf("error = %v, want UnmarshalText error naming the fields", scanErr)
	}
}

func TestRowScanErrors(t *testing.T) {
	_, row := loadRow(t, dBaseRowTable(dBaseRec1), 0)
	var n int
	targets := []any{nil, dBaseItem{}, (*dBaseItem)(nil), &n}
	for _, dst := range targets {
		if err := row.Scan(dst); !errors.Is(err, ErrScan) {
			t.Errorf("Scan(%T) = %v, want ErrScan", dst, err)
		}
	}

	var missing struct {
		X string `dbf:"MISSING"`
	}
	if err := row.Scan(&missing); !errors.Is(err, ErrScan) || !strings.Contains(err.Error(), "MISSING") {
		t.Errorf("Scan() with missing tagged field = %v, want ErrScan", err)
	}
	var unsupported struct {
		Name map[string]int `dbf:"NAME"`
	}
	if err := row.Scan(&unsupported); !errors.Is(err, ErrScan) {
		t.Errorf("Scan() into a map = %v, want ErrScan", err)
	}
	var wrongType struct {
		Name int `dbf:"NAME"`
	}
	if err := row.Scan(&wrongType); !errors.Is(err, ErrUnsupportedType) || !strings.Contains(err.Error(), "NAME into Name") {
		t.Errorf("Scan() of C into int = %v, want ErrUnsupportedType naming the fields", err)
	}
	var bytesAndUnits struct {
		Name []byte `dbf:"NAME"`
		Qty  uint8  `dbf:"QTY"`
	}
	if err := row.Scan(&bytesAndUnits); err != nil || string(bytesAndUnits.Name) != "Петров" || bytesAndUnits.Qty != 42 {
		t.Errorf("Scan() = %+v, %v", bytesAndUnits, err)
	}

	overflow := buildDBF(0x03, []testField{{"N", 'N', 4, 0}}, []byte(" 300"), []byte("  -1"), []byte("1E40"))
	_, row = loadRow(t, overflow, 0)
	var small struct{ N int8 }
	if err := row.Scan(&small); err == nil || !strings.Contains(err.Error(), "overflows int8") {
		t.Errorf("Scan() of 300 into int8 = %v, want overflow", err)
	}
	_, row = loadRow(t, overflow, 1)
	var unsigned struct{ N uint }
	if err := row.Scan(&unsigned); err == nil || !strings.Contains(err.Error(), "overflows uint") {
		t.Errorf("Scan() of -1 into uint = %v, want overflow", err)
	}
	_, row = loadRow(t, overflow, 2)
	var single struct{ N float32 }
	if err := row.Scan(&single); err == nil || !strings.Contains(err.Error(), "overflows float32") {
		t.Errorf("Scan() of 1E40 into float32 = %v, want overflow", err)
	}
}

func TestScanPlanCache(t *testing.T) {
	r, row := loadRow(t, dBaseRowTable(dBaseRec1), 0)
	var v dBaseItem
	if err := row.Scan(&v); err != nil {
		t.Fatal(err)
	}
	part, err := r.Range(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := part.plans.Load(reflect.TypeFor[dBaseItem]()); !ok {
		t.Error("Range readers should share the scan plan cache")
	}
}

func TestIterators(t *testing.T) {
	data := numberedDBF(10)

	r, err := New(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.Next() // already loaded records are not iterated
	var ids []int64
	for row := range r.Rows() {
		id, _ := row.Int64(0)
		ids = append(ids, id)
		if id == 6 {
			break
		}
	}
	if !slices.Equal(ids, seq(1, 7)) {
		t.Errorf("Rows() visited %v", ids)
	}
	for row := range r.Rows() { // continues after the break
		id, _ := row.Int64(0)
		ids = append(ids, id)
	}
	if !slices.Equal(ids, seq(1, 10)) || r.Err() != nil {
		t.Errorf("Rows() visited %v, Err() = %v", ids, r.Err())
	}

	r, _ = New(bytes.NewReader(data))
	count := 0
	for rec, err := range r.Records() {
		if err != nil || rec.Data["NAME"] == "" {
			t.Fatalf("Records() yielded %v, %v", rec, err)
		}
		count++
	}
	if count != 10 {
		t.Errorf("Records() yielded %d records", count)
	}

	type item struct {
		ID   int
		Name string
	}
	r, _ = New(bytes.NewReader(data))
	var items []item
	for v, err := range Scan[item](r) {
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, v)
		if len(items) == 3 {
			break
		}
	}
	if len(items) != 3 || items[2] != (item{2, "Имя2"}) {
		t.Errorf("Scan() yielded %+v", items)
	}
}

func TestIteratorErrors(t *testing.T) {
	data := numberedDBF(10)
	truncated := data[:len(data)-30]

	r, _ := New(bytes.NewReader(truncated))
	n := 0
	for range r.Rows() {
		n++
	}
	if n != 8 || !errors.Is(r.Err(), io.ErrUnexpectedEOF) {
		t.Errorf("Rows() visited %d, Err() = %v; want 8 and unexpected EOF", n, r.Err())
	}

	for name, iterate := range map[string]func(*Reader) func(func(any, error) bool){
		"Records": func(r *Reader) func(func(any, error) bool) {
			return func(yield func(any, error) bool) {
				for v, err := range r.Records() {
					if !yield(v, err) {
						return
					}
				}
			}
		},
		"Scan": func(r *Reader) func(func(any, error) bool) {
			return func(yield func(any, error) bool) {
				for v, err := range Scan[struct{ ID int }](r) {
					if !yield(v, err) {
						return
					}
				}
			}
		},
	} {
		r, _ := New(bytes.NewReader(truncated))
		good, errs := 0, 0
		for _, err := range iterate(r) {
			if err != nil {
				errs++
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("%s: error %v, want unexpected EOF", name, err)
				}
				continue
			}
			good++
		}
		if good != 8 || errs != 1 {
			t.Errorf("%s yielded %d values and %d errors, want 8 and 1", name, good, errs)
		}
	}

	// a decode error stops Records after yielding it
	r, _ = New(bytes.NewReader(buildDBF(0x03, []testField{{"X", '@', 1, 0}}, []byte{1}, []byte{2})))
	errs := 0
	for rec, err := range r.Records() {
		if rec != nil || !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("Records() yielded %v, %v", rec, err)
		}
		errs++
	}
	if errs != 1 {
		t.Errorf("Records() yielded %d errors, want 1", errs)
	}

	// a scan error stops Scan after yielding it
	r, _ = New(bytes.NewReader(data))
	errs = 0
	for _, err := range Scan[struct {
		Name int `dbf:"NAME"`
	}](r) {
		if !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("Scan() yielded %v", err)
		}
		errs++
	}
	if errs != 1 {
		t.Errorf("Scan() yielded %d errors, want 1", errs)
	}
}

func TestSkipDeleted(t *testing.T) {
	data := numberedDBF(20)
	recordSize := 1 + 8 + 12
	start := len(data) - 20*recordSize
	for i := 0; i < 20; i += 3 { // delete 0, 3, ..., 18
		data[start+i*recordSize] = '*'
	}
	var live []int64
	for i := range int64(20) {
		if i%3 != 0 {
			live = append(live, i)
		}
	}

	r, _ := New(bytes.NewReader(data), WithSkipDeleted(), WithBufferSize(4*recordSize))
	if got := collectIDs(t, r); !slices.Equal(got, live) {
		t.Errorf("Next() with WithSkipDeleted read %v", got)
	}

	r, _ = New(bytes.NewReader(data), WithSkipDeleted())
	records, err := r.ReadAll()
	if err != nil || len(records) != len(live) {
		t.Errorf("ReadAll() returned %d records, %v; want %d", len(records), err, len(live))
	}

	r, _ = New(bytes.NewReader(data), WithSkipDeleted(), WithStrict())
	var mu sync.Mutex
	var got []int64
	err = r.ReadParallel(3, func(_ int, row Row) error {
		if row.Deleted() {
			t.Error("ReadParallel passed a deleted record")
		}
		id, err := row.Int64(0)
		mu.Lock()
		got = append(got, id)
		mu.Unlock()
		return err
	})
	slices.Sort(got)
	if err != nil || !slices.Equal(got, live) {
		t.Errorf("ReadParallel with WithSkipDeleted visited %v, %v", got, err)
	}

	// a table where every record is deleted
	for i := range 20 {
		data[start+i*recordSize] = '*'
	}
	r, _ = New(bytes.NewReader(data), WithSkipDeleted())
	if r.Next() || r.Err() != nil {
		t.Errorf("Next() on an all-deleted table = true or %v", r.Err())
	}
}

func TestScanParallel(t *testing.T) {
	type item struct {
		ID   int64
		Name string
	}
	r, _ := New(bytes.NewReader(numberedDBF(2000)))
	sums := make([]int64, 4)
	err := r.ReadParallel(4, func(w int, row Row) error {
		var v item
		if err := row.Scan(&v); err != nil {
			return err
		}
		sums[w] += v.ID
		return nil
	})
	var total int64
	for _, s := range sums {
		total += s
	}
	if err != nil || total != 1999*2000/2 {
		t.Errorf("ReadParallel with Scan: total %d, %v", total, err)
	}
}

func BenchmarkRowScan(b *testing.B) {
	type item struct {
		Name   string
		Age    int
		Active bool
	}
	data := createLargeDBF(1000)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		r, _ := New(bytes.NewReader(data), WithCP866())
		for v, err := range Scan[item](r) {
			if err != nil || v.Age != 25 {
				b.Fatal(v, err)
			}
		}
	}
}

func TestRowScanDecodeErrors(t *testing.T) {
	// BAD is a VFP integer of the wrong length: every text conversion fails
	fields := []testField{{"BAD", 'I', 3, 0}, {"V", 'V', 2, flagNullable}, {"_NullFlags", '0', 1, flagSystem}}
	_, row := loadRow(t, buildDBF(0x30, fields, []byte{1, 2, 3, 'a', 'b', 0x02}), 0)

	var asString struct {
		Bad string `dbf:"BAD"`
	}
	var asBytes struct {
		Bad []byte `dbf:"BAD"`
	}
	var asText struct {
		Bad upperCode `dbf:"BAD"`
	}
	for _, dst := range []any{&asString, &asBytes, &asText} {
		if err := row.Scan(dst); err == nil || !strings.Contains(err.Error(), "BAD into Bad") {
			t.Errorf("Scan(%T) = %v, want field length error", dst, err)
		}
	}

	// a null V field: nil bytes
	asNull := struct {
		V []byte
	}{V: []byte("x")}
	if err := row.Scan(&asNull); err != nil || asNull.V != nil {
		t.Errorf("Scan() of null into []byte = %q, %v; want nil", asNull.V, err)
	}

	var pointerToUnsupported struct {
		V *chan int
	}
	if err := row.Scan(&pointerToUnsupported); !errors.Is(err, ErrScan) {
		t.Errorf("Scan() into *chan = %v, want ErrScan", err)
	}
}
