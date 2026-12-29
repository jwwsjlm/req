package req

import (
	"bytes"
	"io"
	"strings"

	"github.com/jwwsjlm/req/v3/internal/ascii"
	"github.com/jwwsjlm/req/v3/internal/charsets"
)

var textContentTypes = []string{"text", "json", "xml", "html", "java"}

var autoDecodeText = autoDecodeContentTypeFunc(textContentTypes...)

func autoDecodeContentTypeFunc(contentTypes ...string) func(contentType string) bool {
	return func(contentType string) bool {
		for _, ct := range contentTypes {
			if strings.Contains(contentType, ct) {
				return true
			}
		}
		return false
	}
}

type decodeReaderCloser struct {
	io.Reader
	io.Closer
}

func newAutoDecodeReadCloser(input io.ReadCloser, t *Transport) *autoDecodeReadCloser {
	return &autoDecodeReadCloser{ReadCloser: input, t: t}
}

type autoDecodeReadCloser struct {
	io.ReadCloser
	t            *Transport
	decodeReader io.Reader
	prefix       []byte
}

func (a *autoDecodeReadCloser) Read(p []byte) (int, error) {
	if a.decodeReader != nil {
		return a.decodeReader.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := a.ReadCloser.Read(p)
	if n == 0 {
		return n, err
	}
	sample := p[:n]
	if a.prefix == nil && n == 1 && err == nil && (p[0] == 0xff || p[0] == 0xfe) {
		// Only a possible UTF-16 BOM needs a second byte before we can return data.
		pair := [2]byte{p[0]}
		var m int
		for m == 0 && err == nil {
			m, err = a.ReadCloser.Read(pair[1:])
		}
		sample = pair[:1+m]
	}
	const limit = 512
	probe := sample
	if a.prefix != nil {
		probe = append(a.prefix, sample[:min(len(sample), limit-len(a.prefix))]...)
	}
	enc, name := charsets.FindEncoding(probe)
	// Stream ASCII immediately, retaining a bounded prefix for a split HTML declaration.
	if name == "" && err == nil && len(probe) < limit && strings.IndexByte("< \t\r\n\f", probe[0]) >= 0 && ascii.Is(string(sample)) {
		if a.prefix == nil {
			probe = append(make([]byte, 0, limit), probe...)
		}
		a.prefix = probe
		return n, nil
	}
	a.prefix = nil
	if enc == nil && len(sample) <= len(p) {
		a.decodeReader = a.ReadCloser
		return copy(p, sample), err
	}
	// A character may straddle the sniffed prefix and the next read.
	a.decodeReader = bytes.NewReader(bytes.Clone(sample))
	if err == nil {
		a.decodeReader = io.MultiReader(a.decodeReader, a.ReadCloser)
	} else if err != io.EOF {
		a.decodeReader = io.MultiReader(a.decodeReader, errorReader{err})
	}
	if enc != nil {
		if a.t.Debugf != nil {
			a.t.Debugf("charset %s found in body's meta, auto-decode to utf-8", name)
		}
		a.decodeReader = enc.NewDecoder().Reader(a.decodeReader)
	}
	return a.decodeReader.Read(p)
}
