package main

import (
	"io"
	"sync/atomic"
)

// countingReader counts the bytes that a reader gives, whoever asks: every read of a scan goes
// through it, so the number is what the scan asked of the disk (or of the page cache).
type countingReader struct {
	r     io.ReaderAt
	bytes atomic.Int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.bytes.Add(int64(n))
	return n, err
}
