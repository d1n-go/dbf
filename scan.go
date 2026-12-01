package dbf

import (
	"encoding"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// ErrScan reports a struct that Row.Scan cannot fill: a target that is not a
// pointer to a struct, a tagged field missing from the table, or a Go field
// type that is not supported.
var ErrScan = errors.New("cannot scan into struct")

// Scan copies the record into the struct pointed to by dst.
//
// Exported struct fields are matched to table fields by the tag `dbf:"NAME"`
// (exact name), or without a tag by the Go field name ignoring case. A tagged
// field that is not in the table is an error; an untagged one is left alone.
// The tag `dbf:"-"` skips a field. Embedded structs are not flattened.
//
// Supported Go types, including named types based on them:
//
//   - string, []byte: the value as returned by Row.String; for memo fields,
//     the memo contents (Row.MemoString, Row.Memo)
//   - bool: Row.Bool
//   - int and uint types: Row.Int64, with an overflow check
//   - float32, float64: Row.Float64
//   - time.Time: Row.Time
//   - types whose pointer implements encoding.TextUnmarshaler: Row.String
//   - pointers to any of these
//
// A blank value or a VFP null (see ErrNull) sets a pointer field to nil and
// any other field to its zero value; an empty text value counts as blank for
// TextUnmarshaler types. How a struct type maps to the table is worked out
// once per Reader and cached, so scanning costs little more than calling the
// accessors directly.
func (row Row) Scan(dst any) error {
	if row.r == nil {
		return ErrReadBeforeNext
	}
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("%w: need a non-nil pointer to a struct, got %T", ErrScan, dst)
	}
	plan, err := row.r.scanPlan(v.Elem().Type())
	if err != nil {
		return err
	}
	v = v.Elem()
	for _, f := range plan {
		if err := f.set(row, f.column, v.Field(f.index)); err != nil {
			return fmt.Errorf("scan field %s into %s: %w", row.r.fields[f.column].Name, f.goName, err)
		}
	}
	return nil
}

// scanField maps a struct field to a table field.
type scanField struct {
	index  int    // struct field index
	column int    // table field index
	goName string // struct field name, for errors
	set    setter
}

// setter stores table field column of row into v. A base setter returns
// ErrNull, unwrapped and without touching v, for a blank or null value.
type setter func(row Row, column int, v reflect.Value) error

// scanPlan returns the cached mapping of struct type t to the table.
func (r *Reader) scanPlan(t reflect.Type) ([]scanField, error) {
	if plan, ok := r.plans.Load(t); ok {
		return plan.([]scanField), nil
	}
	plan, err := r.buildScanPlan(t)
	if err != nil {
		return nil, err
	}
	r.plans.Store(t, plan)
	return plan, nil
}

func (r *Reader) buildScanPlan(t reflect.Type) ([]scanField, error) {
	var plan []scanField
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("dbf")
		if !sf.IsExported() || tag == "-" || (sf.Anonymous && tag == "") {
			continue
		}
		column := r.columnFor(sf.Name, tag)
		if column < 0 {
			if tag != "" {
				return nil, fmt.Errorf("%w: %s.%s: no field %q in the table", ErrScan, t.Name(), sf.Name, tag)
			}
			continue
		}
		set, err := setterFor(sf.Type)
		if err != nil {
			return nil, fmt.Errorf("%w: %s.%s: %w", ErrScan, t.Name(), sf.Name, err)
		}
		plan = append(plan, scanField{index: i, column: column, goName: sf.Name, set: set})
	}
	return plan, nil
}

// columnFor returns the table field for a struct field: the tagged name
// exactly, else the Go name ignoring case; -1 if there is none.
func (r *Reader) columnFor(goName, tag string) int {
	if tag != "" {
		return r.FieldIndex(tag)
	}
	for i, f := range r.fields {
		if f.Flags&flagSystem == 0 && strings.EqualFold(f.Name, goName) {
			return i
		}
	}
	return -1
}

