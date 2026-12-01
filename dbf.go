// Package dbf provides functionality for reading DBF (dBase, FoxPro, Visual FoxPro) files.
//
// The package supports various DBF file formats and encodings, with automatic
// encoding detection based on Language Driver ID when available.
//
// Basic usage:
//
//	reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP866())
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer reader.Close()
//
//	records, err := reader.ReadAll()
//	if err != nil {
//		log.Fatal(err)
//	}
//
// For large files, use streaming to avoid loading everything into memory:
//
//	for reader.Next() {
//		record, err := reader.Read()
//		if err != nil {
//			log.Fatal(err)
//		}
//		// process record
//	}
//
// For the highest throughput, use Row: it decodes only the fields asked for,
// straight from the record bytes, without building a map:
//
//	name, sum := reader.FieldIndex("NAME"), reader.FieldIndex("SUM")
//	for reader.Next() {
//		row, err := reader.Row()
//		if err != nil {
//			log.Fatal(err)
//		}
//		n, err := row.String(name)
//		...
//		s, err := row.Float64(sum)
//		...
//	}
package dbf

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
)

// Sentinel errors returned by the library.
var (
	ErrInvalidFileType     = errors.New("invalid file type")
	ErrInvalidHeaderSize   = errors.New("invalid header size")
	ErrInvalidRecordSize   = errors.New("invalid record size")
	ErrUnknownEncoding     = errors.New("unable to determine encoding")
	ErrInvalidTerminator   = errors.New("invalid field descriptor terminator")
	ErrFieldOutOfBounds    = errors.New("field exceeds record bounds")
	ErrReadBeforeNext      = errors.New("Read called before Next")
	ErrRecordSizeMismatch  = errors.New("record size mismatch")
	ErrUnsupportedType     = errors.New("unsupported field type")
	ErrInvalidDeletionFlag = errors.New("invalid deletion flag")
	ErrInvalidFieldName    = errors.New("invalid field name")
	ErrNull                = errors.New("null or blank value")
	ErrNoRandomAccess      = errors.New("input does not support random access")
	ErrRecordOutOfRange    = errors.New("record index out of range")
	ErrFieldIndex          = errors.New("field index out of range")
)

// FileType represents the type of DBF file format.
type FileType byte

// String returns a human-readable description of the file type.
func (ft FileType) String() string {
	switch ft {
	case FoxBASE:
		return "FoxBASE"
	case FoxBASEPlusNoMemo:
		return "FoxBASE+/Dbase III plus, no memo"
	case dBASEIVNoMemo:
		return "dBASE IV, no memo"
	case dBASEVNoMemo:
		return "dBASE 5, no memo"
	case VisualObjects:
		return "Visual Objects 1.0"
	case VisualFoxPro:
		return "Visual FoxPro"
	case VisualFoxProAI:
		return "Visual FoxPro, autoincrement enabled"
	case VisualFoxProVarchar:
		return "Visual FoxPro with field type Varchar or Varbinary"
	case dBASEIVTF:
		return "dBASE IV SQL table files, no memo"
	case dBASEIVSF:
		return "dBASE IV SQL system files, no memo"
	case dBASEIVMemo2:
		return "dBASE IV with memo"
	case FoxBASEPlusMemo:
		return "FoxBASE+/dBASE III PLUS, with memo"
	case VisualObjectsMemo:
		return "Visual Objects 1.0 with memo"
	case dBASEIVMemo:
		return "dBASE IV with memo"
	case dBASEIVSQL:
		return "dBASE IV with SQL table"
	case dBASEIVTFMemo:
		return "dBASE IV SQL table files with memo"
	case HiPerSix:
		return "HiPer-Six format with SMT memo file"
	case FoxPro2:
		return "FoxPro 2.x (or earlier) with memo"
	case FoxBASE2:
		return "FoxBASE"
	default:
		return fmt.Sprintf("Unknown (0x%02X)", byte(ft))
	}
}

// Supported DBF file type constants.
const (
	FoxBASE             FileType = 0x02
	FoxBASEPlusNoMemo   FileType = 0x03
	dBASEIVNoMemo       FileType = 0x04
	dBASEVNoMemo        FileType = 0x05
	VisualObjects       FileType = 0x07
	VisualFoxPro        FileType = 0x30
	VisualFoxProAI      FileType = 0x31
	VisualFoxProVarchar FileType = 0x32
	dBASEIVTF           FileType = 0x43
	dBASEIVSF           FileType = 0x63
	dBASEIVMemo2        FileType = 0x7B
	FoxBASEPlusMemo     FileType = 0x83
	VisualObjectsMemo   FileType = 0x87
	dBASEIVMemo         FileType = 0x8B
	dBASEIVSQL          FileType = 0x8E
	dBASEIVTFMemo       FileType = 0xCB
	HiPerSix            FileType = 0xE5
	FoxPro2             FileType = 0xF5
	FoxBASE2            FileType = 0xFB
)

const (
	metadataLength uint16 = 32 // size of DBF file header in bytes
	fieldLength    uint16 = 32 // size of field descriptor in bytes
)

// Field represents a single field definition in a DBF table.
type Field struct {
	Name          string // field name (max 11 characters)
	Type          byte   // field type (C=Character, N=Numeric, D=Date, L=Logical, M=Memo, F=Float, ...)
	MemoryAddress uint32 // memory address (reserved, not used in file-based DBF)
	Length        uint16 // field length in bytes; uint16 to support VFP character fields > 255 bytes
	DecimalCount  byte   // number of decimal places (for numeric fields)
	Flags         byte   // Visual FoxPro field flags (0x01 system, 0x02 nullable, 0x04 binary); 0 for other formats
}

