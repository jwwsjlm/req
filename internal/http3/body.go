package http3

import (
	"errors"
	"io"
	"sync"

	"github.com/quic-go/quic-go"
)

var errTooMuchData = errors.New("peer sent too much data")

type responseBody struct {
	str       *Stream
	remaining int64 // negative for unknown length
	done      chan<- struct{}
	once      sync.Once
}

func newResponseBody(str *Stream, length int64, done chan<- struct{}) *responseBody {
	return &responseBody{str: str, remaining: length, done: done}
}

func (r *responseBody) Read(b []byte) (int, error) {
	if r.remaining >= 0 {
		b = b[:min(int64(len(b)), r.remaining)]
	}
	n, err := r.str.Read(b)
	if r.remaining >= 0 {
		r.remaining -= int64(n)
		if r.remaining == 0 && r.str.hasMoreData() {
			r.finish(errTooMuchData)
			return n, errTooMuchData
		}
		if err == io.EOF && r.remaining != 0 {
			err = io.ErrUnexpectedEOF
		}
	}
	if err != nil {
		r.finish(err)
	}
	return n, maybeReplaceError(err)
}

func (r *responseBody) finish(err error) {
	r.once.Do(func() {
		if err == errTooMuchData {
			r.str.CancelRead(quic.StreamErrorCode(ErrCodeMessageError))
			r.str.CancelWrite(quic.StreamErrorCode(ErrCodeMessageError))
		}
		if r.done != nil {
			close(r.done)
		}
	})
}

func (r *responseBody) Close() error {
	r.finish(nil)
	r.str.CancelRead(quic.StreamErrorCode(ErrCodeRequestCanceled))
	return nil
}
