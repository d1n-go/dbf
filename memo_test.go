package dbf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

// memoBlocks lays out values in a memo file whose first data block is first
// and returns the file and the block number of each value. encode returns
// the bytes stored for a value; they are padded to whole blocks.
func memoBlocks(header []byte, blockSize int, values [][]byte, encode func([]byte) []byte) (file []byte, blocks []int64) {
	file = append([]byte{}, header...)
	if pad := len(file) % blockSize; pad != 0 { // the header takes whole blocks
		file = append(file, make([]byte, blockSize-pad)...)
	}
	blocks = make([]int64, len(values))
	for i, v := range values {
		blocks[i] = int64(len(file) / blockSize)
		file = append(file, encode(v)...)
		if pad := len(file) % blockSize; pad != 0 {
			file = append(file, make([]byte, blockSize-pad)...)
		}
	}
	return file, blocks
}

// fptFile builds a FoxPro memo file with text values.
func fptFile(blockSize int, values ...[]byte) (file []byte, blocks []int64) {
	header := make([]byte, 512)
	binary.BigEndian.PutUint16(header[6:], uint16(blockSize))
	return memoBlocks(header, blockSize, values, func(v []byte) []byte {
		return concat(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 1), uint32(len(v))), v)
	})
}

// dbt3File builds a dBase III memo file: values end with 0x1A 0x1A.
func dbt3File(values ...[]byte) (file []byte, blocks []int64) {
	return memoBlocks(make([]byte, 512), 512, values, func(v []byte) []byte {
		return concat(v, []byte{0x1A, 0x1A})
	})
}

// dbt4File builds a dBase IV memo file with length-prefixed values.
func dbt4File(blockSize int, values ...[]byte) (file []byte, blocks []int64) {
	header := make([]byte, 512)
	binary.LittleEndian.PutUint16(header[20:], uint16(blockSize))
	return memoBlocks(header, blockSize, values, func(v []byte) []byte {
		return concat(dBaseIVBlock, binary.LittleEndian.AppendUint32(nil, uint32(len(v)+8)), v)
	})
}

func concat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func failingDecoder() *encoding.Decoder {
	return &encoding.Decoder{Transformer: failingTransformer{}}
}

func cp1251(s string) []byte {
	b, err := charmap.Windows1251.NewEncoder().Bytes([]byte(s))
	if err != nil {
		panic(err)
	}
	return b
}

// asciiBlock formats a dBase memo block number as a 10-byte field.
func asciiBlock(block int64) []byte {
	if block == 0 {
		return []byte("          ")
	}
	return fmt.Appendf(nil, "%10d", block)
}

var memoValues = [][]byte{
	cp1251("Привет, мир"),
	bytes.Repeat([]byte("long "), 300), // spans several blocks
	{},
}

// memoTable builds a table with a memo field NOTE and a binary memo field
// PIC referring to the given blocks, one record per block; block 0 is empty.
func memoTable(fileType byte, blocks []int64) []byte {
	vfp := fileType == 0x30
	fields := []testField{{"NOTE", 'M', 10, 0}, {"PIC", 'G', 10, 0}}
	if vfp {
		fields = []testField{{"NOTE", 'M', 4, 0}, {"PIC", 'G', 4, 0}}
	}
	records := make([][]byte, len(blocks))
	for i, b := range blocks {
		if vfp {
			records[i] = concat(le32(uint32(b)), le32(uint32(b)))
		} else {
			records[i] = concat(asciiBlock(b), asciiBlock(b))
		}
	}
	return buildDBF(fileType, fields, records...)
}