// Visual FoxPro field flags (byte 18 of the field descriptor).
const (
	flagSystem   byte = 0x01 // hidden system column, e.g. _NullFlags
	flagNullable byte = 0x02 // column can store null values
	flagBinary   byte = 0x04 // binary column (Character, Varchar and Memo only)
)

// julianDayUnixEpoch is the Julian day number of 1970-01-01.
const julianDayUnixEpoch = 2440588

// TypeString returns a human-readable description of the field type.
func (f Field) TypeString() string {
	switch f.Type {
	case 'C':
		return "Character"
	case 'N':
		return "Numeric"
	case 'D':
		return "Date"
	case 'L':
		return "Logical"
	case 'M':
		return "Memo"
	case 'F':
		return "Float"
	case 'I':
		return "Integer"
	case 'B':
		return "Double"
	case 'Y':
		return "Currency"
	case 'T':
		return "DateTime"
	case 'G':
		return "General"
	case 'P':
		return "Picture"
	case 'V':
		return "Varchar"
	case 'Q':
		return "Varbinary"
	case 'W':
		return "Blob"
	case '0':
		return "Null flags"
	default:
		return fmt.Sprintf("Unknown (%c)", f.Type)
	}
}

// Reader provides methods for reading DBF files.
// It supports both streaming (Next/Read) and batch (ReadAll) reading modes.
//
// Reader is not safe for concurrent use.
type Reader struct {
	fileType          FileType
	lastUpdate        time.Time
	recordsCount      uint32
	headerBytesNumber uint16
	recordBytesNumber uint16
	fields            []Field
	index             map[string]int // field position by name
	offsets           []int          // per-field offset within a record
	fieldBits         []fieldBits    // per-field positions in the VFP _NullFlags bitmap
	nullFlagsStart    int            // offset of the VFP _NullFlags field within a record
	nullFlagsEnd      int            // end offset of the _NullFlags field; 0 if the table has none
	vfp               bool           // Visual FoxPro table

	decoder       *encoding.Decoder
	charmap       *charmap.Charmap // set when the encoding is a known single-byte code page
	text          *textTable       // lookup-table decoder built from charmap; nil otherwise
	decoderMu     *sync.Mutex      // serializes decoder use, which is shared with Range readers
	strict        bool
	skipDeleted   bool
	plans         *sync.Map     // struct scan plans by reflect.Type, shared with Range readers
	memo          *memoFile     // memo file; nil if there is none
	memoFile      *os.File      // memo file opened by NewFromFile, closed by Close
	memoBuf       []byte        // reusable buffer for memo values
	bufferSize    int           // target size of the record chunk read at once
	reader        *bufio.Reader // header input
	src           io.Reader     // record input: reader, or a section of ra
	ra            io.ReaderAt   // random access to the input; nil if unsupported
	base          int64         // offset of the table within ra
	currentRecord uint32        // number of records consumed from the input by Next()
	limit         uint32        // index after the last record this Reader returns
	chunk         []byte        // records read from src at once
	chunkPos      int           // offset of the next record in chunk
	chunkEnd      int           // length of the complete records in chunk
	chunkErr      error         // read error to report after the records in chunk
	loaded        bool          // the last Next() loaded a record into buf
	pending       bool          // Next() loaded a record into buf that Read() has not yet returned
	buf           []byte        // raw bytes of the record loaded by Next(), within chunk
	scratch       []byte        // reusable buffer for decoding field values
	err           error         // last error during reading

	file *os.File
}

// Option is a functional option for configuring a Reader.
type Option func(*Reader)

// WithDecoder sets a custom text encoding decoder for reading character fields.
// This is the most flexible option, allowing any encoding.Decoder to be used.
// A nil decoder is ignored; pass WithEncoding or WithCP* to set encoding explicitly.
//
// Errors returned by the decoder are not hidden: a failure on a field name
// is returned by New, and a failure on a field value by Read (and Err).
//
// Prefer WithEncoding for single-byte code pages: it lets the reader use a
// much faster lookup-table decoder.
func WithDecoder(decoder *encoding.Decoder) Option {
	return func(r *Reader) {
		if decoder != nil {
			r.decoder = decoder
			r.charmap = nil
		}
	}
}

// WithEncoding sets the text encoding using a charmap.Charmap.
// A nil charmap is ignored.
func WithEncoding(cm *charmap.Charmap) Option {
	return func(r *Reader) {
		if cm != nil {
			r.decoder = cm.NewDecoder()
			r.charmap = cm
		}
	}
}

// WithCP866 sets the encoding to Code Page 866 (Russian MS-DOS).
// This is commonly used for Russian DBF files created in DOS.
func WithCP866() Option {
	return WithEncoding(charmap.CodePage866)
}

// WithCP1251 sets the encoding to Windows-1251 (Russian Windows).
// This is commonly used for Russian DBF files created in Windows.
func WithCP1251() Option {
	return WithEncoding(charmap.Windows1251)
}

// WithCP1252 sets the encoding to Windows-1252 (Western European).
// This is the default Windows encoding for Western European languages.
func WithCP1252() Option {
	return WithEncoding(charmap.Windows1252)
}

// defaultBufferSize is the default amount of record data read at once.
const defaultBufferSize = 1 << 20

// maxBufferSize caps WithBufferSize.
const maxBufferSize = 1 << 30

// WithBufferSize sets how many bytes of records Next reads from the input at
// once (rounded down to whole records, at least one). The default is 1 MiB,
// the maximum 1 GiB. Values <= 0 are ignored.
func WithBufferSize(n int) Option {
	return func(r *Reader) {
		if n > 0 {
			r.bufferSize = min(n, maxBufferSize)
		}
	}
}

