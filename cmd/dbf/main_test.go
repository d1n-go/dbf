package main

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/d1n-go/dbf"
	"golang.org/x/text/encoding/charmap"
)

type testField struct {
	name   string
	typ    byte
	length byte
	flags  byte
}

// buildTable builds a table with the given LDID. Records are the field data
// without the deletion flag; a record starting with '*' is deleted.
func buildTable(fileType, ldid byte, fields []testField, records ...[]byte) []byte {
	recordSize := 1
	for _, f := range fields {
		recordSize += int(f.length)
	}
	var buf bytes.Buffer
	header := make([]byte, 32)
	header[0] = fileType
	header[1], header[2], header[3] = 124, 6, 1
	binary.LittleEndian.PutUint32(header[4:], uint32(len(records)))
	binary.LittleEndian.PutUint16(header[8:], uint16(32+32*len(fields)+1))
	binary.LittleEndian.PutUint16(header[10:], uint16(recordSize))
	header[29] = ldid
	buf.Write(header)
	for _, f := range fields {
		d := make([]byte, 32)
		copy(d, f.name)
		d[11], d[16], d[18] = f.typ, f.length, f.flags
		buf.Write(d)
	}
	buf.WriteByte(0x0D)
	for _, r := range records {
		if len(r) > 0 && r[0] == '*' {
			buf.Write(r)
			continue
		}
		buf.WriteByte(' ')
		buf.Write(r)
	}
	buf.WriteByte(0x1A)
	return buf.Bytes()
}

func cp1251(s string) string {
	b, err := charmap.Windows1251.NewEncoder().String(s)
	if err != nil {
		panic(err)
	}
	return b
}

