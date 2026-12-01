package main

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	vortex "github.com/fclairamb/vortex-go"
)

// pred is a condition of a --where: column OP literal.
type pred struct {
	lit  any    // the literal, normalized (see types.go)
	op   string // = != < <= > >=
	text string // the condition as it was written
	col  int    // the index of the column in the schema
}

// where is a filter: every predicate must hold.
type where []pred

// token kinds of the --where syntax.
const (
	tEOF = iota
	tIdent
	tOp
	tNumber
	tString
)

type token struct {
	text string // an identifier, an operator or a number as written, a string unquoted
	pos  int    // the byte of the input it starts at
	kind int
}

// lex cuts the input in tokens.
func lex(in string) ([]token, error) {
	var out []token
	for i := 0; i < len(in); {
		c := rune(in[i])
		if unicode.IsSpace(c) {
			i++
			continue
		}
		t, next, err := lexOne(in, i)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
		i = next
	}
	return append(out, token{kind: tEOF, pos: len(in)}), nil
}

// lexOne reads the token that starts at i, and returns where the next one starts.
func lexOne(in string, i int) (token, int, error) {
	c := rune(in[i])
	switch {
	case c == '\'' || c == '"':
		j := strings.IndexByte(in[i+1:], byte(c))
		if j < 0 {
			return token{}, 0, posErr(i, "the string is not closed")
		}
		return token{kind: tString, text: in[i+1 : i+1+j], pos: i}, i + j + 2, nil
	case strings.ContainsRune("=!<>", c):
		j := scanWhile(in, i, "=!<>")
		return token{kind: tOp, text: in[i:j], pos: i}, j, nil
	case c == '-' || c == '+' || c == '.' || unicode.IsDigit(c):
		j := scanWhile(in, i+1, "0123456789.eE")
		return token{kind: tNumber, text: in[i:j], pos: i}, j, nil
	case unicode.IsLetter(c) || c == '_':
		j := i + 1
		for j < len(in) && isIdentByte(in[j]) {
			j++
		}
		return token{kind: tIdent, text: in[i:j], pos: i}, j, nil
	}
	return token{}, 0, posErr(i, "unexpected %q", string(c))
}

// isIdentByte reports whether b can be in a column name, after its first letter.
func isIdentByte(b byte) bool {
	return unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b)) || b == '_' || b == '.'
}

// scanWhile returns the end of the run of the bytes of set that starts at i.
func scanWhile(in string, i int, set string) int {
	for i < len(in) && strings.IndexByte(set, in[i]) >= 0 {
		i++
	}
	return i
}

func posErr(pos int, format string, args ...any) error {
	return fmt.Errorf("--where: at position %d: %s", pos, fmt.Sprintf(format, args...))
}

// parseWhere parses `col OP literal [and col OP literal]...` against the columns of a file. It
// is not a query language: no or, no not, no parentheses, no function.
func parseWhere(in string, cols []column) (where, error) {
	toks, err := lex(in)
	if err != nil {
		return nil, err
	}
	var w where
	for i := 0; ; {
		if len(toks)-i < 4 { // a condition, then at least the end
			return nil, posErr(toks[len(toks)-1].pos, "expected `column OP literal`")
		}
		p, err := parseCond(toks[i], toks[i+1], toks[i+2], cols)
		if err != nil {
			return nil, err
		}
		p.text = strings.TrimSpace(in[toks[i].pos:toks[i+3].pos])
		w = append(w, p)
		i += 3
		switch t := toks[i]; {
		case t.kind == tEOF:
			return w, nil
		case t.kind == tIdent && strings.EqualFold(t.text, "and"):
			i++
		case t.kind == tIdent && strings.EqualFold(t.text, "or"):
			return nil, posErr(t.pos, "`or` is not supported, only `and`")
		default:
			return nil, posErr(t.pos, "unexpected %q after the condition, expected `and`", t.text)
		}
	}
}

