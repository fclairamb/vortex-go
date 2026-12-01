package main

import (
	"math"
	"strings"
	"testing"

	vortex "github.com/fclairamb/vortex-go"
)

var whereCols = []column{
	{name: "i", typ: vortex.Int32Type()},
	{name: "u", typ: vortex.Uint8Type()},
	{name: "f", typ: vortex.Float64Type()},
	{name: "s", typ: vortex.Utf8Type()},
	{name: "b", typ: vortex.BoolType()},
	{name: "d", typ: vortex.DateType(vortex.Day)},
	{name: "t", typ: vortex.TimestampType(vortex.Millisecond, "UTC")},
	{name: "m", typ: vortex.DecimalOf(10, 2)},
	{name: "n", typ: vortex.NullType(), why: "type null is not supported"},
	{name: "bin", typ: vortex.BinaryType()},
}

func TestParseWhereOperators(t *testing.T) {
	for _, c := range []struct {
		op    string
		holds [3]bool // for a value below, equal to and above the literal
	}{
		{"=", [3]bool{false, true, false}},
		{"!=", [3]bool{true, false, true}},
		{"<", [3]bool{true, false, false}},
		{"<=", [3]bool{true, true, false}},
		{">", [3]bool{false, false, true}},
		{">=", [3]bool{false, true, true}},
	} {
		w, err := parseWhere("i "+c.op+" 10", whereCols)
		if err != nil {
			t.Fatalf("%s: %v", c.op, err)
		}
		for k, v := range []int64{9, 10, 11} {
			if got := w[0].match(v); got != c.holds[k] {
				t.Errorf("%d %s 10 = %v", v, c.op, got)
			}
		}
		if w[0].match(nil) {
			t.Errorf("a null meets i %s 10", c.op)
		}
	}
}

func TestParseWhereLiterals(t *testing.T) {
	for _, c := range []struct {
		in   string
		want any
	}{
		{"i = -5", int64(-5)},
		{"u = 200", uint64(200)},
		{"f > 1.5", 1.5},
		{"f > 2", 2.0},
		{"f < 1e3", 1000.0},
		{"s = 'it''s'", nil}, // an error: no escape in a string
		{"s = 'a b'", "a b"},
		{`s = "double"`, "double"},
		{"bin = 'raw'", "raw"},
		{"b = true", true},
		{"b != false", false},
		{"d = '2020-01-02'", int64(18263)},
		{"d = 18263", int64(18263)},
		{"t >= '2020-01-02T00:00:00Z'", int64(1577923200000)},
		{"t >= '2020-01-02 00:00:00.5'", int64(1577923200500)},
		{"t = 5", int64(5)},
		{"m = 1.5", int64(150)},
		{"m = 3", int64(300)},
		{"m = -0.25", int64(-25)},
	} {
		w, err := parseWhere(c.in, whereCols)
		if c.want == nil {
			if err == nil {
				t.Errorf("%s: no error", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if w[0].lit != c.want {
			t.Errorf("%s: literal %#v, want %#v", c.in, w[0].lit, c.want)
		}
	}
}

func TestParseWhereAnd(t *testing.T) {
	w, err := parseWhere("i >= 1 AND u < 5 And s = 'x and y' and b = true", whereCols)
	if err != nil {
		t.Fatal(err)
	}
	if len(w) != 4 || w[0].col != 0 || w[1].col != 1 || w[2].lit != "x and y" || w[3].col != 4 {
		t.Fatalf("where = %+v", w)
	}
	if w[1].text != "u < 5" {
		t.Errorf("text = %q", w[1].text)
	}
	if got := w.columns(); len(got) != 4 {
		t.Errorf("columns = %v", got)
	}
}

func TestParseWhereErrors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"zz = 1", `position 0: unknown column "zz"`},
		{"i ~ 1", `unexpected "~"`},
		{"i == 1", `unknown operator "=="`},
		{"i <> 1", `unknown operator "<>"`},
		{"i like 1", `unknown operator "like"`},
		{"i = 1 or i = 2", "position 6: `or` is not supported"},
		{"i = 1 and", "expected `column OP literal`"},
		{"", "expected `column OP literal`"},
		{"i =", "expected `column OP literal`"},
		{"i = 1 junk", `position 6: unexpected "junk"`},
		{"i = 1 and i", "expected `column OP literal`"},
		{"= 1 = 2", "expected a column name"},
		{"i = 'x'", "expected an integer"},
		{"i = 1.5", "not an integer"},
		{"i = 99999999999", "not an integer of 32 bits"},
		{"u = -1", "not an unsigned integer"},
		{"f = 'x'", "expected a number"},
		{"s = 5", "expected a quoted string"},
		{"s = 'open", "the string is not closed"},
		{"b = 1", "expected true or false"},
		{"i = true", "a boolean does not fit"},
		{"d = 'yesterday'", "not a date"},
		{"d = '2020-01-02T10:00:00Z'", "not a whole day"},
		{"d = 1.5", "not an integer"},
		{"d = true", "a boolean does not fit"},
		{"t = '2020-01-02T00:00:00.0005Z'", "finer than the unit"},
		{"t = x", "expected a quoted date or time"},
		{"m = 1.234", "does not fit a decimal of scale 2"},
		{"m = 'x'", "expected a number"},
		{"m = 1..2", "not a number"},
		{"n = 1", "type null is not supported"},
		{"f = 1e999", "not a number"},
	} {
		_, err := parseWhere(c.in, whereCols)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want %q", c.in, err, c.want)
		}
	}
}

func TestPredMayMatch(t *testing.T) {
	for _, c := range []struct {
		cond     string
		lo, hi   any
		may, why string
	}{
		{"i = 5", int64(1), int64(4), "no", "lit above"},
		{"i = 5", int64(6), int64(9), "no", "lit below"},
		{"i = 5", int64(1), int64(9), "yes", "inside"},
		{"i != 5", int64(5), int64(5), "no", "all equal"},
		{"i != 5", int64(5), int64(6), "yes", "not all equal"},
		{"i < 5", int64(5), int64(9), "no", "min at lit"},
		{"i <= 5", int64(5), int64(9), "yes", "min at lit"},
		{"i > 5", int64(1), int64(5), "no", "max at lit"},
		{"i >= 5", int64(1), int64(5), "yes", "max at lit"},
	} {
		w, err := parseWhere(c.cond, whereCols)
		if err != nil {
			t.Fatal(err)
		}
		if got := w[0].mayMatch(c.lo, c.hi); got != (c.may == "yes") {
			t.Errorf("%s in [%v, %v] (%s): %v", c.cond, c.lo, c.hi, c.why, got)
		}
	}
	// A bound that cannot be ordered rules nothing out, and a NaN only differs.
	w, _ := parseWhere("f = 1", whereCols)
	nan := math.NaN()
	if !w[0].mayMatch(nan, nan) || w[0].match(nan) {
		t.Error("NaN")
	}
	ne, _ := parseWhere("f != 1", whereCols)
	if !ne[0].match(nan) {
		t.Error("NaN is different from 1")
	}
	// A float32 cell is compared as a float.
	if !w[0].match(float32(1)) {
		t.Error("float32 1 = 1")
	}
}
