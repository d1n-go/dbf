# Benchmarks

Full-scan comparison of Go DBF readers. This is a separate module, so the
compared libraries never become dependencies of `github.com/d1n-go/dbf`;
the library under test is taken from the parent directory via `replace`.

```bash
cd bench
go run . -gen /tmp/big.dbf -n 2000000   # deterministic 580 MB CP866 dBase III table
go run . -f /tmp/big.dbf -runs 3        # all libraries, markdown table of medians
go run . -f /tmp/big.dbf -lib d1n       # one library, raw result line
go run . -f /tmp/big.dbf -lib fox -dump # print the first record (sanity check)
```

Every run is a separate process, so `max RSS` is the peak resident memory of
that library alone. The file is read from the OS page cache after the first
run: the numbers measure decoding, not disk speed.

## What is measured

Each adapter (`libs.go`) reads every record and decodes every field the way
the library is normally used:

| library | API used | values |
|---|---|---|
| d1n-go/dbf | `Next`/`Read`, `ReadAll` | `map[string]string`, trimmed |
| d1n-go/dbf | `Row.String` per field | `[]string`, trimmed |
| d1n-go/dbf | `Row.AppendString` into one buffer | bytes, as a CSV writer would |
| d1n-go/dbf | `Row.Float64`/`Time`/`Bool`/`String` | typed, like go-foxpro-dbf and go-dbase |
| d1n-go/dbf | `ReadParallel` on GOMAXPROCS workers | as `Row.AppendString` / `Row` typed |
| d1n-go/dbf | `dbf.Scan[T]`, `Row.Scan` in `ReadParallel` | a struct with typed fields |
| SebastiaanKlippert/go-foxpro-dbf | `RecordAt(i).FieldSlice()` | typed (`int64`, `float64`, `time.Time`), strings not trimmed |
| LindsayBradford/go-dbf | `GetRowAsSlice(i)` (whole file in memory) | `[]string`, trimmed |
| valentin-kaiser/go-dbase | `Next().Values()`, `TrimSpaces` | typed, trimmed |

Workarounds needed to open a plain dBase III table: go-foxpro-dbf accepts only
VFP 0x30/0x31 by default and ships no CP866 decoder; go-dbase needs
`Untested: true`; LindsayBradford/go-dbf requires the 0x1A end-of-file marker
and a header without padding after the field terminator.

## Results

Table: 2,000,000 records × 290 bytes, 16 fields (6 C, 5 N, 3 D, 2 L),
mostly Cyrillic text. Apple M1 Pro, darwin/arm64, go1.27.4, median of 3.

### Baseline (v1.4.1)

| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |
|---|---|---|---|---|---|---|
| d1n-go/dbf Next/Read | 4.03 s | 144 | 2016 | 29.3 | 2243 | 11 MB |
| d1n-go/dbf ReadAll | 4.31 s | 135 | 2153 | 29.3 | 2267 | 3746 MB |
| SebastiaanKlippert/go-foxpro-dbf v1.2.0 | 4.75 s | 122 | 2376 | 39.3 | 1875 | 11 MB |
| LindsayBradford/go-dbf v1.0.0-aplha.4 | 8.19 s | 71 | 4096 | 45.0 | 2571 | 1136 MB |
| valentin-kaiser/go-dbase v1.14.6 | 17.97 s | 32 | 8985 | 99.9 | 41225 | 12 MB |

### Row API and lookup-table decoding

| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |
|---|---|---|---|---|---|---|
| d1n-go/dbf Next/Read | 1.72 s | 337 | 862 | 21.0 | 1505 | 11 MB |
| d1n-go/dbf ReadAll | 2.01 s | 288 | 1007 | 21.0 | 1529 | 3048 MB |
| d1n-go/dbf Row.String | 1.08 s | 536 | 541 | 16.0 | 241 | 12 MB |
| d1n-go/dbf Row.AppendString | 0.69 s | 838 | 346 | 0.0 | 0 | 5 MB |
| d1n-go/dbf Row typed | 1.50 s | 386 | 750 | 20.0 | 375 | 11 MB |
| SebastiaanKlippert/go-foxpro-dbf v1.2.0 | 4.75 s | 122 | 2377 | 39.3 | 1875 | 12 MB |
| LindsayBradford/go-dbf v1.0.0-aplha.4 | 8.22 s | 71 | 4108 | 45.0 | 2571 | 1137 MB |
| valentin-kaiser/go-dbase v1.14.6 | 17.84 s | 33 | 8921 | 99.9 | 41225 | 12 MB |