// WithSkipDeleted makes Next skip records marked as deleted, so they are not
// returned by Read, Row, ReadAll, the iterators or ReadParallel.
func WithSkipDeleted() Option {
	return func(r *Reader) {
		r.skipDeleted = true
	}
}

// WithStrict enables strict validation of record data. Currently a record
// whose deletion flag is neither ' ' (0x20) nor '*' (0x2A) stops reading
// with ErrInvalidDeletionFlag. By default any byte other than '*' marks
// an active record.
func WithStrict() Option {
	return func(r *Reader) {
		r.strict = true
	}
}

// New creates a new DBF Reader from an io.Reader, starting at its current position.
//
// If r also implements io.ReaderAt and io.Seeker (as *os.File, *bytes.Reader
// and *io.SectionReader do), the Reader supports random access: SeekRecord, Range,
// Split and ReadParallel. Otherwise those return ErrNoRandomAccess.
//
// If no encoding is specified via options, the reader will attempt to
// auto-detect the encoding from the Language Driver ID byte in the DBF header.
// If auto-detection fails, an error is returned.
//
// Example:
//
//	file, _ := os.Open("data.dbf")
//	reader, err := dbf.New(file, dbf.WithCP866())
func New(r io.Reader, opts ...Option) (*Reader, error) {
	if r == nil {
		return nil, errors.New("dbf: nil reader")
	}
	reader := &Reader{
		reader:     bufio.NewReader(r),
		bufferSize: defaultBufferSize,
		decoderMu:  new(sync.Mutex),
		plans:      new(sync.Map),
	}
	reader.src = reader.reader
	if ra, ok := r.(io.ReaderAt); ok {
		if s, ok := r.(io.Seeker); ok {
			if pos, err := s.Seek(0, io.SeekCurrent); err == nil {
				reader.ra, reader.base = ra, pos
			}
		}
	}

	// apply options
	for _, opt := range opts {
		if opt != nil {
			opt(reader)
		}
	}

	// read file metadata (header)
	if err := reader.readMetadata(); err != nil {
		return nil, fmt.Errorf("read metadata: %w", err)
	}

	// ensure we have an encoding
	if reader.decoder == nil {
		return nil, fmt.Errorf("%w: please specify encoding explicitly using WithCP866(), WithCP1251() or WithEncoding()", ErrUnknownEncoding)
	}

	// read field descriptors
	if err := reader.readFields(); err != nil {
		return nil, fmt.Errorf("read fields: %w", err)
	}

	if reader.charmap != nil {
		reader.text = newTextTable(reader.charmap)
	}
	reader.limit = reader.recordsCount

	if reader.memo != nil {
		if err := reader.memo.init(reader.fileType); err != nil {
			return nil, fmt.Errorf("read memo file: %w", err)
		}
	}

	return reader, nil
}

// NewFromFile creates a new DBF Reader from a file path.
// This is a convenience wrapper around New() for file-based reading.
//
// If the table has memo fields and WithMemo is not given, the memo file with
// the same name and a .fpt or .dbt extension (in any case) is opened too. A
// missing memo file is not an error; reading a memo value returns ErrNoMemo.
//
// Example:
//
//	reader, err := dbf.NewFromFile("data.dbf", dbf.WithCP866())
func NewFromFile(path string, opts ...Option) (*Reader, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open file: %w", err)
	}

	reader, err := New(file, opts...)
	if err != nil {
		_ = file.Close()
		return nil, err
	}

	reader.file = file
	if reader.memo == nil && reader.hasMemoFields() {
		if err := reader.openSiblingMemo(path); err != nil {
			_ = reader.Close()
			return nil, err
		}
	}
	return reader, nil
}

// fieldBits holds a field's bit positions in the VFP _NullFlags bitmap;
// -1 means the field has no such bit.
type fieldBits struct {
	varLength int // set when a Varchar/Varbinary value is shorter than the field
	null      int // set when the value is null
}

// FileType returns the DBF file type identifier.
func (r *Reader) FileType() FileType {
	return r.fileType
}

// LastUpdate returns the date when the DBF file was last modified.
func (r *Reader) LastUpdate() time.Time {
	return r.lastUpdate
}

// RecordsCount returns the total number of records in the DBF file,
// including deleted records.
func (r *Reader) RecordsCount() uint32 {
	return r.recordsCount
}

// Fields returns a copy of the field definitions for the DBF table.
// Modifying the returned slice does not affect the Reader.
func (r *Reader) Fields() []Field {
	return slices.Clone(r.fields)
}

// FieldsCount returns the number of fields in the DBF table.
func (r *Reader) FieldsCount() int {
	return len(r.fields)
}

// FieldIndex returns the position of the named field in Fields, for use
// with Row methods, or -1 if there is no such field.
func (r *Reader) FieldIndex(name string) int {
	if i, ok := r.index[name]; ok {
		return i
	}
	return -1
}

