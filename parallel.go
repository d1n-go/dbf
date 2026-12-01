package dbf

import (
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
)

// Records are fixed-size, so record i starts at a computable offset. With an
// input that supports random access (see New), a Reader can jump to any
// record and be split into independent Readers over ranges of records, which
// lets several goroutines decode one table in parallel.

// dataOffset returns the input offset of record i.
func (r *Reader) dataOffset(i uint32) int64 {
	return r.base + int64(r.headerBytesNumber) + int64(i)*int64(r.recordBytesNumber)
}

// checkRecordIndex validates a record index for SeekRecord and Range.
func (r *Reader) checkRecordIndex(i, limit int64) error {
	if r.ra == nil {
		return ErrNoRandomAccess
	}
	if i < 0 || i > limit {
		return fmt.Errorf("%w: %d not in [0, %d]", ErrRecordOutOfRange, i, limit)
	}
	return nil
}

// reposition makes Next read records [i, r.limit) from the input.
func (r *Reader) reposition(i uint32) {
	r.src = io.NewSectionReader(r.ra, r.dataOffset(i), int64(r.limit-i)*int64(r.recordBytesNumber))
	r.currentRecord = i
	r.chunkPos, r.chunkEnd, r.chunkErr = 0, 0, nil
	r.loaded, r.pending = false, false
	r.buf = nil
}

// SeekRecord positions the Reader so that the next call to Next loads record i
// (0-based); SeekRecord(RecordsCount()) moves to the end. It clears a previous
// error, so reading can resume after a record that failed to decode.
//
// It returns ErrNoRandomAccess if the input does not support random access,
// and ErrRecordOutOfRange for an index outside the records this Reader
// returns.
func (r *Reader) SeekRecord(i int64) error {
	if err := r.checkRecordIndex(i, int64(r.limit)); err != nil {
		return err
	}
	r.reposition(uint32(i))
	r.err = nil
	return nil
}

// Range returns a new Reader over records [start, end) that shares this
// Reader's input and field definitions but has its own position and buffers.
// Readers returned by Range may be used concurrently with each other and with
// this Reader, provided the input's ReadAt is safe for concurrent use (it is
// for *os.File and *bytes.Reader).
//
// The new Reader does not own the input: Close on it is a no-op, and it stops
// working when this Reader is closed. Its RecordsCount still reports the
// whole table.
func (r *Reader) Range(start, end int64) (*Reader, error) {
	if err := r.checkRecordIndex(end, int64(r.recordsCount)); err != nil {
		return nil, err
	}
	if err := r.checkRecordIndex(start, end); err != nil {
		return nil, err
	}
	c := &Reader{
		fileType:          r.fileType,
		lastUpdate:        r.lastUpdate,
		recordsCount:      r.recordsCount,
		headerBytesNumber: r.headerBytesNumber,
		recordBytesNumber: r.recordBytesNumber,
		fields:            r.fields,
		index:             r.index,
		offsets:           r.offsets,
		fieldBits:         r.fieldBits,
		nullFlagsStart:    r.nullFlagsStart,
		nullFlagsEnd:      r.nullFlagsEnd,
		vfp:               r.vfp,
		decoder:           r.decoder,
		charmap:           r.charmap,
		text:              r.text,
		decoderMu:         r.decoderMu,
		strict:            r.strict,
		skipDeleted:       r.skipDeleted,
		plans:             r.plans,
		memo:              r.memo,
		bufferSize:        r.bufferSize,
		ra:                r.ra,
		base:              r.base,
		limit:             uint32(end),
	}
	c.reposition(uint32(start))
	return c, nil
}

// Split divides the records this Reader has not yet loaded with Next into n
// consecutive ranges of nearly equal size and returns a Reader for each (see
// Range). It returns fewer Readers when there are fewer than n records left,
// and one empty Reader when there are none. This Reader is not moved.
func (r *Reader) Split(n int) ([]*Reader, error) {
	if r.ra == nil {
		return nil, ErrNoRandomAccess
	}
	start, end := int64(r.currentRecord), int64(r.limit)
	n = int(max(min(int64(n), end-start), 1))
	parts := make([]*Reader, n)
	for k := range n {
		lo := start + (end-start)*int64(k)/int64(n)
		hi := start + (end-start)*int64(k+1)/int64(n)
		p, err := r.Range(lo, hi)
		if err != nil {
			return nil, err
		}
		parts[k] = p
	}
	return parts, nil
}

// ReadParallel reads the records this Reader has not yet loaded with Next,
// using the given number of goroutines (GOMAXPROCS if workers <= 0), and calls
// fn for each record. Each worker reads a consecutive range of records, so fn
// sees records in order within a worker but not across workers; worker is the
// worker's index in [0, workers) and may be used to keep per-worker state
// without locking. The Row is valid only during the call.
//
// Reading stops at the first error returned by fn or by reading, and that
// error is returned. If fn panics, the other workers stop and ReadParallel
// panics with the same value in the calling goroutine, where it can be
// recovered. Afterwards this Reader is at the end of its records.
func (r *Reader) ReadParallel(workers int, fn func(worker int, row Row) error) error {
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	parts, err := r.Split(workers)
	if err != nil {
		return err
	}
	if r.err == nil {
		r.reposition(r.limit)
	}

	var (
		wg         sync.WaitGroup
		stop       atomic.Bool
		errOnce    sync.Once
		firstErr   error
		panicOnce  sync.Once
		panicked   bool
		panicValue any
	)
	fail := func(err error) {
		errOnce.Do(func() { firstErr = err })
		stop.Store(true)
	}
	for w, p := range parts {
		wg.Go(func() {
			defer func() {
				// a panic in a worker goroutine could not be recovered by the
				// caller; hand it over to the calling goroutine instead
				if v := recover(); v != nil {
					panicOnce.Do(func() { panicked, panicValue = true, v })
					stop.Store(true)
				}
			}()
			for !stop.Load() && p.Next() {
				row, err := p.Row()
				if err == nil {
					err = fn(w, row)
				}
				if err != nil {
					fail(err)
					return
				}
			}
			if err := p.Err(); err != nil {
				fail(err)
			}
		})
	}
	wg.Wait()
	if panicked {
		panic(panicValue)
	}
	return firstErr
}
