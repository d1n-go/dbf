// Command bench compares full-scan performance of Go DBF readers.
//
// Generate a test table, then run all libraries (each run in its own process
// so that peak RSS is measured per library) and print a markdown table:
//
//	go run . -gen big.dbf -n 2000000
//	go run . -f big.dbf -runs 3
//
// A single library can be run with -lib.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// library is a benchmarked reader; run scans the whole table and returns
// the number of records and the first record for a sanity check.
type library struct {
	name, desc string
	run        func(path string) (int, any, error)
}

// libs lists the benchmarked readers in output order.
var libs = []library{
	{"d1n", "d1n-go/dbf Next/Read", runD1N},
	{"d1n-all", "d1n-go/dbf ReadAll", runD1NAll},
	{"d1n-row", "d1n-go/dbf Row.String", runD1NRowString},
	{"d1n-append", "d1n-go/dbf Row.AppendString", runD1NRowAppend},
	{"d1n-typed", "d1n-go/dbf Row typed", runD1NRowTyped},
	{"d1n-scan", "d1n-go/dbf Scan into struct", runD1NScan},
	{"d1n-par", "d1n-go/dbf ReadParallel AppendString", runD1NParallel},
	{"d1n-par-typed", "d1n-go/dbf ReadParallel typed", runD1NParallelTyped},
	{"d1n-par-scan", "d1n-go/dbf ReadParallel Scan into struct", runD1NParallelScan},
	{"fox", "SebastiaanKlippert/go-foxpro-dbf", runFox},
	{"lb", "LindsayBradford/go-dbf", runLB},
	{"dbase", "valentin-kaiser/go-dbase", runDbase},
}

type result struct {
	recs                  int
	seconds               float64
	allocsPerRec, bPerRec float64
	maxRSS                int64
}

func main() {
	gen := flag.String("gen", "", "generate a test table at this path and exit")
	n := flag.Int("n", 2_000_000, "records to generate")
	path := flag.String("f", "", "table to read")
	lib := flag.String("lib", "", "run a single library: "+libNames())
	runs := flag.Int("runs", 3, "runs per library (median is reported)")
	dump := flag.Bool("dump", false, "with -lib: print the first record and exit")
	flag.Parse()

	switch {
	case *gen != "":
		if err := generate(*gen, *n); err != nil {
			fail(err)
		}
	case *path == "":
		flag.Usage()
		os.Exit(2)
	case *lib != "":
		runOne(*lib, *path, *dump)
	default:
		runAll(*path, *runs)
	}
}

func libNames() string {
	names := make([]string, len(libs))
	for i, l := range libs {
		names[i] = l.name
	}
	return strings.Join(names, ", ")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// runOne scans the table with one library and prints a machine-readable result line.
func runOne(name, path string, dump bool) {
	i := slices.IndexFunc(libs, func(l library) bool { return l.name == name })
	if i < 0 {
		fail(fmt.Errorf("unknown library %q (want one of %s)", name, libNames()))
	}

	var ms0, ms1 runtime.MemStats
	runtime.ReadMemStats(&ms0)
	start := time.Now()
	recs, first, err := libs[i].run(path)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&ms1)
	if err != nil {
		fail(fmt.Errorf("%s: %w", name, err))
	}
	if dump {
		fmt.Printf("%s: %v\n", name, first)
		return
	}
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	fmt.Printf("%d %f %f %f %d\n", recs, elapsed.Seconds(),
		float64(ms1.Mallocs-ms0.Mallocs)/float64(recs),
		float64(ms1.TotalAlloc-ms0.TotalAlloc)/float64(recs),
		maxRSSBytes(ru.Maxrss))
}

// maxRSSBytes converts ru_maxrss to bytes: macOS reports bytes, Linux kilobytes.
func maxRSSBytes(v int64) int64 {
	if runtime.GOOS == "darwin" {
		return v
	}
	return v * 1024
}

// runAll runs every library in a child process and prints a markdown table of medians.
func runAll(path string, runs int) {
	exe, err := os.Executable()
	if err != nil {
		fail(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		fail(err)
	}
	mb := float64(st.Size()) / 1e6

	fmt.Printf("%s, %.0f MB, %s/%s, %s, %d runs (median)\n\n", path, mb, runtime.GOOS, runtime.GOARCH, runtime.Version(), runs)
	fmt.Println("| library | time | MB/s | ns/rec | allocs/rec | B/rec | max RSS |")
	fmt.Println("|---|---|---|---|---|---|---|")
	for _, l := range libs {
		rs := make([]result, 0, runs)
		for range runs {
			var out bytes.Buffer
			cmd := exec.Command(exe, "-lib", l.name, "-f", path)
			cmd.Stdout, cmd.Stderr = &out, os.Stderr
			if err := cmd.Run(); err != nil {
				fail(fmt.Errorf("%s: %w", l.name, err))
			}
			var r result
			if _, err := fmt.Sscan(out.String(), &r.recs, &r.seconds, &r.allocsPerRec, &r.bPerRec, &r.maxRSS); err != nil {
				fail(fmt.Errorf("%s: parse %q: %w", l.name, out.String(), err))
			}
			rs = append(rs, r)
		}
		slices.SortFunc(rs, func(a, b result) int { return int((a.seconds - b.seconds) * 1e9) })
		r := rs[len(rs)/2]
		fmt.Printf("| %s | %.2f s | %.0f | %.0f | %.1f | %.0f | %d MB |\n",
			l.desc, r.seconds, mb/r.seconds, r.seconds*1e9/float64(r.recs),
			r.allocsPerRec, r.bPerRec, r.maxRSS>>20)
	}
}