// readMetadata reads and parses the 32-byte DBF file header.
func (r *Reader) readMetadata() error {
	// read file type (1 byte)
	b, err := r.reader.ReadByte()
	if err != nil {
		return fmt.Errorf("read file type: %w", err)
	}

	fileType := FileType(b)
	if fileType == 0x8C {
		return fmt.Errorf("%w: 0x8C, dBase 7 (level 7) tables are not supported", ErrInvalidFileType)
	}
	if !isValidFileType(fileType) {
		return fmt.Errorf("%w: 0x%02X", ErrInvalidFileType, b)
	}
	r.fileType = fileType
	r.vfp = fileType == VisualFoxPro || fileType == VisualFoxProAI || fileType == VisualFoxProVarchar

	// read last update date (3 bytes: YY MM DD)
	dateBytes := make([]byte, 3)
	if _, err := io.ReadFull(r.reader, dateBytes); err != nil {
		return fmt.Errorf("read last update date: %w", err)
	}

	// dBase stores year as offset from 1900; valid range is 1900–2155
	r.lastUpdate = time.Date(
		int(dateBytes[0])+1900,
		time.Month(dateBytes[1]),
		int(dateBytes[2]),
		0, 0, 0, 0,
		time.UTC,
	)

	// read record count (4 bytes, little-endian)
	recordsBytes := make([]byte, 4)
	if _, err := io.ReadFull(r.reader, recordsBytes); err != nil {
		return fmt.Errorf("read records count: %w", err)
	}
	r.recordsCount = binary.LittleEndian.Uint32(recordsBytes)

	// read header size (2 bytes, little-endian)
	headerBytes := make([]byte, 2)
	if _, err := io.ReadFull(r.reader, headerBytes); err != nil {
		return fmt.Errorf("read header size: %w", err)
	}
	r.headerBytesNumber = binary.LittleEndian.Uint16(headerBytes)
	// the header must hold at least the metadata and the 0x0D terminator
	if r.headerBytesNumber < metadataLength+1 {
		return fmt.Errorf("%w: %d (must be >= %d)", ErrInvalidHeaderSize, r.headerBytesNumber, metadataLength+1)
	}

	// read record size (2 bytes, little-endian)
	recordBytes := make([]byte, 2)
	if _, err := io.ReadFull(r.reader, recordBytes); err != nil {
		return fmt.Errorf("read record size: %w", err)
	}
	r.recordBytesNumber = binary.LittleEndian.Uint16(recordBytes)
	if r.recordBytesNumber == 0 {
		return fmt.Errorf("%w: 0", ErrInvalidRecordSize)
	}

	// read reserved bytes (20 bytes)
	reserved := make([]byte, 20)
	if _, err := io.ReadFull(r.reader, reserved); err != nil {
		return fmt.Errorf("read reserved bytes: %w", err)
	}

	// byte 29 (index 17) contains the Language Driver ID
	// try to auto-detect encoding if not explicitly set
	if r.decoder == nil {
		if enc := encodingByLDID(reserved[17]); enc != nil {
			r.decoder = enc.NewDecoder()
			// single-byte code pages get the fast lookup-table decoder
			r.charmap, _ = enc.(*charmap.Charmap)
		}
	}

	return nil
}

// readFields reads field descriptors until the 0x0D terminator, then skips
// any remaining header padding so the reader is positioned at the first record.
// Descriptors and the terminator must fit within the declared header size.
func (r *Reader) readFields() error {
	headerSize := int(r.headerBytesNumber)
	consumed := int(metadataLength)

	// header size gives an upper bound on the number of descriptors
	r.fields = make([]Field, 0, (headerSize-consumed-1)/int(fieldLength))
	r.index = make(map[string]int)

	// readMetadata guarantees room for the terminator, and each descriptor is
	// accepted only if the terminator still fits after it, so consumed < headerSize
	for {
		b, err := r.reader.ReadByte()
		if err != nil {
			return fmt.Errorf("read field or terminator: %w", err)
		}
		if b == 0x0D {
			consumed++
			break
		}
		// the descriptor and the terminator after it must fit within the header
		if consumed+int(fieldLength) >= headerSize {
			return fmt.Errorf("%w: field descriptor at offset %d exceeds %d-byte header", ErrInvalidTerminator, consumed, headerSize)
		}
		if err := r.reader.UnreadByte(); err != nil {
			return fmt.Errorf("unread byte: %w", err)
		}

		field, err := r.readField()
		if err != nil {
			return fmt.Errorf("read field %d: %w", len(r.fields), err)
		}
		// dBase 7 (level 7) also uses version 4, but puts a 32-byte language
		// driver name where the first descriptor would be, so its type byte is 0
		if r.fileType == dBASEIVNoMemo && len(r.fields) == 0 && field.Type == 0 {
			return fmt.Errorf("%w: dBase 7 (level 7) tables are not supported", ErrInvalidFileType)
		}
		// Record.Data is keyed by name, so names must be non-empty and unique
		if field.Name == "" {
			return fmt.Errorf("%w: field %d has an empty name", ErrInvalidFieldName, len(r.fields))
		}
		if i, ok := r.index[field.Name]; ok {
			return fmt.Errorf("%w: field %d duplicates name %q of field %d", ErrInvalidFieldName, len(r.fields), field.Name, i)
		}
		r.index[field.Name] = len(r.fields)
		r.fields = append(r.fields, field)
		consumed += int(fieldLength)
	}

	// skip any padding between terminator and start of record data
	// (e.g. Visual FoxPro backlink area or other extensions)
	if skip := headerSize - consumed; skip > 0 {
		if _, err := io.CopyN(io.Discard, r.reader, int64(skip)); err != nil {
			return fmt.Errorf("skip header padding: %w", err)
		}
	}

	// validate that declared field lengths are consistent with record size
	total := recordLength(r.fields, false)
	if total != uint32(r.recordBytesNumber) && !r.vfp && recordLength(r.fields, true) == uint32(r.recordBytesNumber) {
		// Clipper and Harbour store the high byte of a C field's length in the
		// decimal count to allow fields over 255 bytes
		for i := range r.fields {
			if f := &r.fields[i]; f.Type == 'C' {
				f.Length |= uint16(f.DecimalCount) << 8
				f.DecimalCount = 0
			}
		}
		total = uint32(r.recordBytesNumber)
	}
	if total != uint32(r.recordBytesNumber) {
		return fmt.Errorf("%w: fields sum to %d bytes but header declares %d", ErrRecordSizeMismatch, total, r.recordBytesNumber)
	}

	r.computeLayout()

	return nil
}

