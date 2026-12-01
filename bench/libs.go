package main

import (
	"errors"
	"runtime"
	"slices"
	"sync/atomic"

	lb "github.com/LindsayBradford/go-dbf/godbf"
	fox "github.com/SebastiaanKlippert/go-foxpro-dbf"
	"github.com/d1n-go/dbf"
	"github.com/valentin-kaiser/go-dbase/dbase"
	"golang.org/x/text/encoding/charmap"
)

// Each adapter reads every record and decodes every field the way the
// library is normally used. The test table is CP866.

func runD1N(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	n := 0
	var first any
	for r.Next() {
		rec, err := r.Read()
		if err != nil {
			return n, nil, err
		}
		if n == 0 {
			first = rec.Data
		}
		sink += len(rec.Data)
		n++
	}
	return n, first, r.Err()
}

func runD1NAll(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	recs, err := r.ReadAll()
	if err != nil || len(recs) == 0 {
		return len(recs), nil, err
	}
	return len(recs), recs[0].Data, nil
}

// runD1NRowString decodes every field into its own string, without a map.
func runD1NRowString(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	n := 0
	var first any
	values := make([]string, r.FieldsCount())
	for r.Next() {
		row, err := r.Row()
		if err != nil {
			return n, nil, err
		}
		for i := range values {
			if values[i], err = row.String(i); err != nil {
				return n, nil, err
			}
		}
		if n == 0 {
			first = slices.Clone(values)
		}
		sink += len(values)
		n++
	}
	return n, first, r.Err()
}

// runD1NRowAppend decodes every field into one reused buffer, as a CSV writer would.
func runD1NRowAppend(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	n := 0
	var first any
	var buf []byte
	for r.Next() {
		row, err := r.Row()
		if err != nil {
			return n, nil, err
		}
		buf = buf[:0]
		for i := range r.FieldsCount() {
			if buf, err = row.AppendString(buf, i); err != nil {
				return n, nil, err
			}
			buf = append(buf, '|')
		}
		if n == 0 {
			first = string(buf)
		}
		sink += len(buf)
		n++
	}
	return n, first, r.Err()
}

// runD1NRowTyped converts every field to a Go type, like go-foxpro-dbf and go-dbase.
func runD1NRowTyped(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	fields := r.Fields()
	n := 0
	var first any
	values := make([]any, len(fields))
	for r.Next() {
		row, err := r.Row()
		if err != nil {
			return n, nil, err
		}
		if err := typedValues(row, fields, values); err != nil {
			return n, nil, err
		}
		if n == 0 {
			first = slices.Clone(values)
		}
		sink += len(values)
		n++
	}
	return n, first, r.Err()
}

// runD1NParallel decodes every field with ReadParallel on GOMAXPROCS workers,
// each appending into its own buffer.
func runD1NParallel(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	workers := runtime.GOMAXPROCS(0)
	bufs := make([][]byte, workers)
	counts := make([]int, workers)
	var first atomic.Value
	err = r.ReadParallel(workers, func(w int, row dbf.Row) error {
		buf := bufs[w][:0]
		for i := range r.FieldsCount() {
			var err error
			if buf, err = row.AppendString(buf, i); err != nil {
				return err
			}
			buf = append(buf, '|')
		}
		if w == 0 && counts[0] == 0 {
			first.Store(string(buf))
		}
		bufs[w] = buf
		counts[w]++
		return nil
	})
	n := 0
	for _, c := range counts {
		n += c
	}
	return n, first.Load(), err
}

// runD1NParallelTyped converts every field to a Go type on GOMAXPROCS workers.
func runD1NParallelTyped(path string) (int, any, error) {
	r, err := dbf.NewFromFile(path)
	if err != nil {
		return 0, nil, err
	}
	defer r.Close()
	fields := r.Fields()
	workers := runtime.GOMAXPROCS(0)
	values := make([][]any, workers)
	for w := range values {
		values[w] = make([]any, len(fields))
	}
	counts := make([]int, workers)
	var first atomic.Value
	err = r.ReadParallel(workers, func(w int, row dbf.Row) error {
		if err := typedValues(row, fields, values[w]); err != nil {
			return err
		}
		if w == 0 && counts[0] == 0 {
			first.Store(slices.Clone(values[w]))
		}
		counts[w]++
		return nil
	})
	n := 0
	for _, c := range counts {
		n += c
	}
	return n, first.Load(), err
}

// typedValues converts every field of row to a Go value, boxed into values.
func typedValues(row dbf.Row, fields []dbf.Field, values []any) error {
	for i, f := range fields {
		var v any
		var err error
		switch f.Type {
		case 'N', 'F':
			v, err = row.Float64(i)
		case 'D':
			v, err = row.Time(i)
		case 'L':
			v, err = row.Bool(i)
		default:
			v, err = row.String(i)
		}
		if err != nil && !errors.Is(err, dbf.ErrNull) {
			return err
		}
		values[i] = v
	}
	return nil
}

// cp866 adapts x/text to go-foxpro-dbf, which ships no CP866 decoder.
type cp866 struct{}

func (cp866) Decode(in []byte) ([]byte, error) { return charmap.CodePage866.NewDecoder().Bytes(in) }

func runFox(path string) (int, any, error) {
	// go-foxpro-dbf accepts only VFP 0x30/0x31 by default
	fox.SetValidFileVersionFunc(func(byte) error { return nil })
	db, err := fox.OpenFile(path, cp866{})
	if err != nil {
		return 0, nil, err
	}
	defer db.Close()
	n := 0
	var first any
	for i := uint32(0); i < db.NumRecords(); i++ {
		rec, err := db.RecordAt(i)
		if err != nil {
			return n, nil, err
		}
		v := rec.FieldSlice()
		if n == 0 {
			first = v
		}
		sink += len(v)
		n++
	}
	return n, first, nil
}

func runLB(path string) (int, any, error) {
	t, err := lb.NewFromFile(path, "cp866")
	if err != nil {
		return 0, nil, err
	}
	n := 0
	var first any
	for i := 0; i < t.NumberOfRecords(); i++ {
		v := t.GetRowAsSlice(i)
		if n == 0 {
			first = v
		}
		sink += len(v)
		n++
	}
	return n, first, nil
}

func runDbase(path string) (int, any, error) {
	t, err := dbase.OpenTable(&dbase.Config{
		Filename:   path,
		Converter:  dbase.NewDefaultConverter(charmap.CodePage866),
		TrimSpaces: true,
		ReadOnly:   true,
		Untested:   true, // dBase III (0x03) is refused otherwise
	})
	if err != nil {
		return 0, nil, err
	}
	defer t.Close()
	n := 0
	var first any
	for !t.EOF() {
		row, err := t.Next()
		if err != nil {
			return n, nil, err
		}
		v := row.Values()
		if n == 0 {
			first = v
		}
		sink += len(v)
		n++
	}
	return n, first, nil
}
