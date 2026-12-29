package main

import (
	"bytes"
	"io"
	"math"
	"testing"
)

func TestSlowReaderBounds(t *testing.T) {
	for _, size := range []int{0, 1, 17, 10 << 20, math.MaxInt} {
		for _, capacity := range []int{0, 1, 16, 513} {
			remaining := min(11, size)
			r := &SlowReader{Size: size, n: size - remaining}
			p := make([]byte, capacity)
			n, err := r.Read(p)
			if n != min(capacity, remaining) || r.n != size-remaining+n ||
				(err == io.EOF) != (remaining == 0) || !bytes.Equal(p[:n], bytes.Repeat([]byte("h"), n)) {
				t.Errorf("size=%d cap=%d n=%d pos=%d err=%v", size, capacity, n, r.n, err)
			}
		}
	}
}