// recordLength returns the record size the fields describe, including the
// deletion flag; with clipper, C fields take the decimal count as the high
// byte of their length.
func recordLength(fields []Field, clipper bool) uint32 {
	total := uint32(1)
	for _, f := range fields {
		total += uint32(f.Length)
		if clipper && f.Type == 'C' {
			total += uint32(f.DecimalCount) << 8
		}
	}
	return total
}

// computeLayout records each field's offset within a record and maps fields
// to bits of the VFP _NullFlags bitmap. Bits are assigned in field order:
// each Varchar/Varbinary field gets a var-length bit, followed by a null bit
// if the field is nullable.
func (r *Reader) computeLayout() {
	r.offsets = make([]int, len(r.fields))
	r.fieldBits = make([]fieldBits, len(r.fields))
	bit := 0
	offset := 1 // deletion flag
	for i, f := range r.fields {
		r.offsets[i] = offset
		fb := fieldBits{varLength: -1, null: -1}
		if r.vfp {
			if f.Type == '0' {
				r.nullFlagsStart, r.nullFlagsEnd = offset, offset+int(f.Length)
			}
			if f.Type == 'V' || f.Type == 'Q' {
				fb.varLength = bit
				bit++
			}
			if f.Flags&flagNullable != 0 {
				fb.null = bit
				bit++
			}
		}
		r.fieldBits[i] = fb
		offset += int(f.Length)
	}
}

// readField reads a single 32-byte field descriptor.
func (r *Reader) readField() (Field, error) {
	fieldBytes := make([]byte, 32)
	if _, err := io.ReadFull(r.reader, fieldBytes); err != nil {
		return Field{}, fmt.Errorf("read field bytes: %w", err)
	}

	// field name (11 bytes, null-terminated)
	// the name ends at the first NUL; bytes after it may be garbage
	nameBytes := fieldBytes[0:11]
	if i := bytes.IndexByte(nameBytes, 0); i >= 0 {
		nameBytes = nameBytes[:i]
	}
	decodedName, err := r.decoder.Bytes(nameBytes)
	if err != nil {
		return Field{}, fmt.Errorf("decode name: %w", err)
	}

	fieldType := fieldBytes[11]
	var length uint16
	var decimalCount byte

	// visual FoxPro stores character field length as a little-endian uint16 in bytes 16-17.
	if fieldType == 'C' && r.vfp {
		length = binary.LittleEndian.Uint16(fieldBytes[16:18])
	} else {
		length = uint16(fieldBytes[16])
		decimalCount = fieldBytes[17]
	}

	field := Field{
		Name:          string(decodedName),
		Type:          fieldType,
		MemoryAddress: binary.LittleEndian.Uint32(fieldBytes[12:16]),
		Length:        length,
		DecimalCount:  decimalCount,
	}
	if r.vfp {
		field.Flags = fieldBytes[18]
	}

	return field, nil
}

// isValidFileType checks if the given file type is recognized.
func isValidFileType(ft FileType) bool {
	switch ft {
	case FoxBASE, FoxBASEPlusNoMemo, dBASEIVNoMemo, dBASEVNoMemo,
		VisualObjects, VisualFoxPro, VisualFoxProAI, VisualFoxProVarchar,
		dBASEIVTF, dBASEIVSF, dBASEIVMemo2, FoxBASEPlusMemo, VisualObjectsMemo,
		dBASEIVMemo, dBASEIVSQL, dBASEIVTFMemo, HiPerSix, FoxPro2, FoxBASE2:
		return true
	default:
		return false
	}
}

// ldidEncodings maps Language Driver IDs (header byte 29) to encodings, as
// written by dBase, FoxPro and Visual FoxPro. IDs whose code page has no
// golang.org/x/text implementation (737, 857, 861, 895, 620) are left out.
var ldidEncodings = map[byte]encoding.Encoding{
	// DOS code pages
	0x01: charmap.CodePage437, 0x09: charmap.CodePage437, 0x0B: charmap.CodePage437,
	0x0D: charmap.CodePage437, 0x0F: charmap.CodePage437, 0x11: charmap.CodePage437,
	0x15: charmap.CodePage437, 0x18: charmap.CodePage437, 0x19: charmap.CodePage437,
	0x1B: charmap.CodePage437,
	0x02: charmap.CodePage850, 0x0A: charmap.CodePage850, 0x0E: charmap.CodePage850,
	0x10: charmap.CodePage850, 0x12: charmap.CodePage850, 0x14: charmap.CodePage850,
	0x16: charmap.CodePage850, 0x1A: charmap.CodePage850, 0x1D: charmap.CodePage850,
	0x25: charmap.CodePage850, 0x37: charmap.CodePage850,
	0x1F: charmap.CodePage852, 0x22: charmap.CodePage852, 0x23: charmap.CodePage852,
	0x40: charmap.CodePage852, 0x64: charmap.CodePage852, 0x87: charmap.CodePage852,
	0x24: charmap.CodePage860,
	0x1C: charmap.CodePage863, 0x6C: charmap.CodePage863,
	0x08: charmap.CodePage865, 0x17: charmap.CodePage865, 0x66: charmap.CodePage865,
	0x26: charmap.CodePage866, 0x65: charmap.CodePage866,

	// Windows code pages; 0x57 ("current ANSI") is 1252 in practice, e.g. ESRI shapefiles
	0x03: charmap.Windows1252, 0x57: charmap.Windows1252, 0x58: charmap.Windows1252,
	0x59: charmap.Windows1252,
	0xC8: charmap.Windows1250,
	0xC9: charmap.Windows1251,
	0xCB: charmap.Windows1253,
	0xCA: charmap.Windows1254,
	0x7D: charmap.Windows1255,
	0x7E: charmap.Windows1256,
	0xCC: charmap.Windows1257,
	0x50: charmap.Windows874, 0x7C: charmap.Windows874,

	// Macintosh
	0x04: charmap.Macintosh,
	0x96: charmap.MacintoshCyrillic,

	// multi-byte East Asian code pages
	0x13: japanese.ShiftJIS, 0x7B: japanese.ShiftJIS,
	0x4D: simplifiedchinese.GBK, 0x7A: simplifiedchinese.GBK,
	0x4E: korean.EUCKR, 0x79: korean.EUCKR,
	0x4F: traditionalchinese.Big5, 0x78: traditionalchinese.Big5,
}

