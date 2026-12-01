package dbf

import "iter"

// Rows returns an iterator over the records not yet loaded by Next. Each Row
// is valid only until the iteration advances. Like bufio.Scanner, errors end
// the iteration and are reported by Err afterwards:
//
//	for row := range reader.Rows() {
//		// use row
//	}
//	if err := reader.Err(); err != nil {
//		log.Fatal(err)
//	}
func (r *Reader) Rows() iter.Seq[Row] {
	return func(yield func(Row) bool) {
		for r.Next() {
			if !yield(Row{r: r, rec: r.buf}) {
				return
			}
		}
	}
}

// Records returns an iterator over the records not yet loaded by Next,
// decoded as by Read. The iteration stops after the first error, which is
// yielded with a nil Record.
func (r *Reader) Records() iter.Seq2[*Record, error] {
	return func(yield func(*Record, error) bool) {
		for r.Next() {
			record, err := r.Read()
			if !yield(record, err) || err != nil {
				return
			}
		}
		if err := r.Err(); err != nil {
			yield(nil, err)
		}
	}
}

// Scan returns an iterator that scans each record not yet loaded by Next into
// a new T, which must be a struct type (see Row.Scan). The iteration stops
// after the first error, which is yielded with the zero T.
//
//	for p, err := range dbf.Scan[Person](reader) {
//		if err != nil {
//			log.Fatal(err)
//		}
//		// use p
//	}
func Scan[T any](r *Reader) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for r.Next() {
			var v T
			if err := (Row{r: r, rec: r.buf}).Scan(&v); err != nil {
				var zero T
				yield(zero, err)
				return
			}
			if !yield(v, nil) {
				return
			}
		}
		if err := r.Err(); err != nil {
			var zero T
			yield(zero, err)
		}
	}
}
