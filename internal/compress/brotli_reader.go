package compress

import (
	"io"

	"github.com/molecule-man/go-brrr"
)

// NewBrotliReader decodes br responses lazily, including fragmented streams.
func NewBrotliReader(body io.ReadCloser) *Reader {
	return &Reader{Body: body, open: func(src io.Reader) (io.ReadCloser, error) {
		return brrr.NewReader(src), nil
	}}
}
