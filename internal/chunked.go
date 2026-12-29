// Copyright 2009 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license described in THIRD_PARTY_NOTICES.md.

// Package internal contains the streaming HTTP/1 request writer.
package internal

import (
	"bufio"
	"io"
	"net/http/httputil"
)

// NewChunkedWriter flushes each chunk for slowly produced request bodies.
func NewChunkedWriter(w io.Writer) io.WriteCloser {
	cw := httputil.NewChunkedWriter(w)
	if bw, ok := w.(*bufio.Writer); ok {
		return flushingChunkWriter{cw, bw}
	}
	return cw
}

type flushingChunkWriter struct {
	io.WriteCloser
	bw *bufio.Writer
}

func (w flushingChunkWriter) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	if n > 0 && err == nil {
		err = w.bw.Flush()
	}
	return n, err
}
