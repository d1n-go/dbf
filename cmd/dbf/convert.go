package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/d1n-go/dbf"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
)

// flushSize is how much output is buffered before it is written.
const flushSize = 1 << 20

type convertOptions struct {
	to        string
	output    string
	workers   int
	encoding  string
	fields    string
	deleted   bool
	limit     int64
	delimiter string
	noHeader  bool
}

func runConvert(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var o convertOptions
	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.to, "to", "", "output format: csv or jsonl (default: from the -o extension, else csv)")
	fs.StringVar(&o.output, "o", "-", "output file, - for stdout")
	fs.IntVar(&o.workers, "workers", runtime.GOMAXPROCS(0), "goroutines decoding the table; 1 reads sequentially")
	fs.StringVar(&o.encoding, "encoding", "", "text encoding, e.g. cp866, windows-1251, cp437 (default: from the table header)")
	fs.StringVar(&o.fields, "fields", "", "comma-separated fields to write, in this order (default: all)")
	fs.BoolVar(&o.deleted, "deleted", false, "include deleted records and add a _deleted column")
	fs.Int64Var(&o.limit, "n", 0, "write at most n records (0: all)")
	fs.StringVar(&o.delimiter, "delimiter", ",", "CSV field delimiter, one character, e.g. ';' or '\\t'")
	fs.BoolVar(&o.noHeader, "no-header", false, "omit the CSV header row")
	fs.Usage = func() { printUsage(stderr, convertUsage, fs) }
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	path, err := oneFile(fs, positional)
	if err != nil {
		return err
	}
	return convert(path, &o, stdin, stdout, stderr)
}

const convertUsage = `Usage: dbf convert [flags] TABLE.dbf

Converts a table to CSV or JSON Lines. TABLE.dbf may be - for stdin.
Memo fields are read from the .fpt or .dbt file next to the table.
Deleted records are skipped unless -deleted is given.

Flags:
`

func convert(path string, o *convertOptions, stdin io.Reader, stdout, stderr io.Writer) error {
	format, err := outputFormat(o.to, o.output)
	if err != nil {
		return err
	}
	opts, err := encodingOptions(o.encoding)
	if err != nil {
		return err
	}
	if !o.deleted {
		opts = append(opts, dbf.WithSkipDeleted())
	}

	var r *dbf.Reader
	if path == "-" {
		r, err = dbf.New(stdin, opts...)
	} else {
		r, err = dbf.NewFromFile(path, opts...)
	}
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }() // read-only

	var names []string
	if o.fields != "" {
		names = strings.Split(o.fields, ",")
	}
	cols, err := planColumns(r, names, o.deleted)
	if err != nil {
		return err
	}
	memo := &memoWarning{warn: func() {
		printUsage(stderr, "dbf: warning: memo file not found, memo fields are left empty\n", nil)
	}}
	var enc encoder
	switch format {
	case "csv":
		delim, err := csvDelimiter(o.delimiter)
		if err != nil {
			return err
		}
		enc = &csvEncoder{cols: cols, delimiter: delim, noHeader: o.noHeader, memo: memo}
	default:
		enc = &jsonlEncoder{cols: cols, memo: memo}
	}

	out := stdout
	if o.output != "-" {
		f, err := os.Create(o.output)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }() // closed explicitly below on success
		out = f
	}
	w := bufio.NewWriterSize(out, flushSize)
	if _, err := w.Write(enc.header()); err != nil {
		return err
	}

	if o.workers > 1 && o.limit == 0 && path != "-" {
		err = convertParallel(r, enc, w, o.workers)
	} else {
		err = convertSequential(r, enc, w, o.limit)
	}
	if err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if f, ok := out.(*os.File); ok && o.output != "-" {
		return f.Close()
	}
	return nil
}

// outputFormat picks the format from -to, else from the output extension.
func outputFormat(to, output string) (string, error) {
	if to == "" {
		switch strings.ToLower(filepath.Ext(output)) {
		case ".jsonl", ".ndjson", ".json":
			return "jsonl", nil
		}
		return "csv", nil
	}
	switch strings.ToLower(to) {
	case "csv":
		return "csv", nil
	case "jsonl", "ndjson":
		return "jsonl", nil
	}
	return "", fmt.Errorf("%w: unknown format %q, want csv or jsonl", errUsage, to)
}

