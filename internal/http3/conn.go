package http3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"

	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3/qlog"
	"github.com/quic-go/quic-go/qlogwriter"
	"github.com/quic-go/quic-go/quicvarint"

	"github.com/quic-go/qpack"
)

const maxQuarterStreamID = 1<<60 - 1

var errGoAway = errors.New("connection in graceful shutdown")

// invalidStreamID is a stream ID that is invalid. The first valid stream ID in QUIC is 0.
const invalidStreamID = quic.StreamID(-1)

// Conn tracks streams and settings for one HTTP/3 client connection.
type Conn struct {
	*quic.Conn
	*transport.Options

	logger *slog.Logger

	enableDatagrams bool

	decoder *qpack.Decoder

	streamMx     sync.Mutex
	streams      map[quic.StreamID]*stateTrackingStream
	nextStreamID quic.StreamID
	maxStreamID  quic.StreamID
	draining     bool

	settings         *Settings
	receivedSettings chan struct{}

	qlogger qlogwriter.Recorder

	// Track received unidirectional streams (only one of each type allowed)
	rcvdControlStr      atomic.Bool
	rcvdQPACKEncoderStr atomic.Bool
	rcvdQPACKDecoderStr atomic.Bool
}

func newConnection(quicConn *quic.Conn, client *ClientConn) *Conn {
	return &Conn{
		Conn:             quicConn,
		Options:          client.Options,
		logger:           client.logger,
		enableDatagrams:  client.settings.Datagram,
		decoder:          qpack.NewDecoder(),
		receivedSettings: make(chan struct{}),
		streams:          make(map[quic.StreamID]*stateTrackingStream),
		maxStreamID:      invalidStreamID,
		qlogger:          newQlogRecorder(quicConn.Context(), quicConn.QlogTrace()),
	}
}

func (c *Conn) clearStream(id quic.StreamID) {
	c.streamMx.Lock()
	delete(c.streams, id)
	closeConn := (c.draining || c.maxStreamID != invalidStreamID) && len(c.streams) == 0
	c.streamMx.Unlock()
	if closeConn {
		c.CloseWithError(quic.ApplicationErrorCode(ErrCodeNoError), "")
	}
}

func (c *Conn) openRequestStream(
	ctx context.Context,
	requestWriter *requestWriter,
	reqDone chan<- struct{},
	maxHeaderBytes int,
) (*RequestStream, error) {
	c.streamMx.Lock()
	reject := c.draining || c.maxStreamID != invalidStreamID && c.nextStreamID >= c.maxStreamID
	c.streamMx.Unlock()
	if reject {
		return nil, errGoAway
	}

	str, err := c.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	id := str.StreamID()
	c.streamMx.Lock()
	// Allocation can block across GOAWAY or finish out of order.
	c.nextStreamID = max(c.nextStreamID, id+4)
	if c.draining || c.maxStreamID != invalidStreamID && id >= c.maxStreamID {
		c.streamMx.Unlock()
		str.CancelWrite(quic.StreamErrorCode(ErrCodeRequestCanceled))
		str.CancelRead(quic.StreamErrorCode(ErrCodeRequestCanceled))
		return nil, errGoAway
	}
	hstr := newStateTrackingStream(str, c, func(b []byte) error { return c.sendDatagram(id, b) })
	c.streams[id] = hstr
	c.streamMx.Unlock()
	rsp := &http.Response{}
	trace := httptrace.ContextClientTrace(ctx)
	return newRequestStream(
		ctx,
		c.Options,
		newStream(hstr, c, trace, func(r io.Reader, hf *headersFrame) error {
			hdr, err := c.decodeTrailers(r, str.StreamID(), hf, maxHeaderBytes)
			if err != nil {
				return err
			}
			rsp.Trailer = hdr
			return nil
		}, c.qlogger),
		requestWriter,
		reqDone,
		c.decoder,
		maxHeaderBytes,
		rsp,
	), nil
}

func (c *Conn) decodeTrailers(r io.Reader, streamID quic.StreamID, hf *headersFrame, maxHeaderBytes int) (http.Header, error) {
	if hf.Length > uint64(maxHeaderBytes) {
		qlogParsedHeadersFrame(c.qlogger, streamID, hf, nil)
		return nil, fmt.Errorf("http3: HEADERS frame too large: %d bytes (max: %d)", hf.Length, maxHeaderBytes)
	}

	b := make([]byte, hf.Length)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	decodeFn := c.decoder.Decode(b)
	var fields []qlog.HeaderField
	if c.qlogger != nil {
		fields = make([]qlog.HeaderField, 0, 16)
	}
	trailers := make(http.Header)
	if err := decodeFields(trailers, nil, decodeFn, maxHeaderBytes, &fields, nil); err != nil {
		qlogParsedHeadersFrame(c.qlogger, streamID, hf, nil)
		return nil, err
	}
	qlogParsedHeadersFrame(c.qlogger, streamID, hf, fields)
	return trailers, nil
}