// encodingByLDID returns the encoding for a Language Driver ID, or nil if
// the ID is not recognized.
func encodingByLDID(ldid byte) encoding.Encoding {
	return ldidEncodings[ldid]
}

// String returns a string representation of the Reader for debugging.
func (r *Reader) String() string {
	return fmt.Sprintf(
		"DBF Reader:\n"+
			"  File Type: %s\n"+
			"  Last Update: %s\n"+
			"  Records Count: %d\n"+
			"  Fields Count: %d\n"+
			"  Header Size: %d bytes\n"+
			"  Record Size: %d bytes",
		r.fileType,
		r.lastUpdate.Format("2006-01-02"),
		r.recordsCount,
		len(r.fields),
		r.headerBytesNumber,
		r.recordBytesNumber,
	)
}

// Record represents a single record from the DBF file.
type Record struct {
	Deleted bool              // true if the record is marked as deleted
	Data    map[string]string // field values indexed by field name; "" for null values
	Null    map[string]bool   // true for Visual FoxPro fields holding null; nil if the record has none
}

// Next advances to the next record in the DBF file, reading its raw bytes
// from the input. It returns false when there are no more records or an
// error occurred. Use Err() to check for errors after the iteration completes.
//
// Each successful Next makes exactly one record available to Read. Calling
// Next again without Read skips the loaded record.
//
// Example:
//
//	for reader.Next() {
//		record, err := reader.Read()
//		if err != nil {
//			log.Fatal(err)
//		}
//		// process record
//	}
//	if err := reader.Err(); err != nil {
//		log.Fatal(err)
//	}
func (r *Reader) Next() bool {
	r.pending = false
	r.loaded = false
	size := int(r.recordBytesNumber)
	for {
		if r.err != nil || r.currentRecord >= r.limit {
			return false
		}
		if r.chunkPos >= r.chunkEnd && !r.fill() {
			return false
		}
		r.buf = r.chunk[r.chunkPos : r.chunkPos+size : r.chunkPos+size]
		r.chunkPos += size

		switch flag := r.buf[0]; {
		case flag == 0x1A:
			// end-of-file marker before the declared number of records
			r.err = fmt.Errorf("read record %d: end-of-file marker, header declares %d records: %w", r.currentRecord, r.recordsCount, io.ErrUnexpectedEOF)
			return false
		case r.strict && flag != 0x20 && flag != 0x2A:
			r.err = fmt.Errorf("%w: 0x%02X in record %d", ErrInvalidDeletionFlag, flag, r.currentRecord)
			return false
		}

		r.currentRecord++
		if r.skipDeleted && r.buf[0] == 0x2A {
			continue
		}
		r.loaded = true
		r.pending = true
		return true
	}
}

// fill reads the next chunk of records. Complete records before a read error
// are returned first; the error is reported when they run out.
func (r *Reader) fill() bool {
	if r.chunkErr != nil {
		r.err = r.chunkErr
		return false
	}
	size := int(r.recordBytesNumber)
	// bufferSize is at most maxBufferSize, so the product cannot overflow
	n := int(min(int64(max(r.bufferSize/size, 1)), int64(r.limit-r.currentRecord)))
	if len(r.chunk) < n*size {
		r.chunk = make([]byte, n*size)
	}
	got, err := io.ReadFull(r.src, r.chunk[:n*size])
	complete := got / size
	if err != nil {
		if err == io.EOF {
			// the input ended on a record boundary, but the header promises more records
			err = io.ErrUnexpectedEOF
		}
		r.chunkErr = fmt.Errorf("read record %d: %w", r.currentRecord+uint32(complete), err)
		if complete == 0 {
			r.err = r.chunkErr
			return false
		}
	}
	r.chunkPos, r.chunkEnd = 0, complete*size
	return true
}

// Read decodes the record loaded by the preceding successful Next() call.
// It returns ErrReadBeforeNext if there is no such record: Next() was not
// called, returned false, or its record has already been returned by Read().
//
// Each value in Record.Data is a separate string that may be kept freely.
// Row is faster when not every field is needed or a map is not wanted.
func (r *Reader) Read() (*Record, error) {
	if r.err != nil {
		return nil, r.err
	}
	if !r.pending {
		return nil, ErrReadBeforeNext
	}
	r.pending = false

	rec := r.buf
	record := &Record{
		Deleted: rec[0] == 0x2A, // '*' marks deleted records
		Data:    make(map[string]string, len(r.fields)),
	}

	for i := range r.fields {
		field := &r.fields[i]
		// hidden system columns such as _NullFlags are not returned
		if field.Flags&flagSystem != 0 {
			continue
		}

		data, null, err := r.fieldData(rec, i)
		if err != nil {
			r.err = err
			return nil, err
		}
		if null {
			record.Data[field.Name] = ""
			if record.Null == nil {
				record.Null = make(map[string]bool)
			}
			record.Null[field.Name] = true
			continue
		}

		r.scratch, err = r.appendValue(r.scratch[:0], field, data)
		if err != nil {
			r.err = fmt.Errorf("decode field %s: %w", field.Name, err)
			return nil, r.err
		}
		record.Data[field.Name] = string(r.scratch)
	}

	return record, nil
}

