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