func csvDelimiter(s string) (byte, error) {
	if s == `\t` {
		return '\t', nil
	}
	if len(s) != 1 || s[0] == '"' || s[0] == '\n' || s[0] == '\r' {
		return 0, fmt.Errorf("%w: CSV delimiter must be one ASCII character other than a quote or newline, got %q", errUsage, s)
	}
	return s[0], nil
}

// encodingOptions returns the Reader option for an encoding name; none for "".
func encodingOptions(name string) ([]dbf.Option, error) {
	if name == "" {
		return nil, nil
	}
	enc, err := htmlindex.Get(name)
	if err != nil {
		enc, err = ianaindex.IANA.Encoding(name)
	}
	if err != nil || enc == nil {
		return nil, fmt.Errorf("%w: unknown encoding %q", errUsage, name)
	}
	if cm, ok := enc.(*charmap.Charmap); ok {
		return []dbf.Option{dbf.WithEncoding(cm)}, nil // fast lookup-table decoding
	}
	return []dbf.Option{dbf.WithDecoder(enc.NewDecoder())}, nil
}

// convertSequential streams the table in one goroutine.
func convertSequential(r *dbf.Reader, enc encoder, w io.Writer, limit int64) error {
	var (
		buf []byte
		s   scratch
		n   int64
		err error
	)
	for row := range r.Rows() {
		if buf, err = enc.appendRecord(buf, &s, row); err != nil {
			return err
		}
		if len(buf) >= flushSize {
			if _, err := w.Write(buf); err != nil {
				return err
			}
			buf = buf[:0]
		}
		n++
		if n == limit {
			break
		}
	}
	if err := r.Err(); err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}

// chunk is a range of records converted by one worker.
type chunk struct {
	start, end int64
	out        chan chunkResult
}

type chunkResult struct {
	buf *[]byte
	err error
}

// convertParallel converts consecutive ranges of records on several
// goroutines and writes them in table order. At most 2×workers chunks are in
// flight, so memory stays bounded.
func convertParallel(r *dbf.Reader, enc encoder, w io.Writer, workers int) error {
	if _, err := r.Range(0, 0); err != nil {
		return convertSequential(r, enc, w, 0) // the input has no random access
	}
	end := int64(r.RecordsCount())
	size := chunkRecords(r)

	var (
		jobs    = make(chan chunk, workers)
		ordered = make(chan chunk, 2*workers)
		done    = make(chan struct{})
		pool    = sync.Pool{New: func() any { b := make([]byte, 0, 2*flushSize); return &b }}
		wg      sync.WaitGroup
	)
	go func() { // producer
		defer close(jobs)
		defer close(ordered)
		for lo := int64(0); lo < end; lo += size {
			c := chunk{start: lo, end: min(lo+size, end), out: make(chan chunkResult, 1)}
			select {
			case ordered <- c:
			case <-done:
				return
			}
			jobs <- c
		}
	}()
	for range workers {
		wg.Go(func() {
			var s scratch
			for c := range jobs {
				buf := pool.Get().(*[]byte)
				out, err := convertRange(r, enc, &s, (*buf)[:0], c.start, c.end)
				*buf = out
				c.out <- chunkResult{buf: buf, err: err}
			}
		})
	}

	var firstErr error
	for c := range ordered {
		res := <-c.out
		if res.err == nil {
			_, res.err = w.Write(*res.buf)
		}
		pool.Put(res.buf)
		if res.err != nil {
			firstErr = res.err
			break
		}
	}
	close(done)
	for range ordered { // let the producer finish
	}
	wg.Wait()
	return firstErr
}

// convertRange converts records [start, end) into buf.
func convertRange(r *dbf.Reader, enc encoder, s *scratch, buf []byte, start, end int64) ([]byte, error) {
	part, err := r.Range(start, end)
	if err != nil {
		return buf, err
	}
	for row := range part.Rows() {
		if buf, err = enc.appendRecord(buf, s, row); err != nil {
			return buf, err
		}
	}
	return buf, part.Err()
}

// chunkBytes is the amount of table data one parallel worker converts at a
// time; a variable so tests can force many chunks.
var chunkBytes int64 = flushSize

// chunkRecords returns how many records make about chunkBytes of table data.
func chunkRecords(r *dbf.Reader) int64 {
	recordSize := int64(1)
	for _, f := range r.Fields() {
		recordSize += int64(f.Length)
	}
	return max(1, chunkBytes/recordSize)
}