// maxInitialCap limits the initial ReadAll allocation so that a malicious
// records count in the header cannot cause a huge preallocation.
const maxInitialCap = 1 << 20

// bitSet reports whether bit n (LSB first) is set in flags.
// Bits outside the bitmap, including n < 0, are reported as unset.
func bitSet(flags []byte, n int) bool {
	if n < 0 || n/8 >= len(flags) {
		return false
	}
	return flags[n/8]&(1<<(n%8)) != 0
}

// ReadAll reads all remaining records from the DBF file into memory.
// If Next() has loaded a record that has not been returned by Read() yet,
// that record is included as the first element.
//
// ReadAll is meant for small files: decoded records take several times the
// file size in memory. For large files, stream with Next() and Read() or Row().
//
// Example:
//
//	records, err := reader.ReadAll()
//	if err != nil {
//		log.Fatal(err)
//	}
//	for _, record := range records {
//		fmt.Println(record.Data["NAME"])
//	}
func (r *Reader) ReadAll() ([]*Record, error) {
	capacity := min(r.recordsCount-r.currentRecord, maxInitialCap)
	if r.pending {
		capacity++
	}
	records := make([]*Record, 0, capacity)

	if r.pending {
		record, err := r.Read()
		if err != nil {
			return records, err
		}
		records = append(records, record)
	}

	for r.Next() {
		record, err := r.Read()
		if err != nil {
			return records, err
		}
		records = append(records, record)
	}

	if err := r.Err(); err != nil {
		return records, err
	}

	return records, nil
}

// Err returns any error that occurred during iteration.
// It should be called after Next() returns false to check for errors.
func (r *Reader) Err() error {
	return r.err
}

// fieldData returns the stored bytes of field i in rec, cut to the actual
// length of a shorter VFP Varchar/Varbinary value, and whether the value is
// a VFP null.
func (r *Reader) fieldData(rec []byte, i int) (data []byte, null bool, err error) {
	field := &r.fields[i]
	start := r.offsets[i]
	end := start + int(field.Length)
	if end > len(rec) {
		return nil, false, fmt.Errorf("%w: field %s (offset %d + length %d > record size %d)", ErrFieldOutOfBounds, field.Name, start, field.Length, len(rec))
	}
	data = rec[start:end]
	if !r.vfp {
		return data, false, nil
	}

	bits := r.fieldBits[i]
	nullFlags := rec[r.nullFlagsStart:r.nullFlagsEnd]
	if bitSet(nullFlags, bits.null) {
		return nil, true, nil
	}
	if bitSet(nullFlags, bits.varLength) {
		// the actual length of a shorter Varchar/Varbinary value is in the last byte
		n := -1
		if len(data) > 0 {
			n = int(data[len(data)-1])
		}
		if n < 0 || n >= len(data) {
			return nil, false, fmt.Errorf("%w: field %s var length %d exceeds field length %d", ErrFieldOutOfBounds, field.Name, n, field.Length)
		}
		data = data[:n]
	}
	return data, false, nil
}

// appendValue appends the string form of a field value, as returned in
// Record.Data, to dst. data is the field's bytes as returned by fieldData.
func (r *Reader) appendValue(dst []byte, field *Field, data []byte) ([]byte, error) {
	if r.vfp {
		switch field.Type {
		case 'I': // 32-bit little-endian integer
			v, err := vfpInt(data)
			if err != nil {
				return dst, err
			}
			return strconv.AppendInt(dst, int64(v), 10), nil

		case 'B': // 64-bit little-endian IEEE 754 double
			v, err := vfpDouble(data)
			if err != nil {
				return dst, err
			}
			return strconv.AppendFloat(dst, v, 'f', -1, 64), nil

		case 'Y': // 64-bit little-endian integer scaled by 10000
			v, err := vfpCurrency(data)
			if err != nil {
				return dst, err
			}
			return appendCurrency(dst, v), nil

		case 'T': // Julian day number and milliseconds since midnight, both 32-bit little-endian
			if len(data) != 8 {
				return dst, fmt.Errorf("datetime field length %d, want 8", len(data))
			}
			return appendDateTime(dst, int32(binary.LittleEndian.Uint32(data[:4])), int32(binary.LittleEndian.Uint32(data[4:]))), nil

		case 'M', 'G', 'P', 'W': // 32-bit little-endian block number in the memo file
			if len(data) != 4 {
				return dst, fmt.Errorf("memo field length %d, want 4", len(data))
			}
			if block := binary.LittleEndian.Uint32(data); block != 0 {
				return strconv.AppendUint(dst, uint64(block), 10), nil
			}
			return dst, nil

		case 'C': // binary character data is returned as is
			if field.Flags&flagBinary != 0 {
				return append(dst, data...), nil
			}

		case 'V': // varchar: length already resolved by fieldData, no padding to trim
			if field.Flags&flagBinary != 0 {
				return append(dst, data...), nil
			}
			return r.appendText(dst, data)

		case 'Q': // varbinary is returned as is
			return append(dst, data...), nil
		}
	}

	switch field.Type {
	case 'C': // character field: right-padded with spaces (some writers pad with NUL)
		return r.appendText(dst, trimRightPadding(data))

	case 'N', 'F', 'D', 'M', 'G', 'P', 'B':
		// numeric, float, date (YYYYMMDD) and dBase memo block numbers: ASCII only
		return append(dst, trimBlank(data)...), nil

	case 'L': // logical field (boolean)
		if v, ok := parseLogical(data); ok {
			return strconv.AppendBool(dst, v), nil
		}
		return dst, nil

	default:
		return dst, fmt.Errorf("%w: %q", ErrUnsupportedType, field.Type)
	}
}