var (
	timeType            = reflect.TypeFor[time.Time]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// setterFor returns a setter for a struct field of type t that turns blank
// values into nil or the zero value.
func setterFor(t reflect.Type) (setter, error) {
	if t.Kind() == reflect.Pointer {
		base, err := baseSetter(t.Elem())
		if err != nil {
			return nil, err
		}
		return func(row Row, column int, v reflect.Value) error {
			elem := reflect.New(t.Elem())
			err := base(row, column, elem.Elem())
			if errors.Is(err, ErrNull) {
				v.SetZero()
				return nil
			}
			if err != nil {
				return err
			}
			v.Set(elem)
			return nil
		}, nil
	}
	base, err := baseSetter(t)
	if err != nil {
		return nil, err
	}
	return func(row Row, column int, v reflect.Value) error {
		err := base(row, column, v)
		if errors.Is(err, ErrNull) {
			v.SetZero()
			return nil
		}
		return err
	}, nil
}

// baseSetter returns a setter for a non-pointer type t.
func baseSetter(t reflect.Type) (setter, error) {
	switch {
	case t == timeType:
		return setTime, nil
	case reflect.PointerTo(t).Implements(textUnmarshalerType):
		return setText, nil
	}
	switch t.Kind() {
	case reflect.String:
		return setString, nil
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return setBytes, nil
		}
	case reflect.Bool:
		return setBool, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return setInt, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return setUint, nil
	case reflect.Float32, reflect.Float64:
		return setFloat, nil
	}
	return nil, fmt.Errorf("unsupported type %s", t)
}

func setTime(row Row, column int, v reflect.Value) error {
	t, err := row.Time(column)
	if err != nil {
		return err
	}
	// through a pointer: v.Set(reflect.ValueOf(t)) would allocate
	*v.Addr().Interface().(*time.Time) = t
	return nil
}

// scanText returns field column as text: the contents of a memo field, or
// the value as returned by Row.String; ErrNull for a VFP null.
func (row Row) scanText(column int) (string, error) {
	if row.r.isMemoField(&row.r.fields[column]) {
		return row.MemoString(column)
	}
	if row.IsNull(column) {
		return "", ErrNull
	}
	return row.String(column)
}

func setText(row Row, column int, v reflect.Value) error {
	s, err := row.scanText(column)
	if err != nil {
		return err
	}
	if s == "" {
		return ErrNull
	}
	return v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
}

func setString(row Row, column int, v reflect.Value) error {
	s, err := row.scanText(column)
	if err != nil {
		return err
	}
	v.SetString(s)
	return nil
}

func setBytes(row Row, column int, v reflect.Value) error {
	if row.r.isMemoField(&row.r.fields[column]) {
		b, err := row.Memo(column)
		if err != nil {
			return err
		}
		v.SetBytes(b)
		return nil
	}
	if row.IsNull(column) {
		return ErrNull
	}
	b, err := row.AppendString(nil, column)
	if err != nil {
		return err
	}
	v.SetBytes(b)
	return nil
}

func setBool(row Row, column int, v reflect.Value) error {
	b, err := row.Bool(column)
	if err != nil {
		return err
	}
	v.SetBool(b)
	return nil
}

func setInt(row Row, column int, v reflect.Value) error {
	n, err := row.Int64(column)
	if err != nil {
		return err
	}
	if v.OverflowInt(n) {
		return fmt.Errorf("%d overflows %s", n, v.Type())
	}
	v.SetInt(n)
	return nil
}

func setUint(row Row, column int, v reflect.Value) error {
	n, err := row.Int64(column)
	if err != nil {
		return err
	}
	if n < 0 || v.OverflowUint(uint64(n)) {
		return fmt.Errorf("%d overflows %s", n, v.Type())
	}
	v.SetUint(uint64(n))
	return nil
}

func setFloat(row Row, column int, v reflect.Value) error {
	f, err := row.Float64(column)
	if err != nil {
		return err
	}
	if v.OverflowFloat(f) {
		return fmt.Errorf("%g overflows %s", f, v.Type())
	}
	v.SetFloat(f)
	return nil
}
