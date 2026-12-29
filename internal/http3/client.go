package http3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"sync"
	"time"

	"github.com/jwwsjlm/req/v3/internal/dump"
	"github.com/jwwsjlm/req/v3/internal/header"
	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/quicvarint"
)

const (
	// MethodGet0RTT allows a GET request to be sent using 0-RTT.
	// Note that 0-RTT doesn't provide replay protection and should only be used for idempotent requests.
	MethodGet0RTT = "GET_0RTT"
	// MethodHead0RTT allows a HEAD request to be sent using 0-RTT.
	// Note that 0-RTT doesn't provide replay protection and should only be used for idempotent requests.
	MethodHead0RTT = "HEAD_0RTT"
)

const (
	defaultMaxResponseHeaderBytes = 10 * 1 << 20 // 10 MB
)

type errConnUnusable struct{ e error }

func (e *errConnUnusable) Unwrap() error { return e.e }
func (e *errConnUnusable) Error() string { return fmt.Sprintf("http3: conn unusable: %s", e.e.Error()) }

const max1xxResponses = 5 // arbitrary bound on number of informational responses

var defaultQuicConfig = &quic.Config{
	MaxIncomingStreams: -1, // don't allow the server to create bidirectional streams
	KeepAlivePeriod:    10 * time.Second,
}

// ClientConn is an HTTP/3 client doing requests to a single remote server.
type ClientConn struct {
	*transport.Options
	conn *Conn

	settings      settingsFrame
	logger        *slog.Logger
	requestWriter *requestWriter
}

var _ http.RoundTripper = &ClientConn{}

func (t *Transport) newClientConn(conn *quic.Conn) *ClientConn {
	opts := t.Options
	if opts == nil {
		opts = &transport.Options{}
	}
	c := &ClientConn{Options: opts, settings: t.settings(), logger: t.Logger, requestWriter: newRequestWriter()}
	c.conn = newConnection(conn, c)
	// send the SETTINGs frame, using 0-RTT data, if possible
	go func() {
		if err := c.setupConn(); err != nil {
			if c.logger != nil {
				c.logger.Debug("Setting up connection failed", "error", err)
			}
			c.conn.CloseWithError(quic.ApplicationErrorCode(ErrCodeInternalError), "")
		}
	}()
	return c
}

// OpenRequestStream opens a new request stream on the HTTP/3 connection.
func (c *ClientConn) OpenRequestStream(ctx context.Context) (*RequestStream, error) {
	return c.conn.openRequestStream(ctx, c.requestWriter, nil, int(c.settings.MaxFieldSectionSize))
}

func (c *ClientConn) setupConn() error {
	// Low-level constructors can also be given a pre-established QUIC connection.
	settings := c.settings
	if err := settings.validate(); err != nil {
		return err
	}
	// open the control stream
	str, err := c.conn.OpenUniStream()
	if err != nil {
		return err
	}
	b := make([]byte, 0, 64)
	b = quicvarint.Append(b, streamTypeControlStream)
	// send the SETTINGS frame
	typeLen := len(b)
	b = settings.Append(b)
	if c.conn.qlogger != nil {
		c.conn.qlogger.RecordEvent(qlog.FrameCreated{
			StreamID: str.StreamID(),
			Raw:      qlog.RawInfo{Length: len(b) - typeLen, PayloadLength: settings.payloadLen()},
			Frame:    qlog.Frame{Frame: settings.qlog(settings.Datagram, settings.ExtendedConnect)},
		})
	}
	_, err = str.Write(b)
	return err
}

// RoundTrip executes a request and returns a response
func (c *ClientConn) RoundTrip(req *http.Request) (*http.Response, error) {
	closeBody := requestCloser(req)
	rsp, err := c.roundTrip(req, closeBody)
	if err != nil {
		closeBody()
	}
	return rsp, err
}

func requestCloser(req *http.Request) func() {
	body := req.Body
	if body == nil || body == http.NoBody {
		return func() {}
	}
	return sync.OnceFunc(func() { body.Close() })
}

