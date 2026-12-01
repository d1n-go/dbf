package dbf_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/d1n-go/dbf"
	"golang.org/x/text/encoding/charmap"
)

// staffTable returns a small CP1251 dBase III table:
// NAME C(12), SALARY N(9,2), BORN D, ACTIVE L.
func staffTable() *bytes.Reader {
	type field struct {
		name     string
		typ      byte
		length   byte
		decimals byte
	}
	fields := []field{{"NAME", 'C', 12, 0}, {"SALARY", 'N', 9, 2}, {"BORN", 'D', 8, 0}, {"ACTIVE", 'L', 1, 0}}
	records := []string{
		"Иванов      " + "  1500.50" + "19850312" + "T",
		"Петрова     " + "  2300.00" + "19900704" + "T",
		"Сидоров     " + "         " + "        " + "F",
	}

	var buf bytes.Buffer
	header := make([]byte, 32)
	header[0] = 0x03
	binary.LittleEndian.PutUint32(header[4:], uint32(len(records)))
	binary.LittleEndian.PutUint16(header[8:], uint16(32+32*len(fields)+1))
	binary.LittleEndian.PutUint16(header[10:], 1+12+9+8+1)
	header[29] = 0xC9 // Language Driver ID: CP1251
	buf.Write(header)
	for _, f := range fields {
		d := make([]byte, 32)
		copy(d, f.name)
		d[11], d[16], d[17] = f.typ, f.length, f.decimals
		buf.Write(d)
	}
	buf.WriteByte(0x0D)
	for _, r := range records {
		b, err := charmap.Windows1251.NewEncoder().Bytes([]byte(r))
		if err != nil {
			panic(err)
		}
		buf.WriteByte(' ')
		buf.Write(b)
	}
	buf.WriteByte(0x1A)
	return bytes.NewReader(buf.Bytes())
}

// Read records one at a time with Next and Read; the encoding is detected
// from the table header.
func Example() {
	reader, err := dbf.New(staffTable())
	if err != nil {
		log.Fatal(err)
	}
	for reader.Next() {
		record, err := reader.Read()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(record.Data["NAME"], record.Data["SALARY"])
	}
	if err := reader.Err(); err != nil {
		log.Fatal(err)
	}
	// Output:
	// Иванов 1500.50
	// Петрова 2300.00
	// Сидоров
}

// Scan each record into a struct. Blank values give nil pointers.
func ExampleScan() {
	type Employee struct {
		Name   string    `dbf:"NAME"`
		Salary *float64  `dbf:"SALARY"`
		Born   time.Time `dbf:"BORN"`
		Active bool      // matched to ACTIVE ignoring case
	}

	reader, err := dbf.New(staffTable())
	if err != nil {
		log.Fatal(err)
	}
	for e, err := range dbf.Scan[Employee](reader) {
		if err != nil {
			log.Fatal(err)
		}
		if e.Salary == nil {
			fmt.Printf("%s: no salary, active %v\n", e.Name, e.Active)
			continue
		}
		fmt.Printf("%s: %.2f, born %d\n", e.Name, *e.Salary, e.Born.Year())
	}
	// Output:
	// Иванов: 1500.50, born 1985
	// Петрова: 2300.00, born 1990
	// Сидоров: no salary, active false
}

// Read only the fields needed, as typed values, without allocating a map.
func ExampleReader_Rows() {
	reader, err := dbf.New(staffTable())
	if err != nil {
		log.Fatal(err)
	}
	name, salary := reader.FieldIndex("NAME"), reader.FieldIndex("SALARY")

	var total float64
	for row := range reader.Rows() {
		s, err := row.Float64(salary)
		if errors.Is(err, dbf.ErrNull) {
			continue // blank salary
		}
		if err != nil {
			log.Fatal(err)
		}
		n, err := row.String(name)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(n, s)
		total += s
	}
	if err := reader.Err(); err != nil {
		log.Fatal(err)
	}
	fmt.Println("total", total)
	// Output:
	// Иванов 1500.5
	// Петрова 2300
	// total 3800.5
}

// Decode a table on all CPUs. Each worker keeps its own subtotal, so no
// locking is needed while reading.
func ExampleReader_ReadParallel() {
	reader, err := dbf.New(staffTable())
	if err != nil {
		log.Fatal(err)
	}
	salary := reader.FieldIndex("SALARY")

	workers := runtime.GOMAXPROCS(0)
	subtotals := make([]float64, workers)
	err = reader.ReadParallel(workers, func(w int, row dbf.Row) error {
		s, err := row.Float64(salary)
		if errors.Is(err, dbf.ErrNull) {
			return nil
		}
		subtotals[w] += s
		return err
	})
	if err != nil {
		log.Fatal(err)
	}

	var total float64
	for _, s := range subtotals {
		total += s
	}
	fmt.Println("total", total)
	// Output:
	// total 3800.5
}

// Split a table into ranges that can be read independently, for example by
// goroutines managed by the caller.
func ExampleReader_Split() {
	reader, err := dbf.New(staffTable())
	if err != nil {
		log.Fatal(err)
	}
	parts, err := reader.Split(2)
	if err != nil {
		log.Fatal(err)
	}

	var (
		mu    sync.Mutex
		names []string
		wg    sync.WaitGroup
	)
	for _, part := range parts {
		wg.Go(func() {
			for row := range part.Rows() {
				n, _ := row.String(0)
				mu.Lock()
				names = append(names, n)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(names)
	fmt.Println(len(parts), "parts:", names)
	// Output:
	// 2 parts: [Иванов Петрова Сидоров]
}
