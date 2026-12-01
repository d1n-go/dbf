// Command dbf inspects DBF (dBase, FoxPro, Visual FoxPro) tables and
// converts them to CSV or JSON Lines.
//
// Usage:
//
//	dbf info table.dbf
//	dbf convert [flags] table.dbf
//
// Conversion decodes the table on all CPUs and writes records in table
// order, in constant memory however large the table is.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = `dbf inspects DBF (dBase, FoxPro, Visual FoxPro) tables and converts them.

Usage:
  dbf info TABLE.dbf             print the header and field definitions
  dbf convert [flags] TABLE.dbf  convert to CSV or JSON Lines

Run "dbf convert -h" for conversion flags.
`

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "dbf:", err)
		}
		os.Exit(exitCode(err))
	}
}

// errUsage marks errors in the command line.
var errUsage = errors.New("usage")

func exitCode(err error) int {
	if errors.Is(err, errUsage) || errors.Is(err, flag.ErrHelp) {
		return 2
	}
	return 1
}

// run executes the command line args.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr, usage, nil)
		return fmt.Errorf("%w: no command", errUsage)
	}
	switch args[0] {
	case "info":
		return runInfo(args[1:], stdout, stderr)
	case "convert":
		return runConvert(args[1:], stdin, stdout, stderr)
	case "help", "-h", "-help", "--help":
		_, err := io.WriteString(stdout, usage)
		return err
	default:
		printUsage(stderr, usage, nil)
		return fmt.Errorf("%w: unknown command %q", errUsage, args[0])
	}
}

// printUsage writes help text and the flags of fs, if any, to w. Errors are
// ignored: there is nowhere left to report a failure to write help.
func printUsage(w io.Writer, text string, fs *flag.FlagSet) {
	_, _ = io.WriteString(w, text)
	if fs != nil {
		fs.PrintDefaults()
	}
}

// errWriter writes formatted output and keeps the first error, so a sequence
// of writes needs one check at the end.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err == nil {
		_, e.err = fmt.Fprintf(e.w, format, args...)
	}
}

// parseInterspersed parses flags that may come before or after positional
// arguments, which the flag package alone does not allow.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %w", errUsage, err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// oneFile returns the single table path among the positional arguments.
func oneFile(fs *flag.FlagSet, positional []string) (string, error) {
	if len(positional) != 1 {
		fs.Usage()
		return "", fmt.Errorf("%w: want one table file, got %d arguments", errUsage, len(positional))
	}
	return positional[0], nil
}