func TestMemoFormats(t *testing.T) {
	tests := []struct {
		name     string
		fileType byte
		memo     func(...[]byte) ([]byte, []int64)
	}{
		{"FoxPro 64", 0x30, func(v ...[]byte) ([]byte, []int64) { return fptFile(64, v...) }},
		{"FoxPro 512", 0x30, func(v ...[]byte) ([]byte, []int64) { return fptFile(512, v...) }},
		{"dBase III", 0x83, dbt3File},
		{"dBase IV 512", 0x8B, func(v ...[]byte) ([]byte, []int64) { return dbt4File(512, v...) }},
		{"dBase IV 1024", 0x8B, func(v ...[]byte) ([]byte, []int64) { return dbt4File(1024, v...) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			memo, blocks := tt.memo(memoValues...)
			data := memoTable(tt.fileType, append(blocks, 0))
			r, err := New(bytes.NewReader(data), WithMemo(bytes.NewReader(memo), int64(len(memo))))
			if err != nil {
				t.Fatalf("New() failed: %v", err)
			}
			for i := range memoValues {
				if !r.Next() {
					t.Fatalf("Next() = false: %v", r.Err())
				}
				row, _ := r.Row()
				raw, err := row.Memo(0)
				if err != nil || !bytes.Equal(raw, memoValues[i]) {
					t.Errorf("record %d Memo() = %.40q, %v; want %.40q", i, raw, err, memoValues[i])
				}
				text, err := row.MemoString(0)
				want, _ := charmap.Windows1251.NewDecoder().String(string(memoValues[i]))
				if err != nil || text != want {
					t.Errorf("record %d MemoString() = %.40q, %v; want %.40q", i, text, err, want)
				}
				// a general field is binary: no decoding
				if pic, err := row.MemoString(1); err != nil || pic != string(memoValues[i]) {
					t.Errorf("record %d MemoString(PIC) = %.40q, %v; want raw bytes", i, pic, err)
				}
			}
			r.Next()
			row, _ := r.Row()
			if _, err := row.Memo(0); err != ErrNull { //nolint:errorlint // ErrNull is documented as unwrapped
				t.Errorf("Memo() of an empty field = %v, want ErrNull", err)
			}
		})
	}
}

func TestDBase3MemoWithoutTerminator(t *testing.T) {
	memo := concat(make([]byte, 512), []byte("abc"))
	r, err := New(bytes.NewReader(memoTable(0x83, []int64{1})), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if got, err := row.Memo(0); err != nil || string(got) != "abc" {
		t.Errorf("Memo() = %q, %v; want the text up to the end of the file", got, err)
	}
}

func TestMemoErrors(t *testing.T) {
	memo, _ := fptFile(64, []byte("text"))

	t.Run("no memo file", func(t *testing.T) {
		_, row := loadRow(t, memoTable(0x30, []int64{8}), 0)
		if _, err := row.Memo(0); !errors.Is(err, ErrNoMemo) {
			t.Errorf("Memo() = %v, want ErrNoMemo", err)
		}
	})

	t.Run("not a memo field", func(t *testing.T) {
		_, row := loadRow(t, dBaseRowTable(dBaseRec1), 0)
		if _, err := row.Memo(0); !errors.Is(err, ErrUnsupportedType) {
			t.Errorf("Memo() of a C field = %v, want ErrUnsupportedType", err)
		}
	})

	corrupt := func(fileType byte, memo []byte, block int64) error {
		r, err := New(bytes.NewReader(memoTable(fileType, []int64{block})), WithMemo(bytes.NewReader(memo), int64(len(memo))))
		if err != nil {
			return err
		}
		r.Next()
		row, _ := r.Row()
		_, err = row.Memo(0)
		return err
	}
	longFPT := concat(memo[:len(memo)-64], []byte{0, 0, 0, 1, 0x7F, 0xFF, 0xFF, 0xFF}, make([]byte, 56))
	shortDBT4 := concat(make([]byte, 512), dBaseIVBlock, []byte{4, 0, 0, 0})
	longDBT4 := concat(make([]byte, 512), dBaseIVBlock, []byte{0xFF, 0xFF, 0, 0})
	truncatedFPT := memo[:len(memo)-60]
	cases := []struct {
		name     string
		fileType byte
		memo     []byte
		block    int64
	}{
		{"block past the end", 0x30, memo, 1000},
		{"huge block number", 0x30, memo, -1},
		{"FoxPro length past the end", 0x30, longFPT, 8},
		{"FoxPro header truncated", 0x30, truncatedFPT, 8},
		{"dBase IV length below header", 0x8B, shortDBT4, 1},
		{"dBase IV length past the end", 0x8B, longDBT4, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := corrupt(c.fileType, c.memo, c.block)
			if !errors.Is(err, ErrInvalidMemo) || !strings.Contains(err.Error(), "field NOTE") {
				t.Errorf("Memo() = %v, want ErrInvalidMemo for field NOTE", err)
			}
		})
	}

	headers := []struct {
		name     string
		fileType byte
		memo     []byte
	}{
		{"too small", 0x30, make([]byte, 10)},
		{"FoxPro block size 0", 0x30, make([]byte, 512)},
		{"SMT", 0xE5, memo},
	}
	for _, h := range headers {
		t.Run(h.name, func(t *testing.T) {
			_, err := New(bytes.NewReader(memoTable(h.fileType, []int64{1})), WithMemo(bytes.NewReader(h.memo), int64(len(h.memo))))
			if !errors.Is(err, ErrInvalidMemo) {
				t.Errorf("New() = %v, want ErrInvalidMemo", err)
			}
		})
	}
}