The typed row boxes values into `[]any` to match what the other typed readers
return; most allocations there are that boxing.

### Chunked reading and ReadParallel

M1 Pro has 8 cores (6 performance, 2 efficiency); the parallel runs use 8 workers.
At these speeds the whole file takes a fraction of a second, so treat the
parallel numbers as approximate.

| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |
|---|---|---|---|---|---|---|
| d1n-go/dbf Next/Read | 1.69 s | 342 | 847 | 21.0 | 1506 | 12 MB |
| d1n-go/dbf ReadAll | 1.92 s | 302 | 959 | 21.0 | 1530 | 3041 MB |
| d1n-go/dbf Row.String | 1.01 s | 575 | 505 | 16.0 | 242 | 11 MB |
| d1n-go/dbf Row.AppendString | 0.61 s | 949 | 305 | 0.0 | 1 | 6 MB |
| d1n-go/dbf Row typed | 1.42 s | 408 | 711 | 20.0 | 376 | 11 MB |
| d1n-go/dbf ReadParallel AppendString | 0.14 s | 4226 | 69 | 0.0 | 4 | 14 MB |
| d1n-go/dbf ReadParallel typed | 0.36 s | 1631 | 178 | 20.0 | 379 | 31 MB |
| SebastiaanKlippert/go-foxpro-dbf v1.2.0 | 4.79 s | 121 | 2395 | 39.3 | 1875 | 12 MB |
| LindsayBradford/go-dbf v1.0.0-aplha.4 | 8.19 s | 71 | 4095 | 45.0 | 2571 | 1137 MB |
| valentin-kaiser/go-dbase v1.14.6 | 17.94 s | 32 | 8972 | 99.9 | 41225 | 12 MB |

### Scanning into structs

Same run conditions; the other rows did not change.

| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |
|---|---|---|---|---|---|---|
| d1n-go/dbf Scan into struct | 1.60 s | 362 | 802 | 7.0 | 389 | 12 MB |
| d1n-go/dbf ReadParallel Scan into struct | 0.40 s | 1457 | 199 | 7.0 | 392 | 34 MB |

The 7 allocations per record are the 7 decoded strings in the struct.

### v1.5.0

All features merged; a fresh run of the whole table.

| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |
|---|---|---|---|---|---|---|
| d1n-go/dbf Next/Read | 1.72 s | 337 | 861 | 21.0 | 1506 | 12 MB |
| d1n-go/dbf ReadAll | 1.96 s | 295 | 982 | 21.0 | 1530 | 3040 MB |
| d1n-go/dbf Row.String | 1.02 s | 569 | 510 | 16.0 | 242 | 11 MB |
| d1n-go/dbf Row.AppendString | 0.62 s | 936 | 310 | 0.0 | 1 | 6 MB |
| d1n-go/dbf Row typed | 1.45 s | 399 | 727 | 20.0 | 376 | 12 MB |
| d1n-go/dbf Scan into struct | 1.65 s | 352 | 823 | 7.0 | 389 | 12 MB |
| d1n-go/dbf ReadParallel AppendString | 0.14 s | 4106 | 71 | 0.0 | 4 | 15 MB |
| d1n-go/dbf ReadParallel typed | 0.39 s | 1504 | 193 | 20.0 | 379 | 31 MB |
| d1n-go/dbf ReadParallel Scan into struct | 0.41 s | 1407 | 206 | 7.0 | 392 | 30 MB |
| SebastiaanKlippert/go-foxpro-dbf v1.2.0 | 4.91 s | 118 | 2454 | 39.3 | 1875 | 12 MB |
| LindsayBradford/go-dbf v1.0.0-aplha.4 | 8.30 s | 70 | 4149 | 45.0 | 2571 | 1137 MB |
| valentin-kaiser/go-dbase v1.14.6 | 18.47 s | 31 | 9233 | 99.9 | 41225 | 12 MB |