// parseCond checks and converts one condition.
func parseCond(name, op, lit token, cols []column) (pred, error) {
	if name.kind != tIdent {
		return pred{}, posErr(name.pos, "expected a column name, found %q", name.text)
	}
	idx := -1
	for i, c := range cols {
		if c.name == name.text {
			idx = i
		}
	}
	if idx < 0 {
		return pred{}, posErr(name.pos, "unknown column %q", name.text)
	}
	switch op.text {
	case "=", "!=", "<", "<=", ">", ">=":
		if op.kind != tOp {
			return pred{}, posErr(op.pos, "unknown operator %q", op.text)
		}
	default:
		return pred{}, posErr(op.pos, "unknown operator %q, expected one of = != < <= > >=", op.text)
	}
	if why := cols[idx].why; why != "" {
		return pred{}, posErr(name.pos, "column %q: %s", name.text, why)
	}
	v, err := convertLiteral(lit, cols[idx].typ)
	if err != nil {
		return pred{}, posErr(lit.pos, "column %q (%s): %v", name.text, cols[idx].typ, err)
	}
	return pred{col: idx, op: op.text, lit: v}, nil
}

// convertLiteral converts a literal to the normalized value of a column of type t.
func convertLiteral(l token, t vortex.Type) (any, error) {
	c := classOf(t)
	isBool := l.kind == tIdent && (l.text == "true" || l.text == "false")
	switch {
	case isBool && c == cBool:
		return l.text == "true", nil
	case isBool:
		return nil, errors.New("a boolean does not fit")
	}
	switch c {
	case cInt, cUint:
		return intLiteral(l, intBits(t.Kind()), c == cInt)
	case cFloat:
		return floatLiteral(l)
	case cString, cBinary:
		if l.kind != tString {
			return nil, fmt.Errorf("expected a quoted string, found %q", l.text)
		}
		return l.text, nil
	case cDate, cTimestamp:
		return timeLiteral(l, t)
	case cDecimal:
		if l.kind != tNumber {
			return nil, fmt.Errorf("expected a number, found %q", l.text)
		}
		return decimalLiteral(l.text, t.Scale())
	case cBool:
		return nil, fmt.Errorf("expected true or false, found %q", l.text)
	}
	return nil, errors.New("this type cannot be compared")
}

func floatLiteral(l token) (any, error) {
	if l.kind != tNumber {
		return nil, fmt.Errorf("expected a number, found %q", l.text)
	}
	f, err := strconv.ParseFloat(l.text, 64)
	if err != nil || math.IsInf(f, 0) {
		return nil, fmt.Errorf("%q is not a number", l.text)
	}
	return f, nil
}

// intBits is the width of an integer kind.
func intBits(k vortex.Kind) int {
	switch k {
	case vortex.Int8, vortex.Uint8:
		return 8
	case vortex.Int16, vortex.Uint16:
		return 16
	case vortex.Int32, vortex.Uint32:
		return 32
	}
	return 64
}

func intLiteral(l token, bits int, signed bool) (any, error) {
	if l.kind != tNumber {
		return nil, fmt.Errorf("expected an integer, found %q", l.text)
	}
	if signed {
		v, err := strconv.ParseInt(l.text, 10, bits)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer of %d bits", l.text, bits)
		}
		return v, nil
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(l.text, "+"), 10, bits)
	if err != nil {
		return nil, fmt.Errorf("%q is not an unsigned integer of %d bits", l.text, bits)
	}
	return v, nil
}

// timeLayouts are the forms of a date or of a timestamp in a literal.
var timeLayouts = []string{
	time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", time.DateOnly,
}

