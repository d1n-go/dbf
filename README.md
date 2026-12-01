# DBF Reader

[![CI](https://github.com/d1n-go/dbf/actions/workflows/ci.yml/badge.svg)](https://github.com/d1n-go/dbf/actions/workflows/ci.yml)
[![Coverage](https://codecov.io/gh/d1n-go/dbf/graph/badge.svg)](https://codecov.io/gh/d1n-go/dbf)
[![Go Reference](https://pkg.go.dev/badge/github.com/d1n-go/dbf.svg)](https://pkg.go.dev/github.com/d1n-go/dbf)
[![Release](https://img.shields.io/github/v/release/d1n-go/dbf)](https://github.com/d1n-go/dbf/releases)
[![License: MIT](https://img.shields.io/github/license/d1n-go/dbf)](LICENSE)

A pure Go library for reading DBF (dBase, FoxPro, Visual FoxPro) files with support for multiple encodings.

## Features

- ✅ Read DBF files in various formats (dBase III, IV and V, Clipper, FoxPro, Visual FoxPro; dBase 7 is not supported)
- ✅ Automatic encoding detection from Language Driver ID
- ✅ Over 20 encodings detected automatically, including DOS, Windows, Mac and East Asian code pages
- ✅ Memory-efficient streaming for large files
- ✅ Fast: zero-allocation `Row` API with typed accessors ([benchmarks](bench/README.md))
- ✅ Parallel reading and random access to records for files of any size
- ✅ Go 1.23 iterators and scanning records into structs
- ✅ Memo fields from `.fpt` (FoxPro, Visual FoxPro) and `.dbt` (dBase III, IV) files
- ✅ `dbf` command-line tool: table info and conversion to CSV and JSON Lines
- ✅ Simple, idiomatic Go API
- ✅ No external dependencies except `golang.org/x/text`

## Performance

Reading every field of a 580 MB table (2M records, 16 fields, Cyrillic text),
Apple M1 Pro, file in the OS cache:

| Library | Speed | Peak memory |
|---|---|---|
| **d1n-go/dbf**, `ReadParallel` on 8 cores | **4.1 GB/s** | 15 MB |
| **d1n-go/dbf**, `Row` on 1 core | **940 MB/s** | 6 MB |
| **d1n-go/dbf**, `Scan` into structs on 1 core | 350 MB/s | 12 MB |
| **d1n-go/dbf**, `Next`/`Read` on 1 core | 340 MB/s | 12 MB |
| SebastiaanKlippert/go-foxpro-dbf | 118 MB/s | 12 MB |
| LindsayBradford/go-dbf | 70 MB/s | 1.1 GB |
| valentin-kaiser/go-dbase | 31 MB/s | 12 MB |

Memory does not grow with the file size, so multi-gigabyte tables stream in
constant memory. Methodology, allocations and the full table are in
[bench/README.md](bench/README.md); reproduce with `cd bench && go run . -gen big.dbf && go run . -f big.dbf`.

## Command-Line Tool

`dbf` converts tables to CSV or JSON Lines on all CPUs, in table order and constant
memory: 2.7 GB/s to CSV on the table above, about 140 times faster than Python's
dbfread. See [cmd/dbf](cmd/dbf/README.md).

```bash
go install github.com/d1n-go/dbf/cmd/dbf@latest
dbf info table.dbf
dbf convert -o table.csv table.dbf
```

## Installation

```bash
go get github.com/d1n-go/dbf
```

## Quick Start

```go
package main

import (
    "fmt"
    "log"
    
    "github.com/d1n-go/dbf"
)

func main() {
    // Open DBF file with explicit encoding
    reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP866())
    if err != nil {
        log.Fatal(err)
    }
    defer reader.Close() // the Reader owns the file opened by NewFromFile
    
    // Read all records
    records, err := reader.ReadAll()
    if err != nil {
        log.Fatal(err)
    }
    
    // Process records
    for i, record := range records {
        if record.Deleted {
            continue // Skip deleted records
        }
        fmt.Printf("Record %d: %v\n", i+1, record.Data)
    }
}
```

## Usage Examples

### Streaming Large Files

For large files, use streaming to avoid loading everything into memory:

```go
reader, err := dbf.NewFromFile("large.dbf", dbf.WithCP866())
if err != nil {
    log.Fatal(err)
}
defer reader.Close()

for reader.Next() {
    record, err := reader.Read()
    if err != nil {
        log.Fatal(err)
    }
    
    // Process record
    name := record.Data["NAME"]
    fmt.Println(name)
}

if err := reader.Err(); err != nil {
    log.Fatal(err)
}
```

### Fastest Path: Row

`Row` is a view of the current record that decodes fields on demand, straight from
the record bytes, without building a map. Typed accessors parse numbers, dates and
logicals without going through strings, and `AppendString` decodes text without
allocating:

```go
reader, err := dbf.NewFromFile("large.dbf")
if err != nil {
    log.Fatal(err)
}
defer reader.Close()

name, sum, date := reader.FieldIndex("NAME"), reader.FieldIndex("SUM"), reader.FieldIndex("DATE")
for reader.Next() {
    row, err := reader.Row()
    if err != nil {
        log.Fatal(err)
    }
    n, err := row.String(name)
    if err != nil {
        log.Fatal(err)
    }
    s, err := row.Float64(sum)
    if errors.Is(err, dbf.ErrNull) {
        // blank or VFP null
    } else if err != nil {
        log.Fatal(err)
    }
    d, _ := row.Time(date)
    fmt.Println(n, s, d)
}
if err := reader.Err(); err != nil {
    log.Fatal(err)
}
```

A `Row` is valid only until the next `Next()`; slices from `Raw` are overwritten.

| Method | Field types |
|---|---|
| `String`, `AppendString` | any; same text as `Record.Data` |
| `Raw` | any; stored bytes, not decoded or trimmed |
| `Int64` | N, F (integer values), VFP I, memo block numbers |
| `Float64` | N, F, VFP B, Y, I |
| `Bool` | L |
| `Time` | D (midnight UTC), VFP T (UTC, millisecond precision) |
| `IsNull` | VFP nullable fields |

Typed accessors return `dbf.ErrNull` for blank values and VFP nulls, and an error
wrapping `ErrUnsupportedType` for a type they cannot convert.

### Iterators and Structs

`Rows` iterates over records as `Row`s; like `bufio.Scanner`, errors end the loop
and are reported by `Err`. `Scan` fills a struct per record:

```go
type Person struct {
    Name    string     `dbf:"NAME"`
    Born    time.Time  `dbf:"BIRTHDATE"`
    Salary  *float64   `dbf:"SALARY"` // nil when blank or null
    Active  bool                      // untagged: matched to ACTIVE ignoring case
    Comment string     `dbf:"-"`      // skipped
}

for p, err := range dbf.Scan[Person](reader) {
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(p.Name, p.Born.Year())
}

for row := range reader.Rows() {
    // use row
}
if err := reader.Err(); err != nil {
    log.Fatal(err)
}
```

`row.Scan(&p)` does the same for a single `Row`, e.g. inside `ReadParallel`.
Supported field types are `string`, `[]byte`, `bool`, integers (with an overflow
check), floats, `time.Time`, types implementing `encoding.TextUnmarshaler`, and
pointers to them. Blank values and VFP nulls give `nil` pointers and zero values.
A tagged field missing from the table, or an unsupported Go type, is `ErrScan`.
How a struct maps to the table is computed once and cached.

`Records()` iterates like `Read`, yielding `(*Record, error)`.

### Skipping Deleted Records

`WithSkipDeleted()` makes `Next` (and so `Read`, `Row`, `ReadAll`, the iterators
and `ReadParallel`) skip records marked as deleted.

### Very Large Files: Parallel Reading

Records have a fixed size, so a table can be split into ranges that are decoded
in parallel. `ReadParallel` does this with one goroutine per CPU, reading each
range sequentially with a bounded buffer, so memory stays constant however large
the file is:

```go
reader, err := dbf.NewFromFile("huge.dbf")
if err != nil {
    log.Fatal(err)
}
defer reader.Close()

workers := runtime.GOMAXPROCS(0)
sums := make([]float64, workers) // per-worker state needs no locking
sum := reader.FieldIndex("SUM")
err = reader.ReadParallel(workers, func(w int, row dbf.Row) error {
    v, err := row.Float64(sum)
    if errors.Is(err, dbf.ErrNull) {
        return nil
    }
    sums[w] += v
    return err
})
```

`fn` runs concurrently: records arrive in order within a worker, but not across
workers. Reading stops at the first error.

For control over the ranges, use `Split(n)` or `Range(start, end)`: each returns
independent `*Reader`s with the usual `Next`/`Read`/`Row` API. `SeekRecord(i)`
jumps to record `i`, and also clears a previous error so reading can continue
after a record that failed to decode.

Random access needs an input that implements `io.ReaderAt` and `io.Seeker`:
`NewFromFile`, or `New` with an `*os.File`, `*bytes.Reader` or `*io.SectionReader`.
Otherwise these methods return `ErrNoRandomAccess`.

`Next` reads records in chunks of about 1 MiB; `WithBufferSize(n)` changes that.

### Auto-detect Encoding

If the DBF file has a valid Language Driver ID, encoding can be auto-detected:

```go
reader, err := dbf.NewFromFile("data.dbf") // No encoding specified
if err != nil {
    log.Fatal(err)
}
defer reader.Close()
```

### Specify Custom Encoding

```go
import "golang.org/x/text/encoding/charmap"

// Using convenience function
reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP1251())

// Using charmap directly
reader, err := dbf.NewFromFile("data.dbf", dbf.WithEncoding(charmap.Windows1251))

// Using custom decoder
decoder := charmap.CodePage850.NewDecoder()
reader, err := dbf.NewFromFile("data.dbf", dbf.WithDecoder(decoder))
```

`WithEncoding`, the `WithCP*` options and auto-detection decode text with a fast
lookup table. An arbitrary `WithDecoder` uses the slower generic decoder, so prefer
`WithEncoding` for single-byte code pages.

### Strict Mode

By default any deletion flag other than `*` marks an active record. With `WithStrict()`,
a record whose flag is neither ` ` nor `*` stops reading with `ErrInvalidDeletionFlag`:

```go
reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP866(), dbf.WithStrict())
```

In both modes an end-of-file marker (`0x1A`) or the end of the input before the number
of records declared in the header is reported as an error wrapping `io.ErrUnexpectedEOF`.

### Read from io.Reader

```go
file, err := os.Open("data.dbf")
if err != nil {
    log.Fatal(err)
}
defer file.Close()

reader, err := dbf.New(file, dbf.WithCP866())
if err != nil {
    log.Fatal(err)
}
// the caller owns the file: reader.Close() does not close it
```

### Access Field Metadata

```go
reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP866())
if err != nil {
    log.Fatal(err)
}
defer reader.Close()

fmt.Printf("File Type: %s\n", reader.FileType())
fmt.Printf("Last Update: %s\n", reader.LastUpdate())
fmt.Printf("Total Records: %d\n", reader.RecordsCount())

fmt.Println("\nFields:")
for i, field := range reader.Fields() {
    fmt.Printf("%d. %s (%s) - Length: %d\n",
        i+1,
        field.Name,
        field.TypeString(),
        field.Length,
    )
}
```

## Supported Encodings

The library detects these encodings from the Language Driver ID (header byte 29).
Single-byte code pages use a fast lookup table; East Asian ones use the
`golang.org/x/text` decoders.

| LDID   | Encoding | Description |
|--------|----------|-------------|
| 0x01, 0x09, 0x0B, 0x0D, 0x0F, 0x11, 0x15, 0x18, 0x19, 0x1B | CP437 | US and Western European MS-DOS |
| 0x02, 0x0A, 0x0E, 0x10, 0x12, 0x14, 0x16, 0x1A, 0x1D, 0x25, 0x37 | CP850 | International MS-DOS |
| 0x1F, 0x22, 0x23, 0x40, 0x64, 0x87 | CP852 | Eastern European MS-DOS |
| 0x24 | CP860 | Portuguese MS-DOS |
| 0x1C, 0x6C | CP863 | French Canadian MS-DOS |
| 0x08, 0x17, 0x66 | CP865 | Nordic MS-DOS |
| 0x26, 0x65 | CP866 | Russian MS-DOS |
| 0x03, 0x57, 0x58, 0x59 | Windows-1252 | Western European Windows (0x57 "current ANSI", e.g. ESRI shapefiles) |
| 0xC8 | Windows-1250 | Eastern European Windows |
| 0xC9 | Windows-1251 | Russian Windows |
| 0xCB | Windows-1253 | Greek Windows |
| 0xCA | Windows-1254 | Turkish Windows |
| 0x7D | Windows-1255 | Hebrew Windows |
| 0x7E | Windows-1256 | Arabic Windows |
| 0xCC | Windows-1257 | Baltic Windows |
| 0x50, 0x7C | Windows-874 | Thai |
| 0x04 | Macintosh Roman | |
| 0x96 | Macintosh Cyrillic | |
| 0x13, 0x7B | Shift-JIS | Japanese |
| 0x4D, 0x7A | GBK | Simplified Chinese |
| 0x4E, 0x79 | EUC-KR | Korean |
| 0x4F, 0x78 | Big5 | Traditional Chinese |

Tables with LDID `0x00` (common in dBase III files) or a code page without a Go
implementation (737, 857, 861) need the encoding set explicitly.

You can also specify any encoding manually using `WithEncoding()` or `WithDecoder()`.

## Supported Field Types

| Type | Description | Returned value |
|------|-------------|----------------|
| C    | Character   | decoded text, trailing spaces and NULs trimmed; raw bytes if the VFP binary flag is set |
| N    | Numeric     | text as stored, e.g. `"123.45"` |
| F    | Float       | text as stored |
| D    | Date        | `YYYYMMDD` |
| L    | Logical     | `"true"`, `"false"` or `""` |
| M, G, P | Memo, General, Picture | memo block number, e.g. `"12"`; `""` if empty (see [Memo Fields](#memo-fields) for the contents) |
| B    | Double (VFP) | e.g. `"3.14"`; in dBase files, a memo block number like M |
| I    | Integer (VFP) | e.g. `"-42"` |
| Y    | Currency (VFP) | four decimal places, e.g. `"12.3400"` |
| T    | DateTime (VFP) | `2006-01-02T15:04:05`, `""` if empty |
| V    | Varchar (VFP) | decoded text, not trimmed |
| Q    | Varbinary (VFP) | raw bytes |
| W    | Blob (VFP)  | memo block number |

Reading a field of any other type returns `ErrUnsupportedType`.

All `Record.Data` values are strings. Parse them as needed, or use the typed `Row` accessors:

```go
age, _ := strconv.Atoi(record.Data["AGE"])
price, _ := strconv.ParseFloat(record.Data["PRICE"], 64)
date, _ := time.Parse("20060102", record.Data["BIRTHDATE"])
```

### Memo Fields

Memo contents live in a separate file: `.fpt` for FoxPro and Visual FoxPro tables,
`.dbt` for dBase III and IV. `NewFromFile` opens the memo file next to the table
by itself (the extension may be in any case); with `New`, pass it with
`WithMemo(file, size)`, as for `zip.NewReader`.

Contents are read on demand, one `ReadAt` per value, so streaming the table stays
sequential and fields you do not ask for cost nothing:

```go
notes := reader.FieldIndex("NOTES")
for row := range reader.Rows() {
    text, err := row.MemoString(notes) // M: decoded text; G, P, W, dBase B: raw bytes
    if errors.Is(err, dbf.ErrNull) {
        continue // empty memo field
    }
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(text)
}
```

`row.Memo(i)` and `row.AppendMemo(dst, i)` return the stored bytes. Scanning a memo
field into a `string` or `[]byte` struct field reads its contents; into an integer
field, its block number. Without a memo file these return `ErrNoMemo`; a damaged
one gives `ErrInvalidMemo`. `Record.Data` holds only the block number, e.g. `"12"`.
Memo reads are safe inside `ReadParallel`.

### Null Values

Visual FoxPro null values are returned as `""` and marked in `Record.Null`, so they can be told apart from empty values:

```go
if record.Null["PRICE"] {
    // PRICE is null
}
```

The hidden `_NullFlags` system field is not included in `Record.Data`.

## API Documentation

Full API documentation is available at [pkg.go.dev](https://pkg.go.dev/github.com/d1n-go/dbf).

## Testing

```bash
# Run tests
go test -v

# Run tests with coverage
go test -v -cover

# Run benchmarks
go test -bench=.
```

## Contributing

Contributions are welcome! Please feel free to submit a Pull Request.

## License

MIT License - see [LICENSE](LICENSE) file for details.

## Related Projects

- [go-dbase](https://github.com/Valentin-Kaiser/go-dbase) - Read and write DBF files
- [go-foxpro-dbf](https://github.com/SebastiaanKlippert/go-foxpro-dbf) - FoxPro DBF reader
- [go-dbf](https://github.com/LindsayBradford/go-dbf) - Another DBF library

## Acknowledgments

DBF format specification references:
- [ClicketyClick DBF Format](http://www.clicketyclick.dk/databases/xbase/format/)
- [dBase File Structure](http://www.independent-software.com/dbase-dbf-dbt-file-format.html)