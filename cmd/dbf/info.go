package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/d1n-go/dbf"
)

func runInfo(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	fs.SetOutput(stderr)
	encoding := fs.String("encoding", "", "text encoding of field names, e.g. cp866 (default: from the table header)")
	fs.Usage = func() { printUsage(stderr, "Usage: dbf info [flags] TABLE.dbf\n", fs) }
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	path, err := oneFile(fs, positional)
	if err != nil {
		return err
	}

	opts, err := encodingOptions(*encoding)
	if err != nil {
		return err
	}
	r, err := dbf.NewFromFile(path, opts...)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }() // read-only

	ldid, err := languageDriverID(path)
	if err != nil {
		return err
	}

	// two tables, aligned separately
	summary := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	w := &errWriter{w: summary}
	w.printf("File:\t%s\n", path)
	w.printf("Type:\t%s (0x%02X)\n", r.FileType(), byte(r.FileType()))
	w.printf("Last update:\t%s\n", r.LastUpdate().Format("2006-01-02"))
	w.printf("Records:\t%d\n", r.RecordsCount())
	w.printf("Language driver:\t0x%02X\n", ldid)
	w.printf("Fields:\t%d\n\n", r.FieldsCount())
	if w.err != nil {
		return w.err
	}
	if err := summary.Flush(); err != nil {
		return err
	}

	fields := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	w = &errWriter{w: fields}
	w.printf("#\tName\tType\tLength\tDecimals\tFlags\n")
	for i, f := range r.Fields() {
		w.printf("%d\t%s\t%c %s\t%d\t%d\t%s\n", i+1, f.Name, f.Type, f.TypeString(), f.Length, f.DecimalCount, flagNames(f.Flags))
	}
	if w.err != nil {
		return w.err
	}
	return fields.Flush()
}

// languageDriverID reads byte 29 of the table header.
func languageDriverID(path string) (byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }() // read-only
	var b [1]byte
	if _, err := f.ReadAt(b[:], 29); err != nil {
		return 0, fmt.Errorf("read language driver ID: %w", err)
	}
	return b[0], nil
}

// flagNames describes Visual FoxPro field flags.
func flagNames(flags byte) string {
	s := ""
	for _, f := range []struct {
		bit  byte
		name string
	}{{0x01, "system"}, {0x02, "nullable"}, {0x04, "binary"}} {
		if flags&f.bit != 0 {
			if s != "" {
				s += ","
			}
			s += f.name
		}
	}
	return s
}
