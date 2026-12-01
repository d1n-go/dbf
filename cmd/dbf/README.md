# dbf command

Inspect DBF (dBase, FoxPro, Visual FoxPro) tables and convert them to CSV or
JSON Lines, fast and in constant memory.

```bash
go install github.com/d1n-go/dbf/cmd/dbf@latest
```

## Usage

```bash
dbf info table.dbf                         # header and field definitions
dbf convert table.dbf > table.csv          # CSV, all CPUs
dbf convert -o table.jsonl table.dbf       # format from the extension
dbf convert -to jsonl -fields NAME,SUM table.dbf
dbf convert -encoding cp866 -delimiter ';' table.dbf
cat table.dbf | dbf convert -to jsonl -    # from stdin (sequential)
```

| Flag | Default | |
|---|---|---|
| `-to` | from `-o`, else `csv` | `csv` or `jsonl` |
| `-o` | `-` (stdout) | output file |
| `-workers` | number of CPUs | goroutines decoding the table; `1` reads sequentially |
| `-encoding` | from the table header | e.g. `cp866`, `windows-1251`, `cp437`, `shift_jis` |
| `-fields` | all | comma-separated fields, in output order |
| `-deleted` | off | include deleted records and add a `_deleted` column |
| `-n` | all | write at most n records |
| `-delimiter` | `,` | CSV delimiter; `\t` for tabs |
| `-no-header` | off | omit the CSV header row |

## Output

Records are written in table order, also when decoded in parallel. Deleted
records are skipped unless `-deleted` is given.

| Field type | CSV | JSON |
|---|---|---|
| C, V (text) | decoded, trailing spaces trimmed | string |
| N, F, VFP I, B, Y | as stored, e.g. `1500.50` | number with the stored digits; text that is not a valid number (`*****`) is a string |
| L | `true`, `false`, empty | `true`, `false`, `null` |
| D | `2024-03-12` | `"2024-03-12"` or `null` |
| VFP T | `2024-03-12T10:30:00` | string or `null` |
| M | memo text | string or `null` |
| G, P, W, dBase B, binary C/V/M, Q | base64 | base64 string |
| VFP null | empty | `null` |

Memo fields are read from the `.fpt` or `.dbt` file next to the table; if it is
missing, memo values are left empty and a warning is printed once.

## Speed

Converting a 580 MB table (2M records, 16 fields, Cyrillic CP866) on an Apple
M1 Pro, file in the OS cache, output to `/dev/null`:

| | CSV | JSON Lines | Peak memory |
|---|---|---|---|
| `dbf convert` (8 workers) | **2.7 GB/s** | **1.7 GB/s** | 88 MB |
| `dbf convert -workers 1` | 570 MB/s | 430 MB/s | 11 MB |
| Python dbfread 2.0.7 + `csv` | 19 MB/s | | 15 MB |

Memory depends on the number of workers, not on the table size: at most two
chunks of about 1 MB per worker are in flight.
