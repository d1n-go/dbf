package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"

	"golang.org/x/text/encoding/charmap"
)

type genField struct {
	name     string
	typ      byte
	length   int
	decimals int
}

// genFields describes a typical "registry" table: Cyrillic text, sums, dates, flags.
var genFields = []genField{
	{"ID", 'N', 10, 0}, {"FAM", 'C', 30, 0}, {"IM", 'C', 20, 0}, {"OT", 'C', 25, 0},
	{"ADDR", 'C', 80, 0}, {"CODE", 'C', 12, 0}, {"SUM1", 'N', 14, 2}, {"SUM2", 'N', 14, 2},
	{"SUM3", 'N', 12, 2}, {"QTY", 'N', 6, 0}, {"DT1", 'D', 8, 0}, {"DT2", 'D', 8, 0},
	{"DT3", 'D', 8, 0}, {"FLAG1", 'L', 1, 0}, {"FLAG2", 'L', 1, 0}, {"NOTE", 'C', 40, 0},
}

var genWords = []string{
	"Иванов", "Петров", "Сидорова", "Smith", "Кузнецов", "Ivanova", "ООО Ромашка",
	"ул. Ленина д. 5 кв. 12", "Москва", "Санкт-Петербург, Невский пр.",
}

// generate writes a deterministic dBase III (0x03) CP866 table with n records to path.
func generate(path string, n int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	if err := writeTable(w, n); err != nil {
		_ = f.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeTable writes the table header and n records to w.
func writeTable(w *bufio.Writer, n int) error {

	recSize := 1
	for _, x := range genFields {
		recSize += x.length
	}
	hdr := make([]byte, 32)
	hdr[0] = 0x03
	hdr[1], hdr[2], hdr[3] = 124, 1, 1
	binary.LittleEndian.PutUint32(hdr[4:], uint32(n))
	binary.LittleEndian.PutUint16(hdr[8:], uint16(32+32*len(genFields)+1))
	binary.LittleEndian.PutUint16(hdr[10:], uint16(recSize))
	hdr[29] = 0x65 // LDID: CP866
	w.Write(hdr)
	for _, x := range genFields {
		d := make([]byte, 32)
		copy(d, x.name)
		d[11] = x.typ
		d[16] = byte(x.length)
		d[17] = byte(x.decimals)
		w.Write(d)
	}
	w.WriteByte(0x0D)

	enc := charmap.CodePage866.NewEncoder()
	rnd := rand.New(rand.NewSource(1))
	rec := make([]byte, recSize)
	for i := range n {
		for j := range rec {
			rec[j] = ' '
		}
		off := 1
		for _, x := range genFields {
			var s string
			switch x.typ {
			case 'N':
				if x.decimals > 0 {
					s = fmt.Sprintf("%*.*f", x.length, x.decimals, rnd.Float64()*100000)
				} else {
					s = fmt.Sprintf("%*d", x.length, rnd.Intn(100000))
				}
			case 'C':
				if x.name == "CODE" {
					s = fmt.Sprintf("A%08d", i)
				} else {
					s = genWords[rnd.Intn(len(genWords))]
					if x.length >= 40 {
						s += " " + genWords[rnd.Intn(len(genWords))]
					}
				}
				var err error
				if s, err = enc.String(s); err != nil {
					return err
				}
			case 'D':
				s = fmt.Sprintf("%04d%02d%02d", 1990+rnd.Intn(35), 1+rnd.Intn(12), 1+rnd.Intn(28))
			case 'L':
				s = "TF"[rnd.Intn(2):][:1]
			}
			if len(s) > x.length {
				s = s[:x.length]
			}
			copy(rec[off:], s)
			off += x.length
		}
		w.Write(rec)
	}
	w.WriteByte(0x1A)
	return nil
}
