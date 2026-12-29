package req

import (
	"net/http"
	"net/textproto"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"
)

var headerNewlineToSpace = strings.NewReplacer("\n", " ", "\r", " ")

// get is like Get, but key must already be in CanonicalHeaderKey form.
func headerGet(h http.Header, key string) string {
	if v := h[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// has reports whether h has the provided key defined, even if it's
// set to 0-length slice.
func headerHas(h http.Header, key string) bool {
	_, ok := h[key]
	return ok
}

// Tracing and custom order need the normalized values before writing them.
func headerWriteSubset(h http.Header, exclude map[string]bool, writeHeader func(string, ...string) error, ordered bool) error {
	keys := make([]string, 0, len(h))
	for k := range h {
		if !exclude[k] && httpguts.ValidHeaderFieldName(k) {
			keys = append(keys, k)
		}
	}
	if !ordered {
		slices.Sort(keys)
	}
	for _, k := range keys {
		values := h[k]
		copied := false
		for i, v := range values {
			if clean := textproto.TrimString(headerNewlineToSpace.Replace(v)); clean != v {
				if !copied {
					values = slices.Clone(values)
					copied = true
				}
				values[i] = clean
			}
		}
		if err := writeHeader(k, values...); err != nil {
			return err
		}
	}
	return nil
}
