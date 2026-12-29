package header

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

func ResponseStatus(s string) (int, error) {
	code, err := strconv.Atoi(s)
	if err != nil || len(s) != 3 || code < 100 {
		return 0, fmt.Errorf("invalid status code: %q", s)
	}
	return code, nil
}

// ResponseLength collapses identical fields while preserving an absent length.
func ResponseLength(h http.Header) (int64, error) {
	values := h["Content-Length"]
	if len(values) == 0 {
		return -1, nil
	}
	for _, v := range values[1:] {
		if v != values[0] {
			return 0, errors.New("conflicting Content-Length fields")
		}
	}
	n, err := strconv.ParseUint(values[0], 10, 63)
	if err != nil {
		return 0, fmt.Errorf("invalid content length: %w", err)
	}
	h["Content-Length"] = values[:1]
	return int64(n), nil
}
