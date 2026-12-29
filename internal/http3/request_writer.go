package http3

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"

	"github.com/jwwsjlm/req/v3/internal/dump"
	reqheader "github.com/jwwsjlm/req/v3/internal/header"
	"github.com/quic-go/qpack"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
)

const bodyCopyBufferSize = 8 * 1024

type requestWriter struct {
	mutex     sync.Mutex
	encoder   *qpack.Encoder
	headerBuf *bytes.Buffer
}

func newRequestWriter() *requestWriter {
	buf := new(bytes.Buffer)
	return &requestWriter{encoder: qpack.NewEncoder(buf), headerBuf: buf}
}

func (w *requestWriter) WriteRequestHeader(wr io.Writer, req *http.Request, gzip bool, streamID quic.StreamID, qlogger qlogwriter.Recorder, dumps []*dump.Dumper) error {
	b, err := w.encodeHeaders(req, gzip, streamID, qlogger, dumps)
	if err != nil {
		return err
	}
	if n, err := wr.Write(b); err != nil {
		return err
	} else if n != len(b) {
		return io.ErrShortWrite
	}
	traceWroteHeaders(httptrace.ContextClientTrace(req.Context()))
	return nil
}

func isExtendedConnectRequest(req *http.Request) bool {
	return req.Method == http.MethodConnect && req.Proto != "" && req.Proto != "HTTP/1.1"
}

func (w *requestWriter) encodeHeaders(req *http.Request, addGzipHeader bool, streamID quic.StreamID, qlogger qlogwriter.Recorder, dumps []*dump.Dumper) ([]byte, error) {
	isExtendedConnect := isExtendedConnectRequest(req)
	host, path, err := reqheader.RequestTarget(req, "http3", isExtendedConnect)
	if err != nil {
		return nil, err
	}

	if err := reqheader.Validate(req.Header); err != "" {
		return nil, fmt.Errorf("invalid HTTP header %s", err)
	}

	trace := httptrace.ContextClientTrace(req.Context())
	traceHeaders := traceHasWroteHeaderField(trace)
	var headerFields []qlog.HeaderField
	if qlogger != nil {
		headerFields = make([]qlog.HeaderField, 0, len(req.Header)+6)
	}

	w.mutex.Lock()
	defer w.mutex.Unlock()
	defer w.encoder.Close()
	defer w.headerBuf.Reset()

	emit := func(name, value string) {
		name = strings.ToLower(name)
		for _, dump := range dumps {
			dump.DumpRequestHeader(fmt.Appendf(nil, "%s: %s\r\n", name, value))
		}
		w.encoder.WriteField(qpack.HeaderField{Name: name, Value: value})
		if traceHeaders {
			trace.WroteHeaderField(name, []string{value})
		}
		if qlogger != nil {
			headerFields = append(headerFields, qlog.HeaderField{Name: name, Value: value})
		}
	}

	reqheader.WriteRequestFields(req, host, path, "", addGzipHeader, 3, emit)

	for _, dump := range dumps {
		dump.DumpRequestHeader([]byte("\r\n"))
	}

	// Copy the encoded block once so the network write can run outside the lock.
	n := w.headerBuf.Len()
	b := (&headersFrame{Length: uint64(n)}).Append(make([]byte, 0, 9+n))
	if qlogger != nil {
		qlogger.RecordEvent(qlog.FrameCreated{
			StreamID: streamID,
			Raw:      qlog.RawInfo{Length: len(b) + n, PayloadLength: n},
			Frame:    qlog.Frame{Frame: qlog.HeadersFrame{HeaderFields: headerFields}},
		})
	}
	return append(b, w.headerBuf.Bytes()...), nil
}
