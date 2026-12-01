package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	vortex "github.com/fclairamb/vortex-go"
)

// column is a column of a file, whatever the format: its name and its Vortex type.
type column struct {
	// why is the reason this column cannot be read, empty when it can.
	why  string
	name string
	typ  vortex.Type
}

// class groups the types by what the command does with their values.
type class uint8

const (
	cOther class = iota
	cBool
	cInt
	cUint
	cFloat
	cString
	cBinary
	cDate
	cTimestamp
	cDecimal
)

// classOf is the class of a type.
func classOf(t vortex.Type) class {
	switch t.Kind() {
	case vortex.Bool:
		return cBool
	case vortex.Int8, vortex.Int16, vortex.Int32, vortex.Int64:
		return cInt
	case vortex.Uint8, vortex.Uint16, vortex.Uint32, vortex.Uint64:
		return cUint
	case vortex.Float32, vortex.Float64:
		return cFloat
	case vortex.Utf8:
		return cString
	case vortex.Binary:
		return cBinary
	case vortex.Date:
		return cDate
	case vortex.Timestamp:
		return cTimestamp
	case vortex.KindDecimal:
		return cDecimal
	}
	return cOther
}

// maxDecimal is the precision up to which a decimal is held in an int64.
const maxDecimal = 18

// supported is the reason a type cannot be handled by the command, empty when it can.
func supported(t vortex.Type) string {
	c := classOf(t)
	switch {
	case c == cOther:
		return "type " + t.String() + " is not supported"
	case c == cDecimal && t.Precision() > maxDecimal:
		return fmt.Sprintf("decimal of precision %d is not supported (at most %d)", t.Precision(), maxDecimal)
	}
	return ""
}

// Normalized values: the form in which a value is compared with a literal, and with the bounds
// of a Parquet file. An int64 for the signed integers, the dates, the timestamps and the
// decimals (the unscaled value), a uint64 for the unsigned ones, a float64, a bool, and a
// string for the text and the binary.

// compareNorm orders two normalized values of the same class: -1, 0, 1, and 2 when they cannot
// be ordered (a NaN).
func compareNorm(a, b any) int {
	a, b = widen(a), widen(b)
	switch x := a.(type) {
	case int64:
		return cmpOrdered(x, b.(int64))
	case uint64:
		return cmpOrdered(x, b.(uint64))
	case float64:
		y := b.(float64)
		if math.IsNaN(x) || math.IsNaN(y) {
			return 2
		}
		return cmpOrdered(x, y)
	case string:
		return strings.Compare(x, b.(string))
	case bool:
		return cmpOrdered(btoi(x), btoi(b.(bool)))
	}
	return 2
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cmpOrdered[T int | int64 | uint64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// A cell is a value as the output prints it: nil for a null, else the normalized value
// (a float32 stays a float32).

// timeOf is the time of a date or a timestamp stored as v.
func timeOf(t vortex.Type, v int64) time.Time {
	if classOf(t) == cDate {
		return time.Unix(v*86400, 0).UTC()
	}
	per := int64(time.Second) // nanoseconds in a tick
	var ticks int64           // ticks in a second
	switch t.Unit() {
	case vortex.Second:
		ticks = 1
	case vortex.Millisecond:
		ticks = 1000
	case vortex.Microsecond:
		ticks = 1000000
	default:
		ticks = 1000000000
	}
	per /= ticks
	sec, rest := v/ticks, v%ticks
	if rest < 0 {
		sec, rest = sec-1, rest+ticks
	}
	return time.Unix(sec, rest*per).UTC()
}

// cellText prints a cell for a CSV file: an empty string for a null.
func cellText(t vortex.Type, v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case bool:
		return strconv.FormatBool(x)
	case int64:
		switch classOf(t) {
		case cDate:
			return timeOf(t, x).Format(time.DateOnly)
		case cTimestamp:
			return timeOf(t, x).Format(time.RFC3339Nano)
		case cDecimal:
			return vortex.DecimalFromInt64(x).Text(t.Scale())
		}
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case string:
		if classOf(t) == cBinary {
			return fmt.Sprintf("%x", x)
		}
		return x
	}
	return fmt.Sprint(v)
}

// cellJSON prints a cell as JSON.
func cellJSON(t vortex.Type, v any) []byte {
	out := v
	switch x := v.(type) {
	case int64:
		switch classOf(t) {
		case cDate, cTimestamp, cDecimal:
			out = cellText(t, v)
		}
	case float32:
		out = jsonFloat(float64(x), 32)
	case float64:
		out = jsonFloat(x, 64)
	case string:
		if classOf(t) == cBinary {
			out = base64.StdEncoding.EncodeToString([]byte(x))
		}
	}
	b, _ := json.Marshal(out) // a cell is a scalar, which always marshals
	return b
}

// jsonFloat is a float as JSON can hold it: a NaN or an infinity is a string.
func jsonFloat(f float64, bits int) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return strconv.FormatFloat(f, 'g', -1, bits)
	}
	return json.RawMessage(strconv.FormatFloat(f, 'g', -1, bits))
}

// jsonString is a string as JSON.
func jsonString(s string) []byte {
	b, _ := json.Marshal(s) // a string always marshals
	return b
}

// widen turns a float32 cell into a float64, which is what a literal is.
func widen(v any) any {
	if f, ok := v.(float32); ok {
		return float64(f)
	}
	return v
}
