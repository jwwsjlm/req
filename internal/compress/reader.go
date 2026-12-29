package compress

import (
	"compress/flate"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// Decompress changes metadata only when a decoder accepts the encoding.
func Decompress(res *http.Response, requestedGzip, auto bool) {
	if !auto && !requestedGzip {
		return
	}
	encoding := strings.ToLower(res.Header.Get("Content-Encoding"))
	if !auto && encoding != "gzip" {
		return
	}
	if body := NewCompressReader(res.Body, encoding); body != nil {
		res.Body = body
		res.Header.Del("Content-Encoding")
		res.Header.Del("Content-Length")
		res.ContentLength = -1
		res.Uncompressed = true
	}
}

// Reader opens the decoder on first read, after download callbacks wrap Body.
type Reader struct {
	Body    io.ReadCloser
	open    func(io.Reader) (io.ReadCloser, error)
	decoder io.ReadCloser
	err     error

	mu              sync.Mutex
	reading, closed bool
}

func NewCompressReader(body io.ReadCloser, encoding string) *Reader {
	r := &Reader{Body: body}
	switch encoding {
	case "gzip":
		r.open = func(src io.Reader) (io.ReadCloser, error) { return gzip.NewReader(src) }
	case "deflate":
		r.open = func(src io.Reader) (io.ReadCloser, error) { return flate.NewReader(src), nil }
	case "br":
		return NewBrotliReader(body)
	case "zstd":
		r.open = func(src io.Reader) (io.ReadCloser, error) {
			d, err := zstd.NewReader(src)
			if err != nil {
				return nil, err
			}
			return d.IOReadCloser(), nil
		}
	default:
		return nil
	}
	return r
}

func (r *Reader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return 0, fs.ErrClosed
	}
	r.reading = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.reading = false
		closed := r.closed
		r.mu.Unlock()
		if closed {
			r.closeDecoder()
		}
	}()
	if r.decoder == nil && r.err == nil {
		r.decoder, r.err = r.open(r.Body)
	}
	if r.err != nil {
		return 0, r.err
	}
	return r.decoder.Read(p)
}

func (r *Reader) closeDecoder() error {
	if r.err != nil || r.decoder == nil {
		return nil
	}
	err := r.decoder.Close()
	r.decoder = nil
	return err
}

func (r *Reader) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	reading := r.reading
	r.mu.Unlock()
	// Closing Body may unblock a Read or be called from its progress callback.
	err := r.Body.Close()
	if !reading {
		if e := r.closeDecoder(); e != nil {
			return e
		}
	}
	return err
}