func (c *ClientConn) roundTrip(req *http.Request, closeBody func()) (*http.Response, error) {
	// Immediately send out this request, if this is a 0-RTT request.
	switch req.Method {
	case MethodGet0RTT:
		// don't modify the original request
		reqCopy := *req
		req = &reqCopy
		req.Method = http.MethodGet
	case MethodHead0RTT:
		// don't modify the original request
		reqCopy := *req
		req = &reqCopy
		req.Method = http.MethodHead
	default:
		// wait for the handshake to complete
		select {
		case <-c.conn.HandshakeComplete():
		case <-c.conn.Context().Done():
			return nil, &errConnUnusable{e: context.Cause(c.conn.Context())}
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	}

	// It is only possible to send an Extended CONNECT request once the SETTINGS were received.
	// See section 3 of RFC 8441.
	if isExtendedConnectRequest(req) {
		connCtx := c.conn.Context()
		// wait for the server's SETTINGS frame to arrive
		select {
		case <-c.conn.ReceivedSettings():
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-connCtx.Done():
			return nil, context.Cause(connCtx)
		}
		if !c.conn.Settings().EnableExtendedConnect {
			return nil, errors.New("http3: server didn't enable Extended CONNECT")
		}
	}

	reqDone := make(chan struct{})
	str, err := c.conn.openRequestStream(
		req.Context(),
		c.requestWriter,
		reqDone,
		int(c.settings.MaxFieldSectionSize),
	)
	if err != nil {
		return nil, &errConnUnusable{e: err}
	}

	// Request Cancellation:
	// This go routine keeps running even after RoundTripOpt() returns.
	// It is shut down when the application is done processing the body.
	done := make(chan struct{})
	ctx := req.Context()
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			str.CancelWrite(quic.StreamErrorCode(ErrCodeRequestCanceled))
			str.CancelRead(quic.StreamErrorCode(ErrCodeRequestCanceled))
			closeBody()
		case <-reqDone:
		}
	}()

	rsp, err := c.doRequest(req, str, closeBody)
	if err != nil { // if any error occurred
		str.CancelWrite(quic.StreamErrorCode(ErrCodeRequestCanceled))
		str.CancelRead(quic.StreamErrorCode(ErrCodeRequestCanceled))
		close(reqDone)
		<-done
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, maybeReplaceError(err)
	}
	return rsp, nil
}

// ReceivedSettings returns a channel that is closed once the server's HTTP/3 settings were received.
// Settings can be obtained from the Settings method after the channel was closed.
func (c *ClientConn) ReceivedSettings() <-chan struct{} {
	return c.conn.ReceivedSettings()
}

// Settings returns the HTTP/3 settings for this connection.
// It is only valid to call this function after the channel returned by ReceivedSettings was closed.
func (c *ClientConn) Settings() *Settings {
	return c.conn.Settings()
}

// CloseWithError closes the connection with the given error code and message.
// It is invalid to call this function after the connection was closed.
func (c *ClientConn) CloseWithError(code ErrCode, msg string) error {
	return c.conn.CloseWithError(quic.ApplicationErrorCode(code), msg)
}

// Context returns a context that is cancelled when the connection is closed.
func (c *ClientConn) Context() context.Context {
	return c.conn.Context()
}

func (c *ClientConn) sendRequestBody(str *RequestStream, body io.Reader, contentLength int64, dumps []*dump.Dumper) error {
	var w io.Writer = str
	for _, d := range dumps {
		if d.RequestBody() {
			w = d.WrapRequestBodyWriter(w)
		}
	}
	var src io.Reader = body
	if contentLength >= 0 {
		src = io.LimitReader(body, contentLength)
	}
	buf := make([]byte, bodyCopyBufferSize)
	n, err := io.CopyBuffer(w, src, buf)
	if err == nil && n > 0 {
		for _, d := range dumps {
			if d.RequestBody() {
				d.DumpDefault([]byte("\r\n\r\n"))
			}
		}
	}
	if err == nil && contentLength >= 0 {
		if n != contentLength {
			return fmt.Errorf("http: ContentLength=%d with Body length %d", contentLength, n)
		}
		// A single extra byte proves the mismatch, even for an unbounded source.
		if _, err := io.ReadFull(body, buf[:1]); err != io.EOF {
			if err != nil {
				return err
			}
			return fmt.Errorf("http: Body longer than ContentLength=%d", contentLength)
		}
	}
	return err
}