// failingReaderAt serves header and fails any read beyond it.
type failingReaderAt struct{ header []byte }

var errDisk = errors.New("disk error")

func (f failingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	if off < int64(len(f.header)) {
		n = copy(p, f.header[off:])
	}
	if n < len(p) {
		return n, errDisk
	}
	return n, nil
}

func TestMemoReadErrors(t *testing.T) {
	for _, fileType := range []byte{0x30, 0x83, 0x8B} {
		t.Run(strconv.Itoa(int(fileType)), func(t *testing.T) {
			header := make([]byte, 512)
			binary.BigEndian.PutUint16(header[6:], 64)
			ra := failingReaderAt{header: header}
			r, err := New(bytes.NewReader(memoTable(fileType, []int64{20})), WithMemo(ra, 1<<20))
			if err != nil {
				t.Fatal(err)
			}
			r.Next()
			row, _ := r.Row()
			if _, err := row.Memo(0); !errors.Is(err, errDisk) {
				t.Errorf("Memo() = %v, want the read error", err)
			}
		})
	}
	// dBase III text is read in steps; the second step fails
	header := concat(make([]byte, 512), bytes.Repeat([]byte("a"), 600))
	r, _ := New(bytes.NewReader(memoTable(0x83, []int64{1})), WithMemo(failingReaderAt{header: header}, 1<<20))
	r.Next()
	row, _ := r.Row()
	if _, err := row.Memo(0); !errors.Is(err, errDisk) {
		t.Errorf("Memo() of dBase III text = %v, want the read error", err)
	}
	// the dBase IV length is read, then the value read fails
	header = concat(make([]byte, 512), dBaseIVBlock, []byte{100, 0, 0, 0})
	r, _ = New(bytes.NewReader(memoTable(0x8B, []int64{1})), WithMemo(failingReaderAt{header: header}, 1<<20))
	r.Next()
	row, _ = r.Row()
	if _, err := row.Memo(0); !errors.Is(err, errDisk) {
		t.Errorf("Memo() = %v, want the read error", err)
	}
	if _, err := New(bytes.NewReader(memoTable(0x30, nil)), WithMemo(failingReaderAt{}, 4096)); !errors.Is(err, errDisk) {
		t.Errorf("New() with an unreadable memo header = %v, want the read error", err)
	}
}