// appendText appends data decoded to UTF-8 to dst.
func (r *Reader) appendText(dst, data []byte) ([]byte, error) {
	if r.text != nil {
		return r.text.appendDecoded(dst, data), nil
	}
	r.decoderMu.Lock()
	decoded, err := r.decoder.Bytes(data)
	r.decoderMu.Unlock()
	if err != nil {
		return dst, err
	}
	return append(dst, decoded...), nil
}

// textTable decodes a single-byte code page with a lookup table, which is
// several times faster than an encoding.Decoder and does not allocate.
type textTable struct {
	utf8 [256]uint32 // UTF-8 encoding of each byte, little-endian, zero-padded
	size [256]uint8  // length of each encoding in bytes
}

func newTextTable(cm *charmap.Charmap) *textTable {
	t := &textTable{}
	var enc [4]byte
	for b := range 256 {
		r := cm.DecodeByte(byte(b))
		clear(enc[:])
		t.size[b] = uint8(utf8.EncodeRune(enc[:], r))
		t.utf8[b] = binary.LittleEndian.Uint32(enc[:])
	}
	return t
}

// appendDecoded appends src decoded to UTF-8 to dst. Every byte is one
// unconditional 4-byte store followed by advancing by the encoding's length.
func (t *textTable) appendDecoded(dst, src []byte) []byte {
	n := len(dst)
	dst = slices.Grow(dst, len(src)*4)
	buf := dst[:cap(dst)]
	for _, c := range src {
		binary.LittleEndian.PutUint32(buf[n:], t.utf8[c])
		n += int(t.size[c])
	}
	return buf[:n]
}

// trimRightPadding removes trailing spaces and NULs.
func trimRightPadding(b []byte) []byte {
	n := len(b)
	// skip runs of eight spaces at a time: C fields are often mostly padding
	for n >= 8 && binary.LittleEndian.Uint64(b[n-8:n]) == 0x2020202020202020 {
		n -= 8
	}
	for n > 0 && (b[n-1] == ' ' || b[n-1] == 0) {
		n--
	}
	return b[:n]
}

// isBlank reports whether c is ASCII whitespace or NUL.
func isBlank(c byte) bool {
	return c == ' ' || c == 0 || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// trimBlank removes leading and trailing ASCII whitespace and NULs.
func trimBlank(b []byte) []byte {
	for len(b) > 0 && isBlank(b[0]) {
		b = b[1:]
	}
	for len(b) > 0 && isBlank(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	return b
}

// parseLogical parses an L field: T/t/Y/y is true, F/f/N/n is false;
// anything else ('?' or blank for an unset value) reports ok == false.
func parseLogical(data []byte) (v, ok bool) {
	b := trimBlank(data)
	if len(b) == 0 {
		return false, false
	}
	switch b[0] {
	case 'T', 't', 'Y', 'y':
		return true, true
	case 'F', 'f', 'N', 'n':
		return false, true
	}
	return false, false
}

func vfpInt(data []byte) (int32, error) {
	if len(data) != 4 {
		return 0, fmt.Errorf("integer field length %d, want 4", len(data))
	}
	return int32(binary.LittleEndian.Uint32(data)), nil
}

func vfpDouble(data []byte) (float64, error) {
	if len(data) != 8 {
		return 0, fmt.Errorf("double field length %d, want 8", len(data))
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(data)), nil
}

// vfpCurrency returns a VFP currency value: an integer scaled by 10000.
func vfpCurrency(data []byte) (int64, error) {
	if len(data) != 8 {
		return 0, fmt.Errorf("currency field length %d, want 8", len(data))
	}
	return int64(binary.LittleEndian.Uint64(data)), nil
}

// appendCurrency appends a VFP currency value stored as an integer scaled by 10000.
func appendCurrency(dst []byte, v int64) []byte {
	u := uint64(v)
	if v < 0 {
		dst = append(dst, '-')
		u = -u
	}
	dst = strconv.AppendUint(dst, u/10000, 10)
	frac := u % 10000
	return append(dst, '.', byte('0'+frac/1000), byte('0'+frac/100%10), byte('0'+frac/10%10), byte('0'+frac%10))
}

// appendDateTime appends a VFP datetime as "2006-01-02T15:04:05",
// rounding to the nearest second. An all-zero value appends nothing.
func appendDateTime(dst []byte, julianDay, millis int32) []byte {
	if julianDay == 0 && millis == 0 {
		return dst
	}
	seconds := (int64(julianDay)-julianDayUnixEpoch)*86400 + (int64(millis)+500)/1000
	return time.Unix(seconds, 0).UTC().AppendFormat(dst, "2006-01-02T15:04:05")
}

// Close closes the files opened by NewFromFile: the table and its memo file.
// It is a no-op for readers created with New. Close is safe to call multiple times.
func (r *Reader) Close() error {
	var errs []error
	for _, f := range []**os.File{&r.file, &r.memoFile} {
		if *f != nil {
			errs = append(errs, (*f).Close())
			*f = nil
		}
	}
	return errors.Join(errs...)
}