func (c *ClientConn) doRequest(req *http.Request, str *RequestStream, closeBody func()) (*http.Response, error) {
	trace := httptrace.ContextClientTrace(req.Context())
	if err := str.sendRequestHeader(req); err != nil {
		traceWroteRequest(trace, err)
		return nil, err
	}
	var uploadErr chan error
	if req.Body == nil || req.Body == http.NoBody {
		traceWroteRequest(trace, nil)
		str.Close()
	} else {
		uploadErr = make(chan error, 1)
		body, length := req.Body, header.ContentLength(req)
		dumps := dump.GetDumpers(req.Context(), c.Dump)
		go func() {
			err := c.sendRequestBody(str, body, length, dumps)
			closeBody()
			traceWroteRequest(trace, err)
			if err != nil {
				// A server may stop the upload and still send a valid early response.
				var streamErr *quic.StreamError
				if !errors.As(err, &streamErr) || !streamErr.Remote {
					uploadErr <- err
					str.CancelRead(quic.StreamErrorCode(ErrCodeRequestCanceled))
				}
				str.CancelWrite(quic.StreamErrorCode(ErrCodeRequestCanceled))
				return
			}
			str.Close()
		}()
	}

	// copy from net/http: support 1xx responses
	var num1xx int // number of informational 1xx headers received
	var res *http.Response
	for {
		var err error
		res, err = str.ReadResponse()
		select {
		case writeErr := <-uploadErr:
			return nil, writeErr
		default:
		}
		if err != nil {
			return nil, err
		}
		resCode := res.StatusCode
		is1xx := 100 <= resCode && resCode <= 199
		// treat 101 as a terminal status, see https://github.com/golang/go/issues/26161
		is1xxNonTerminal := is1xx && resCode != http.StatusSwitchingProtocols
		if is1xxNonTerminal {
			num1xx++
			if num1xx > max1xxResponses {
				str.CancelRead(quic.StreamErrorCode(ErrCodeExcessiveLoad))
				str.CancelWrite(quic.StreamErrorCode(ErrCodeExcessiveLoad))
				return nil, errors.New("http3: too many 1xx informational responses")
			}
			if trace != nil && trace.Got1xxResponse != nil {
				if err := trace.Got1xxResponse(resCode, textproto.MIMEHeader(res.Header)); err != nil {
					return nil, err
				}
			}
			if resCode == http.StatusContinue {
				traceGot100Continue(trace)
			}
			continue
		}
		break
	}
	connState := c.conn.ConnectionState().TLS
	res.TLS = &connState
	res.Request = req
	return res, nil
}

// Conn returns the underlying HTTP/3 connection.
// This method is only useful for advanced use cases, such as when the application needs to
// open streams on the HTTP/3 connection (e.g. WebTransport).
func (c *ClientConn) Conn() *Conn {
	return c.conn
}

// HandleBidirectionalStream handles an incoming bidirectional stream.
// According to RFC 9114, the server is not allowed to open bidirectional streams,
// so this method closes the connection with an error.
func (c *ClientConn) HandleBidirectionalStream(str *quic.Stream) {
	c.conn.CloseWithError(
		quic.ApplicationErrorCode(ErrCodeStreamCreationError),
		fmt.Sprintf("server opened bidirectional stream %d", str.StreamID()),
	)
}

// RawClientConn is a low-level HTTP/3 client connection.
// It allows the application to take control of the stream accept loops,
// giving the application the ability to handle streams originating from the server.
// This is useful for implementing WebTransport or other advanced protocols.
type RawClientConn struct {
	*ClientConn
}

// HandleUnidirectionalStream handles an incoming unidirectional stream.
// This should be called for each unidirectional stream accepted from the QUIC connection.
func (c *RawClientConn) HandleUnidirectionalStream(str *quic.ReceiveStream) {
	c.conn.handleUnidirectionalStream(str)
}