func TestMemoVFPBinaryFlag(t *testing.T) {
	memo, blocks := fptFile(64, cp1251("Привет"))
	data := buildDBF(0x30, []testField{{"RAW", 'M', 4, flagBinary}}, le32(uint32(blocks[0])))
	r, err := New(bytes.NewReader(data), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if got, err := row.MemoString(0); err != nil || got != string(cp1251("Привет")) {
		t.Errorf("MemoString() of a binary memo = %q, %v; want raw bytes", got, err)
	}
}

func TestMemoDecoderError(t *testing.T) {
	memo, blocks := fptFile(64, []byte{0xFF})
	r, err := New(bytes.NewReader(memoTable(0x30, blocks)),
		WithMemo(bytes.NewReader(memo), int64(len(memo))), WithDecoder(failingDecoder()))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if _, err := row.MemoString(0); !errors.Is(err, errBadByte) {
		t.Errorf("MemoString() = %v, want the decoder error", err)
	}
}

func TestMemoScan(t *testing.T) {
	memo, blocks := dbt3File(memoValues...)
	r, err := New(bytes.NewReader(memoTable(0x83, append(blocks, 0))), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		Note  string `dbf:"NOTE"`
		Ptr   *string
		Bytes []byte `dbf:"PIC"`
		Block int    `dbf:"NOTE"`
	}
	var got []item
	for v, err := range Scan[item](r) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if got[0].Note != "Привет, мир" || !bytes.Equal(got[1].Bytes, memoValues[1]) || got[0].Block != int(blocks[0]) {
		t.Errorf("Scan() = %+v", got[:2])
	}
	if got[3].Note != "" || got[3].Bytes != nil || got[3].Block != 0 {
		t.Errorf("Scan() of empty memos = %+v, want zero values", got[3])
	}

	// without the memo file, scanning text from a memo field fails
	r, _ = New(bytes.NewReader(memoTable(0x83, blocks)))
	for _, err := range Scan[item](r) {
		if !errors.Is(err, ErrNoMemo) {
			t.Errorf("Scan() without memo file = %v, want ErrNoMemo", err)
		}
	}
}

func TestMemoParallel(t *testing.T) {
	values := make([][]byte, 500)
	for i := range values {
		values[i] = fmt.Appendf(nil, "memo %d %s", i, strings.Repeat("x", i%97))
	}
	memo, blocks := fptFile(32, values...)
	r, err := New(bytes.NewReader(memoTable(0x30, blocks)), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := 0
	err = r.ReadParallel(4, func(_ int, row Row) error {
		s, err := row.MemoString(0)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(s, "memo ") {
			return fmt.Errorf("unexpected memo %q", s)
		}
		mu.Lock()
		seen++
		mu.Unlock()
		return nil
	})
	if err != nil || seen != len(values) {
		t.Errorf("ReadParallel read %d memos, %v", seen, err)
	}
}

func TestNewFromFileMemo(t *testing.T) {
	memo, blocks := fptFile(64, []byte("from disk"))
	write := func(t *testing.T, name string, data []byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	read := func(t *testing.T, path string) (string, error) {
		t.Helper()
		r, err := NewFromFile(path)
		if err != nil {
			return "", err
		}
		defer func() {
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}()
		r.Next()
		row, _ := r.Row()
		return row.MemoString(0)
	}

	for _, memoName := range []string{"items.fpt", "items.FPT", "ITEMS.Fpt"} {
		t.Run(memoName, func(t *testing.T) {
			path := write(t, "items.dbf", memoTable(0x30, blocks))
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), memoName), memo, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := read(t, path); err != nil || got != "from disk" {
				t.Errorf("MemoString() = %q, %v", got, err)
			}
		})
	}

	t.Run("missing memo file", func(t *testing.T) {
		path := write(t, "items.dbf", memoTable(0x30, blocks))
		if _, err := read(t, path); !errors.Is(err, ErrNoMemo) {
			t.Errorf("MemoString() = %v, want ErrNoMemo", err)
		}
	})

	t.Run("invalid memo file", func(t *testing.T) {
		path := write(t, "items.dbf", memoTable(0x30, blocks))
		if err := os.WriteFile(strings.TrimSuffix(path, ".dbf")+".fpt", make([]byte, 512), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewFromFile(path); !errors.Is(err, ErrInvalidMemo) {
			t.Errorf("NewFromFile() = %v, want ErrInvalidMemo", err)
		}
	})

	t.Run("unreadable memo file", func(t *testing.T) {
		path := write(t, "items.dbf", memoTable(0x30, blocks))
		if err := os.Mkdir(strings.TrimSuffix(path, ".dbf")+".fpt", 0o700); err != nil {
			t.Fatal(err)
		}
		// a directory with the memo name is not a memo file
		if _, err := read(t, path); !errors.Is(err, ErrNoMemo) {
			t.Errorf("MemoString() = %v, want ErrNoMemo", err)
		}
	})

	t.Run("memo file without read permission", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		path := write(t, "items.dbf", memoTable(0x30, blocks))
		if err := os.WriteFile(strings.TrimSuffix(path, ".dbf")+".fpt", memo, 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := NewFromFile(path); err == nil || !strings.Contains(err.Error(), "open memo file") {
			t.Errorf("NewFromFile() = %v, want an open error", err)
		}
	})

	t.Run("directory without read permission", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		path := write(t, "items.dbf", memoTable(0x30, blocks))
		dir := filepath.Dir(path)
		// files can be opened by name, but the directory cannot be listed
		if err := os.Chmod(dir, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if _, err := read(t, path); !errors.Is(err, ErrNoMemo) {
			t.Errorf("MemoString() = %v, want ErrNoMemo", err)
		}
	})

	t.Run("no memo fields", func(t *testing.T) {
		path := write(t, "plain.dbf", dBaseRowTable(dBaseRec1))
		r, err := NewFromFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if r.memo != nil || r.memoFile != nil {
			t.Error("a table without memo fields should not look for a memo file")
		}
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})

	t.Run("SMT table", func(t *testing.T) {
		path := write(t, "items.dbf", memoTable(0xE5, []int64{1}))
		if _, err := read(t, path); !errors.Is(err, ErrNoMemo) {
			t.Errorf("MemoString() = %v, want ErrNoMemo", err)
		}
	})
}

// FuzzMemo reads one memo value from arbitrary memo file contents.
func FuzzMemo(f *testing.F) {
	fpt, _ := fptFile(64, []byte("text"))
	dbt3, _ := dbt3File([]byte("text"))
	dbt4, _ := dbt4File(512, []byte("text"))
	f.Add(fpt, uint32(8), byte(0x30))
	f.Add(dbt3, uint32(1), byte(0x83))
	f.Add(dbt4, uint32(1), byte(0x8B))
	f.Fuzz(func(t *testing.T, memo []byte, block uint32, fileType byte) {
		if len(memo) > 1<<16 || (fileType != 0x30 && fileType != 0x83 && fileType != 0x8B) {
			return
		}
		r, err := New(bytes.NewReader(memoTable(fileType, []int64{int64(block)})), WithMemo(bytes.NewReader(memo), int64(len(memo))))
		if err != nil {
			return
		}
		if !r.Next() {
			t.Fatalf("Next() = false: %v", r.Err())
		}
		row, _ := r.Row()
		value, err := row.Memo(0)
		if err == nil && len(value) > len(memo) {
			t.Fatalf("Memo() returned %d bytes from a %d-byte file", len(value), len(memo))
		}
		_, _ = row.MemoString(0)
	})
}

func TestMemoFieldTypes(t *testing.T) {
	tests := []struct {
		fileType byte
		typ      byte
		memo     bool
	}{
		{0x30, 'M', true}, {0x30, 'G', true}, {0x30, 'P', true}, {0x30, 'W', true}, {0x30, 'B', false},
		{0x83, 'M', true}, {0x83, 'B', true}, {0x83, 'W', false}, {0x83, 'C', false},
	}
	for _, tt := range tests {
		r := &Reader{vfp: tt.fileType == 0x30}
		if got := r.isMemoField(&Field{Type: tt.typ}); got != tt.memo {
			t.Errorf("isMemoField(%c) in 0x%02X = %v, want %v", tt.typ, tt.fileType, got, tt.memo)
		}
	}

	// a dBase B field is a binary memo: its contents are not decoded
	memo, blocks := dbt3File(cp1251("Привет"))
	data := buildDBF(0x83, []testField{{"BIN", 'B', 10, 0}}, asciiBlock(blocks[0]))
	r, err := New(bytes.NewReader(data), WithMemo(bytes.NewReader(memo), int64(len(memo))))
	if err != nil {
		t.Fatal(err)
	}
	r.Next()
	row, _ := r.Row()
	if got, err := row.MemoString(0); err != nil || got != string(cp1251("Привет")) {
		t.Errorf("MemoString() of a dBase B field = %q, %v; want raw bytes", got, err)
	}
}
