package compress

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/klauspost/compress/zstd"
	"github.com/molecule-man/go-brrr"
)

func TestHistoricalDecompression(t *testing.T) {
	for _, encoding := range []string{"", "gZiP", "br", "deflate", "zstd", "identity", "gzip, br", "other"} {
		for _, n := range []int{0, 1, 513} {
			data := bytes.Repeat([]byte("中文"), n)
			var buf bytes.Buffer
			var z io.WriteCloser
			var err error
			switch encoding {
			case "gZiP":
				z = gzip.NewWriter(&buf)
			case "br":
				z, err = brrr.NewWriter(&buf, 4)
			case "deflate":
				z, err = flate.NewWriter(&buf, flate.DefaultCompression)
			case "zstd":
				z, err = zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
			}
			if err != nil {
				t.Fatal(err)
			}
			if z == nil {
				buf.Write(data)
			} else {
				if _, err := z.Write(data); err != nil {
					t.Fatal(err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for flags := range 4 {
				added, auto := flags&1 == 1, flags&2 == 2
				body := &brotliTestBody{Reader: iotest.OneByteReader(bytes.NewReader(buf.Bytes()))}
				h := http.Header{"Content-Encoding": {encoding}, "Content-Length": {strconv.Itoa(buf.Len())}}
				res := &http.Response{Body: body, Header: h, ContentLength: int64(buf.Len())}
				Decompress(res, added, auto)
				decoded := auto && z != nil || added && strings.EqualFold(encoding, "gzip")
				want, length, ce := buf.Bytes(), int64(buf.Len()), encoding
				if decoded {
					want, length, ce = data, -1, ""
				}
				got, err := io.ReadAll(res.Body)
				if err != nil || !bytes.Equal(got, want) || res.Uncompressed != decoded || res.ContentLength != length ||
					h.Get("Content-Encoding") != ce || (h.Get("Content-Length") == "") != decoded {
					t.Fatalf("encoding=%q n=%d flags=%d decoded=%v got=%d want=%d header=%v err=%v", encoding, n, flags, decoded, len(got), len(want), h, err)
				}
				if err := res.Body.Close(); err != nil || !body.closed {
					t.Fatalf("encoding=%q close=%v closed=%v", encoding, err, body.closed)
				}
			}
		}
	}
}

func TestDecoderClose(t *testing.T) {
	for _, encoding := range []string{"gzip", "br", "deflate", "zstd"} {
		for _, read := range []bool{false, true} {
			body := &brotliTestBody{Reader: iotest.ErrReader(io.ErrUnexpectedEOF)}
			r := NewCompressReader(body, encoding)
			var p [1]byte
			if read {
				if _, err := r.Read(p[:]); err == nil {
					t.Fatalf("%s lost read error", encoding)
				}
			}
			r.Close()
			if !body.closed {
				t.Fatalf("%s underlying body open", encoding)
			}
			if _, err := r.Read(p[:]); err != fs.ErrClosed {
				t.Errorf("%s read after close = %v", encoding, err)
			}
		}
	}
}

type closeOnRead struct{ decoder *Reader }

func (r closeOnRead) Read([]byte) (int, error) {
	r.decoder.Close()
	return 0, io.ErrUnexpectedEOF
}

func TestCloseFromDownloadCallback(t *testing.T) {
	for _, encoding := range []string{"gzip", "br", "deflate", "zstd"} {
		r := NewCompressReader(nil, encoding)
		r.Body = io.NopCloser(closeOnRead{r})
		if _, err := r.Read(make([]byte, 1)); err == nil {
			t.Errorf("%s read succeeded", encoding)
		}
		if _, err := r.Read(make([]byte, 1)); err != fs.ErrClosed {
			t.Errorf("%s read after close = %v", encoding, err)
		}
	}
}