// dBaseTable has text that needs quoting and escaping, numbers, dates,
// logicals and a deleted record.
func dBaseTable() []byte {
	fields := []testField{{"NAME", 'C', 16, 0}, {"SUM", 'N', 8, 0}, {"DT", 'D', 8, 0}, {"OK", 'L', 1, 0}}
	rec := func(name, sum, dt, ok string) []byte {
		return []byte(fmt.Sprintf("%-16s%8s%-8s%s", cp1251(name), sum, dt, ok))
	}
	return buildTable(0x03, 0xC9, fields,
		rec("Иванов", "1500.50", "19850312", "T"),
		rec(`a,"b"`+"\nc", "-0.5", "", "?"),
		append([]byte("*"), rec("deleted", "1", "20000101", "F")...),
		rec("tab\there", "*****", "2024XX01", "F"),
	)
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// runCLI runs the command line and returns stdout and stderr.
func runCLI(t *testing.T, stdin []byte, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = run(args, bytes.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestConvertCSV(t *testing.T) {
	path := writeFile(t, "t.dbf", dBaseTable())
	out, _, err := runCLI(t, nil, "convert", path)
	if err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil {
		t.Fatalf("output is not valid CSV: %v\n%s", err, out)
	}
	want := [][]string{
		{"NAME", "SUM", "DT", "OK"},
		{"Иванов", "1500.50", "1985-03-12", "true"},
		{"a,\"b\"\nc", "-0.5", "", ""},
		{"tab\there", "*****", "2024XX01", "false"},
	}
	if fmt.Sprint(records) != fmt.Sprint(want) {
		t.Errorf("CSV = %q\nwant %q", records, want)
	}

	out, _, err = runCLI(t, nil, "convert", "-delimiter", ";", "-no-header", "-deleted", "-fields", "OK,NAME", path)
	if err != nil {
		t.Fatal(err)
	}
	wantText := "false;true;Иванов\nfalse;;\"a,\"\"b\"\"\nc\"\ntrue;false;deleted\nfalse;false;tab\there\n"
	if out != wantText {
		t.Errorf("CSV with flags = %q\nwant %q", out, wantText)
	}
}

func TestConvertJSONL(t *testing.T) {
	path := writeFile(t, "t.dbf", dBaseTable())
	out, _, err := runCLI(t, nil, "convert", "-to", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	want := []string{
		`{"NAME":"Иванов","SUM":1500.50,"DT":"1985-03-12","OK":true}`,
		`{"NAME":"a,\"b\"\nc","SUM":-0.5,"DT":null,"OK":null}`,
		`{"NAME":"tab\there","SUM":"*****","DT":"2024XX01","OK":false}`,
	}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("JSONL =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for _, l := range lines {
		if !json.Valid([]byte(l)) {
			t.Errorf("invalid JSON: %s", l)
		}
	}
}

// vfpTable has nullable, binary and memo fields; NOTE refers to memo block 8.
func vfpTable() []byte {
	fields := []testField{
		{"ID", 'I', 4, flagNullable},
		{"CUR", 'Y', 8, 0},
		{"RAW", 'C', 2, flagBinary},
		{"NOTE", 'M', 4, 0},
		{"PIC", 'G', 4, 0},
		{"_NullFlags", '0', 1, 0x01},
	}
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	le64 := func(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }
	rec1 := bytes.Join([][]byte{le32(7), le64(123456), {0xFF, 0x00}, le32(8), le32(9), {0}}, nil)
	rec2 := bytes.Join([][]byte{le32(0), le64(0), {'a', 'b'}, le32(0), le32(0), {1}}, nil)
	return buildTable(0x30, 0xC9, fields, rec1, rec2)
}

// fptMemo builds a memo file with block size 64: "Привет" at block 8, bytes 1 2 3 at block 9.
func fptMemo() []byte {
	memo := make([]byte, 64*10)
	binary.BigEndian.PutUint16(memo[6:], 64)
	put := func(block int, typ uint32, v []byte) {
		off := block * 64
		binary.BigEndian.PutUint32(memo[off:], typ)
		binary.BigEndian.PutUint32(memo[off+4:], uint32(len(v)))
		copy(memo[off+8:], v)
	}
	put(8, 1, []byte(cp1251("Привет")))
	put(9, 0, []byte{1, 2, 3})
	return memo
}

func TestConvertVFP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v.dbf")
	if err := os.WriteFile(path, vfpTable(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "v.fpt"), fptMemo(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := runCLI(t, nil, "convert", "-to", "jsonl", path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ID":7,"CUR":12.3456,"RAW":"/wA=","NOTE":"Привет","PIC":"AQID"}` + "\n" +
		`{"ID":null,"CUR":0.0000,"RAW":"YWI=","NOTE":null,"PIC":null}` + "\n"
	if out != want || stderr != "" {
		t.Errorf("JSONL = %s\nwant %s\nstderr %q", out, want, stderr)
	}
	out, _, err = runCLI(t, nil, "convert", path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ID,CUR,RAW,NOTE,PIC\n7,12.3456,/wA=,Привет,AQID\n,0.0000,YWI=,,\n"; out != want {
		t.Errorf("CSV = %q, want %q", out, want)
	}

	// without the memo file: empty memo values and one warning
	if err := os.Remove(filepath.Join(dir, "v.fpt")); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"csv", "jsonl"} {
		out, stderr, err = runCLI(t, nil, "convert", "-to", format, path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(stderr, "memo file not found") != 1 || strings.Contains(out, "Привет") {
			t.Errorf("%s without memo: out %q, stderr %q", format, out, stderr)
		}
	}
}

func TestConvertParallelOrder(t *testing.T) {
	defer func(old int64) { chunkBytes = old }(chunkBytes)
	chunkBytes = 100 // a few records per chunk

	fields := []testField{{"ID", 'N', 8, 0}, {"NAME", 'C', 12, 0}}
	records := make([][]byte, 5000)
	for i := range records {
		records[i] = []byte(fmt.Sprintf("%8d%-12s", i, fmt.Sprintf("name %d", i)))
		if i%7 == 0 {
			records[i] = append([]byte("*"), records[i]...)
		}
	}
	path := writeFile(t, "big.dbf", buildTable(0x03, 0x03, fields, records...))
	for _, format := range []string{"csv", "jsonl"} {
		seq, _, err := runCLI(t, nil, "convert", "-to", format, "-workers", "1", path)
		if err != nil {
			t.Fatal(err)
		}
		par, _, err := runCLI(t, nil, "convert", "-to", format, "-workers", "8", path)
		if err != nil {
			t.Fatal(err)
		}
		if seq != par {
			t.Errorf("%s: parallel output differs from sequential", format)
		}
		if n := strings.Count(par, "\n"); n != 5000-715+boolInt(format == "csv") {
			t.Errorf("%s: %d lines", format, n)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestConvertOptions(t *testing.T) {
	path := writeFile(t, "t.dbf", dBaseTable())

	// stdin, limit, encoding given by name
	out, _, err := runCLI(t, dBaseTable(), "convert", "-n", "1", "-encoding", "windows-1251", "-")
	if err != nil || out != "NAME,SUM,DT,OK\nИванов,1500.50,1985-03-12,true\n" {
		t.Errorf("stdin with -n 1 = %q, %v", out, err)
	}
	// flags after the file name, output to a file with the format from its extension
	outPath := filepath.Join(t.TempDir(), "out.jsonl")
	if _, _, err := runCLI(t, nil, "convert", path, "-o", outPath, "-fields", "NAME"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil || !strings.HasPrefix(string(got), `{"NAME":"Иванов"}`) {
		t.Errorf("output file = %q, %v", got, err)
	}
	// a multi-byte encoding by name, and a code page known only to IANA
	for _, enc := range []string{"shift_jis", "cp437", "tab-separated"} {
		_, _, err := runCLI(t, nil, "convert", "-encoding", enc, path)
		if (err == nil) != (enc != "tab-separated") {
			t.Errorf("-encoding %s: %v", enc, err)
		}
	}
	if out, _, err := runCLI(t, nil, "convert", "-delimiter", `\t`, "-fields", "SUM,OK", path); err != nil || !strings.HasPrefix(out, "SUM\tOK\n1500.50\ttrue\n") {
		t.Errorf("tab delimiter = %q, %v", out, err)
	}
}

func TestErrors(t *testing.T) {
	path := writeFile(t, "t.dbf", dBaseTable())
	tests := []struct {
		args    []string
		usage   bool
		message string
	}{
		{nil, true, "no command"},
		{[]string{"frobnicate"}, true, "unknown command"},
		{[]string{"convert"}, true, "want one table file"},
		{[]string{"convert", path, path}, true, "want one table file"},
		{[]string{"convert", "-to", "xml", path}, true, "unknown format"},
		{[]string{"convert", "-delimiter", "ab", path}, true, "delimiter"},
		{[]string{"convert", "-encoding", "nope", path}, true, "unknown encoding"},
		{[]string{"convert", "-fields", "NAME,NOPE", path}, true, `no field "NOPE"`},
		{[]string{"convert", "-bogus", path}, true, "flag provided but not defined"},
		{[]string{"convert", filepath.Join(t.TempDir(), "missing.dbf")}, false, "no such file"},
		{[]string{"convert", "-o", filepath.Join(t.TempDir(), "no", "dir.csv"), path}, false, "no such file"},
		{[]string{"info"}, true, "want one table file"},
		{[]string{"info", filepath.Join(t.TempDir(), "missing.dbf")}, false, "no such file"},
		{[]string{"info", "-encoding", "nope", path}, true, "unknown encoding"},
	}
	for _, tt := range tests {
		_, stderr, err := runCLI(t, nil, tt.args...)
		if err == nil || !strings.Contains(err.Error()+stderr, tt.message) {
			t.Errorf("%v: error %v, stderr %q; want %q", tt.args, err, stderr, tt.message)
		}
		if errors.Is(err, errUsage) != tt.usage {
			t.Errorf("%v: usage error = %v, want %v", tt.args, errors.Is(err, errUsage), tt.usage)
		}
		if code := exitCode(err); (code == 2) != tt.usage && !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%v: exit code %d", tt.args, code)
		}
	}

	// a decode error in the middle of the table stops the conversion
	bad := buildTable(0x03, 0x03, []testField{{"X", '@', 1, 0}}, []byte("a"))
	badPath := writeFile(t, "bad.dbf", bad)
	for _, workers := range []string{"1", "4"} {
		if _, _, err := runCLI(t, nil, "convert", "-workers", workers, badPath); err == nil {
			t.Errorf("-workers %s: want unsupported type error", workers)
		}
	}
}

func TestInfoAndHelp(t *testing.T) {
	out, _, err := runCLI(t, nil, "info", writeFile(t, "v.dbf", vfpTable()))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Visual FoxPro (0x30)", "Records:          2", "Language driver:  0xC9", "ID", "nullable", "binary", "_NullFlags", "system"} {
		if !strings.Contains(out, want) {
			t.Errorf("info output lacks %q:\n%s", want, out)
		}
	}
	if out, _, err := runCLI(t, nil, "help"); err != nil || !strings.Contains(out, "dbf convert") {
		t.Errorf("help = %q, %v", out, err)
	}
	if _, stderr, err := runCLI(t, nil, "convert", "-h"); !errors.Is(err, flag.ErrHelp) || !strings.Contains(stderr, "-workers") {
		t.Errorf("convert -h = %v, stderr %q", err, stderr)
	}
}

func TestIsJSONNumber(t *testing.T) {
	valid := []string{"0", "-0", "12", "-12.50", "1500.50", "0.001", "1e10", "1.5E+3", "2e-3"}
	invalid := []string{"", "-", "01", ".5", "5.", "+5", "1e", "1e+", "*****", "NaN", "1.2.3", " 1"}
	for _, v := range valid {
		if !isJSONNumber([]byte(v)) {
			t.Errorf("isJSONNumber(%q) = false", v)
		}
	}
	for _, v := range invalid {
		if isJSONNumber([]byte(v)) {
			t.Errorf("isJSONNumber(%q) = true", v)
		}
	}
}

func TestAppendJSONString(t *testing.T) {
	tests := map[string]string{
		"plain":        `"plain"`,
		"ünï":          `"ünï"`,
		"q\"b\\":       `"q\"b\\"`,
		"\n\r\t\x01":   `"\n\r\t\u0001"`,
		"bad\xffutf8":  `"bad` + "\ufffd" + `utf8"`,
		"тест \"x\"\n": `"тест \"x\"\n"`,
	}
	for in, want := range tests {
		if got := string(appendJSONString(nil, []byte(in))); got != want {
			t.Errorf("appendJSONString(%q) = %s, want %s", in, got, want)
		}
		var s string
		if err := json.Unmarshal([]byte(want), &s); err != nil {
			t.Errorf("%s is not valid JSON: %v", want, err)
		}
	}
	for in, want := range map[string]bool{"plain": false, "ünï": false, "a\"": true, "ü\n": true, "\xff": true} {
		if got := needsJSONEscape([]byte(in)); got != want {
			t.Errorf("needsJSONEscape(%q) = %v, want %v", in, got, want)
		}
	}
}

// failWriter fails after accepting n bytes.
type failWriter struct{ n int }

var errWrite = errors.New("write failed")

func (f *failWriter) Write(p []byte) (int, error) {
	if len(p) > f.n {
		n := f.n
		f.n = 0
		return n, errWrite
	}
	f.n -= len(p)
	return len(p), nil
}

func TestWriteErrors(t *testing.T) {
	defer func(old int64) { chunkBytes = old }(chunkBytes)
	chunkBytes = 100

	fields := []testField{{"ID", 'N', 8, 0}}
	records := make([][]byte, 200000) // more output than one flush
	for i := range records {
		records[i] = []byte(fmt.Sprintf("%8d", i))
	}
	path := writeFile(t, "t.dbf", buildTable(0x03, 0x03, fields, records...))
	for _, workers := range []string{"1", "4"} {
		for _, limit := range []int{0, 10, 1 << 20} {
			err := run([]string{"convert", "-workers", workers, path}, nil, &failWriter{n: limit}, &bytes.Buffer{})
			if !errors.Is(err, errWrite) {
				t.Errorf("-workers %s, failing after %d bytes: %v, want the write error", workers, limit, err)
			}
		}
	}
	info := writeFile(t, "v.dbf", vfpTable())
	for _, limit := range []int{0, 100, 200} {
		if err := run([]string{"info", info}, nil, &failWriter{n: limit}, &bytes.Buffer{}); !errors.Is(err, errWrite) {
			t.Errorf("info failing after %d bytes: %v, want the write error", limit, err)
		}
	}
	if err := run([]string{"help"}, nil, &failWriter{}, &bytes.Buffer{}); !errors.Is(err, errWrite) {
		t.Errorf("help: %v, want the write error", err)
	}
}

func TestFieldKind(t *testing.T) {
	tests := []struct {
		typ   byte
		flags byte
		vfp   bool
		want  kind
	}{
		{'C', 0, false, kindText}, {'C', flagBinary, true, kindBinary}, {'C', flagBinary, false, kindText},
		{'V', 0, true, kindText}, {'V', flagBinary, true, kindBinary},
		{'N', 0, false, kindNumber}, {'F', 0, false, kindNumber},
		{'I', 0, true, kindNumber}, {'Y', 0, true, kindNumber}, {'B', 0, true, kindNumber},
		{'I', 0, false, kindText}, {'B', 0, false, kindMemoBinary},
		{'L', 0, false, kindBool}, {'D', 0, false, kindDate},
		{'T', 0, true, kindDateTime}, {'T', 0, false, kindText},
		{'M', 0, false, kindMemoText}, {'M', flagBinary, true, kindMemoBinary},
		{'G', 0, false, kindMemoBinary}, {'P', 0, true, kindMemoBinary}, {'W', 0, true, kindMemoBinary},
		{'Q', 0, true, kindBinary}, {'@', 0, false, kindText},
	}
	for _, tt := range tests {
		if got := fieldKind(dbf.Field{Type: tt.typ, Flags: tt.flags}, tt.vfp); got != tt.want {
			t.Errorf("fieldKind(%c, flags %d, vfp %v) = %d, want %d", tt.typ, tt.flags, tt.vfp, got, tt.want)
		}
	}
}
