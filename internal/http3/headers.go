package http3

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/jwwsjlm/req/v3/internal/dump"
	"github.com/jwwsjlm/req/v3/internal/header"
	"github.com/quic-go/qpack"
	"github.com/quic-go/quic-go/http3/qlog"
)

type qpackError struct{ err error }

func (e *qpackError) Error() string { return fmt.Sprintf("qpack: %v", e.err) }
func (e *qpackError) Unwrap() error { return e.err }

var errHeaderTooLarge = errors.New("http3: headers too large")

// A nil status marks trailers. Both blocks use the same decoded size budget.
func decodeFields(headers http.Header, status *int, decodeFn qpack.DecodeFunc, sizeLimit int, headerFields *[]qlog.HeaderField, ds dump.Dumpers) error {
	for {
		h, err := decodeFn()
		if err == io.EOF {
			break
		}
		if err != nil {
			return &qpackError{err}
		}
		if ds.ShouldDump() {
			ds.DumpResponseHeader(fmt.Appendf(nil, "%s: %s\r\n", h.Name, h.Value))
		}
		if headerFields != nil && *headerFields != nil {
			*headerFields = append(*headerFields, qlog.HeaderField{Name: h.Name, Value: h.Value})
		}
		// RFC 9114 section 4.2.2 counts decoded bytes plus 32 per field.
		sizeLimit -= len(h.Name) + len(h.Value) + 32
		if sizeLimit < 0 {
			return errHeaderTooLarge
		}
		if strings.ToLower(h.Name) != h.Name {
			return fmt.Errorf("header field is not lower-case: %s", h.Name)
		}
		if !httpguts.ValidHeaderFieldValue(h.Value) {
			return fmt.Errorf("invalid header field value for %s", h.Name)
		}
		if h.IsPseudo() {
			if status == nil {
				return fmt.Errorf("http3: received pseudo header in trailer: %s", h.Name)
			}
			if len(headers) > 0 {
				return fmt.Errorf("received pseudo header %s after a regular header field", h.Name)
			}
			if h.Name != ":status" {
				return fmt.Errorf("invalid response pseudo header: %s", h.Name)
			}
			if *status != 0 {
				return errors.New("duplicate pseudo header: :status")
			}
			*status, err = header.ResponseStatus(h.Value)
			if err != nil {
				return err
			}
			continue
		}
		if !httpguts.ValidHeaderFieldName(h.Name) {
			return fmt.Errorf("invalid header field name: %q", h.Name)
		}
		switch h.Name {
		case "connection", "keep-alive", "proxy-connection", "transfer-encoding", "upgrade":
			return fmt.Errorf("invalid header field name: %q", h.Name)
		case "te":
			if h.Value != "trailers" {
				return fmt.Errorf("invalid TE header field value: %q", h.Value)
			}
		}
		headers.Add(h.Name, h.Value)
	}
	return nil
}

func updateResponseFromHeaders(rsp *http.Response, decodeFn qpack.DecodeFunc, sizeLimit int, headerFields *[]qlog.HeaderField, ds dump.Dumpers) error {
	headers := make(http.Header)
	var status int
	if err := decodeFields(headers, &status, decodeFn, sizeLimit, headerFields, ds); err != nil {
		return err
	}
	if status == 0 {
		return errors.New("missing :status field")
	}
	length, err := header.ResponseLength(headers)
	if err != nil {
		return err
	}
	if ds.ShouldDump() {
		ds.DumpResponseHeader([]byte("\r\n"))
	}
	rsp.Proto = "HTTP/3.0"
	rsp.ProtoMajor = 3
	rsp.Header = headers
	rsp.Trailer = nil
	if raw, ok := headers["Trailer"]; ok {
		rsp.Trailer = make(http.Header)
		for _, v := range raw {
			for name := range strings.SplitSeq(v, ",") {
				if key := textproto.TrimString(name); key != "" {
					rsp.Trailer[http.CanonicalHeaderKey(key)] = nil
				}
			}
		}
		delete(headers, "Trailer")
	}
	rsp.ContentLength = length
	rsp.StatusCode = status
	rsp.Status = strconv.Itoa(status) + " " + http.StatusText(status)
	return nil
}
