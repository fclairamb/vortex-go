package array

import (
	"fmt"

	"github.com/fclairamb/vortex-go/internal/unsafex"
)

// decodePrimitive decodes vortex.primitive: buffer 0 is the values, little-endian, child 0
// the validity.
func decodePrimitive(n *Node, t DType, rows int) (*Array, error) {
	if t.Kind != Prim {
		return nil, fmt.Errorf("cannot be a %s", t)
	}
	if err := n.noMetadata(); err != nil {
		return nil, err
	}
	buf, err := n.view(0)
	if err != nil {
		return nil, err
	}
	w := t.PType.Width()
	if want := rows * w; len(buf) != want {
		return nil, fmt.Errorf("buffer of %d bytes, want %d for %d %s values", len(buf), want, rows, t.PType)
	}
	valid, err := n.optionalValidity(rows, n.lo, n.cnt)
	if err != nil {
		return nil, err
	}
	if err := n.load(0, n.lo*w, (n.lo+n.cnt)*w); err != nil {
		return nil, err
	}
	buf = buf[n.lo*w : (n.lo+n.cnt)*w]
	if !unsafex.Aligned(buf, t.PType.Width()) {
		// The values are read as numbers, where they are: they move once, to aligned memory.
		buf = append(n.ctx.opt.Arena.Bytes(len(buf), false)[:0], buf...)
	}
	return &Array{Type: t, Len: n.cnt, Data: buf, Validity: valid}, nil
}