func timeLiteral(l token, t vortex.Type) (any, error) {
	if l.kind == tNumber { // the stored value
		v, err := strconv.ParseInt(l.text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not an integer", l.text)
		}
		return v, nil
	}
	if l.kind != tString {
		return nil, fmt.Errorf("expected a quoted date or time, found %q", l.text)
	}
	for _, layout := range timeLayouts {
		tm, err := time.ParseInLocation(layout, l.text, time.UTC)
		if err != nil {
			continue
		}
		if classOf(t) == cDate {
			if tm.Hour()+tm.Minute()+tm.Second()+tm.Nanosecond() != 0 {
				return nil, fmt.Errorf("%q is not a whole day", l.text)
			}
			return tm.Unix() / 86400, nil
		}
		return ticksOf(t, tm)
	}
	return nil, fmt.Errorf("%q is not a date (2006-01-02) or a time (2006-01-02T15:04:05Z)", l.text)
}

// ticksOf is the time in the unit of the timestamp type t, without loss.
func ticksOf(t vortex.Type, tm time.Time) (int64, error) {
	ns := tm.UnixNano()
	var per int64
	switch t.Unit() {
	case vortex.Second:
		per = 1e9
	case vortex.Millisecond:
		per = 1e6
	case vortex.Microsecond:
		per = 1e3
	default:
		per = 1
	}
	if ns%per != 0 {
		return 0, fmt.Errorf("%s is finer than the unit of the column (%s)", tm.Format(time.RFC3339Nano), t.Unit())
	}
	return ns / per, nil
}

// decimalLiteral is the unscaled value of the decimal text s, for a scale.
func decimalLiteral(s string, scale int) (any, error) {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("%q is not a number", s)
	}
	r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)))
	if !r.IsInt() || !r.Num().IsInt64() {
		return nil, fmt.Errorf("%q does not fit a decimal of scale %d", s, scale)
	}
	return r.Num().Int64(), nil
}

// match reports whether the cell v (a normalized value, nil for a null) meets the condition.
func (p pred) match(v any) bool {
	if v == nil {
		return false
	}
	return p.holds(compareNorm(v, p.lit))
}

// holds reports whether a comparison result c (v compared to the literal) meets the operator.
// 2 is for values that cannot be ordered: only != holds.
func (p pred) holds(c int) bool {
	if c == 2 {
		return p.op == "!="
	}
	switch p.op {
	case "=":
		return c == 0
	case "!=":
		return c != 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	}
	return c >= 0
}

// mayMatch reports whether a value between lo and hi (normalized, both included) can meet the
// condition: false means that none can, and that what holds them can be skipped.
func (p pred) mayMatch(lo, hi any) bool {
	cl, ch := compareNorm(lo, p.lit), compareNorm(hi, p.lit)
	if cl == 2 || ch == 2 { // a bound that cannot be ordered rules nothing out
		return true
	}
	switch p.op {
	case "=":
		return cl <= 0 && ch >= 0
	case "!=":
		return cl != 0 || ch != 0
	case "<":
		return cl < 0
	case "<=":
		return cl <= 0
	case ">":
		return ch > 0
	}
	return ch >= 0
}

// expr is the filter for vortex.Scan.
func (w where) expr(cols []column) vortex.Expr {
	var es []vortex.Expr
	for _, p := range w {
		c := cols[p.col]
		ref := vortex.Col(c.name)
		lit := p.lit
		switch x := p.lit.(type) {
		case int64:
			switch classOf(c.typ) {
			case cDate, cTimestamp:
				lit = timeOf(c.typ, x)
			case cDecimal:
				lit = vortex.DecimalFromInt64(x)
			}
		case string:
			if classOf(c.typ) == cBinary {
				lit = []byte(x)
			}
		}
		switch p.op {
		case "=":
			es = append(es, ref.Eq(lit))
		case "!=":
			es = append(es, ref.Ne(lit))
		case "<":
			es = append(es, ref.Lt(lit))
		case "<=":
			es = append(es, ref.Le(lit))
		case ">":
			es = append(es, ref.Gt(lit))
		default:
			es = append(es, ref.Ge(lit))
		}
	}
	return vortex.And(es...)
}

// columns are the indexes of the columns the filter reads.
func (w where) columns() []int {
	out := make([]int, 0, len(w))
	for _, p := range w {
		out = append(out, p.col)
	}
	return out
}