func (c *Conn) handleUnidirectionalStream(str *quic.ReceiveStream) {
	streamType, err := quicvarint.Read(quicvarint.NewReader(str))
	if err != nil {
		if c.logger != nil {
			c.logger.Debug("reading stream type on stream failed", "stream ID", str.StreamID(), "error", err)
		}
		return
	}
	// We're only interested in the control stream here.
	switch streamType {
	case streamTypeControlStream:
	case streamTypeQPACKEncoderStream:
		if isFirst := c.rcvdQPACKEncoderStr.CompareAndSwap(false, true); !isFirst {
			c.CloseWithError(quic.ApplicationErrorCode(ErrCodeStreamCreationError), "duplicate QPACK encoder stream")
		}
		// Our QPACK implementation doesn't use the dynamic table yet.
		return
	case streamTypeQPACKDecoderStream:
		if isFirst := c.rcvdQPACKDecoderStr.CompareAndSwap(false, true); !isFirst {
			c.CloseWithError(quic.ApplicationErrorCode(ErrCodeStreamCreationError), "duplicate QPACK decoder stream")
		}
		// Our QPACK implementation doesn't use the dynamic table yet.
		return
	case streamTypePushStream:
		// This client never increases the Push ID.
		c.CloseWithError(quic.ApplicationErrorCode(ErrCodeIDError), "")
		return
	default:
		str.CancelRead(quic.StreamErrorCode(ErrCodeStreamCreationError))
		return
	}
	// Only a single control stream is allowed.
	if isFirstControlStr := c.rcvdControlStr.CompareAndSwap(false, true); !isFirstControlStr {
		c.CloseWithError(quic.ApplicationErrorCode(ErrCodeStreamCreationError), "duplicate control stream")
		return
	}
	c.handleControlStream(frameParser{closeConn: c.CloseWithError, r: str, streamID: str.StreamID()})
}

func (c *Conn) handleControlStream(fp frameParser) {
	for {
		f, err := fp.ParseNext(c.qlogger)
		if err != nil {
			if errors.Is(err, errReservedFrame) {
				return // ParseNext already closed the connection.
			}
			var serr *quic.StreamError
			if err == io.EOF || errors.As(err, &serr) {
				fp.closeConn(quic.ApplicationErrorCode(ErrCodeClosedCriticalStream), "")
				return
			}
			fp.closeConn(quic.ApplicationErrorCode(ErrCodeFrameError), "")
			return
		}
		if c.settings == nil {
			sf, ok := f.(*settingsFrame)
			if !ok {
				fp.closeConn(quic.ApplicationErrorCode(ErrCodeMissingSettings), "")
				return
			}
			c.settings = &Settings{EnableDatagrams: sf.Datagram, EnableExtendedConnect: sf.ExtendedConnect, Other: sf.Other}
			close(c.receivedSettings)
			if !sf.Datagram {
				continue
			}
			// ConnectionState may wait for the handshake during 0-RTT.
			if c.enableDatagrams && !c.ConnectionState().SupportsDatagrams.Remote {
				fp.closeConn(quic.ApplicationErrorCode(ErrCodeSettingsError), "missing QUIC Datagram support")
				return
			}
			go func() {
				err := c.receiveDatagrams()
				if c.logger != nil {
					c.logger.Debug("receiving datagrams failed", "error", err)
				}
			}()
			continue
		}
		goaway, ok := f.(*goAwayFrame)
		if !ok {
			fp.closeConn(quic.ApplicationErrorCode(ErrCodeFrameUnexpected), "")
			return
		}
		c.streamMx.Lock()
		if goaway.StreamID%4 != 0 || c.maxStreamID != invalidStreamID && goaway.StreamID > c.maxStreamID {
			c.streamMx.Unlock()
			fp.closeConn(quic.ApplicationErrorCode(ErrCodeIDError), "")
			return
		}
		c.maxStreamID = goaway.StreamID
		hasActiveStreams := len(c.streams) > 0
		c.streamMx.Unlock()

		// immediately close the connection if there are currently no active requests
		if !hasActiveStreams {
			fp.closeConn(quic.ApplicationErrorCode(ErrCodeNoError), "")
			return
		}
	}
}

func (c *Conn) sendDatagram(streamID quic.StreamID, b []byte) error {
	// TODO: this creates a lot of garbage and an additional copy
	data := make([]byte, 0, len(b)+8)
	quarterStreamID := uint64(streamID / 4)
	data = quicvarint.Append(data, uint64(streamID/4))
	data = append(data, b...)
	if c.qlogger != nil {
		c.qlogger.RecordEvent(qlog.DatagramCreated{
			QuarterStreamID: quarterStreamID,
			Raw: qlog.RawInfo{
				Length:        len(data),
				PayloadLength: len(b),
			},
		})
	}
	return c.SendDatagram(data)
}

func (c *Conn) receiveDatagrams() error {
	for {
		b, err := c.ReceiveDatagram(context.Background())
		if err != nil {
			return err
		}
		quarterStreamID, n, err := quicvarint.Parse(b)
		if err != nil {
			c.CloseWithError(quic.ApplicationErrorCode(ErrCodeDatagramError), "")
			return fmt.Errorf("could not read quarter stream id: %w", err)
		}
		if c.qlogger != nil {
			c.qlogger.RecordEvent(qlog.DatagramParsed{
				QuarterStreamID: quarterStreamID,
				Raw: qlog.RawInfo{
					Length:        len(b),
					PayloadLength: len(b) - n,
				},
			})
		}
		if quarterStreamID > maxQuarterStreamID {
			c.CloseWithError(quic.ApplicationErrorCode(ErrCodeDatagramError), "")
			return fmt.Errorf("invalid quarter stream id: %d", quarterStreamID)
		}
		streamID := quic.StreamID(4 * quarterStreamID)
		c.streamMx.Lock()
		dg, ok := c.streams[streamID]
		c.streamMx.Unlock()
		if !ok {
			continue
		}
		dg.enqueueDatagram(b[n:])
	}
}

// ReceivedSettings returns a channel that is closed once the peer's SETTINGS frame was received.
// Settings can be obtained from the Settings method after the channel was closed.
func (c *Conn) ReceivedSettings() <-chan struct{} { return c.receivedSettings }

// Settings returns the settings received on this connection.
// It is only valid to call this function after the channel returned by ReceivedSettings was closed.
func (c *Conn) Settings() *Settings { return c.settings }
