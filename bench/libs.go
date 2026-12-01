package main

import (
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
