package http3

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"

	reqheader "github.com/jwwsjlm/req/v3/internal/header"
	"github.com/jwwsjlm/req/v3/internal/netutil"
	"github.com/jwwsjlm/req/v3/internal/transport"
	"github.com/quic-go/quic-go"
)

// Settings are HTTP/3 settings that apply to the underlying connection.
type Settings struct {
	// Support for HTTP/3 datagrams (RFC 9297)
	EnableDatagrams bool
	// Extended CONNECT, RFC 9220
	EnableExtendedConnect bool
	// Other settings, defined by the application
	Other map[uint64]uint64
}

// RoundTripOpt are options for the Transport.RoundTripOpt method.
type RoundTripOpt struct {
	// OnlyCachedConn controls whether the Transport may create a new QUIC connection.
	// If set true and no cached connection is available, RoundTripOpt will return ErrNoCachedConn.
	OnlyCachedConn bool
}

type roundTripperWithCount struct {
	cancel     context.CancelFunc
	dialing    chan struct{} // closed as soon as quic.Dial(Early) returned
	dialErr    error
	conn       *quic.Conn
	clientConn *ClientConn

	useCount atomic.Int64
}

func (r *roundTripperWithCount) Close() error {
	r.cancel()
	<-r.dialing
	if r.conn != nil {
		return r.conn.CloseWithError(0, "")
	}
	return nil
}

// Transport implements the http.RoundTripper interface
type Transport struct {
	*transport.Options
	// TLSClientConfig specifies the TLS configuration to use with
	// tls.Client. If nil, the default configuration is used.
	TLSClientConfig *tls.Config

	// QUICConfig is the quic.Config used for dialing new connections.
	// If nil, reasonable default values will be used.
	QUICConfig *quic.Config

	// Dial specifies an optional dial function for creating QUIC
	// connections for requests.
	// If Dial is nil each pooled QUIC connection owns its UDP socket.
	Dial func(ctx context.Context, addr string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error)

	// Resolver optionally resolves hostnames before QUIC dialing.
	Resolver *net.Resolver

	// Enable support for HTTP/3 datagrams (RFC 9297).
	// If a QUICConfig is set, datagram support also needs to be enabled on the QUIC layer by setting EnableDatagrams.
	EnableDatagrams bool

	// Enable Extended CONNECT (RFC 9220).
	EnableExtendedConnect bool

	// Additional HTTP/3 settings.
	// It is invalid to specify any settings defined by RFC 9114 (HTTP/3) and RFC 9297 (HTTP Datagrams).
	AdditionalSettings map[uint64]uint64

	// MaxResponseHeaderBytes specifies a limit on how many response bytes are
	// allowed in the server's response header.
	// Zero means to use a default limit.
	MaxResponseHeaderBytes int

	Logger *slog.Logger

	mutex sync.Mutex

	initOnce sync.Once
	initErr  error

	clients map[string]*roundTripperWithCount
	closed  atomic.Bool
}

var (
	_ http.RoundTripper = &Transport{}
	_ io.Closer         = &Transport{}
)

var (
	// ErrNoCachedConn is returned when Transport.OnlyCachedConn is set
	ErrNoCachedConn = errors.New("http3: no cached connection was available")
	// ErrTransportClosed is returned when attempting to use a closed Transport
	ErrTransportClosed = errors.New("http3: transport is closed")
)

func (t *Transport) init() error {
	t.initOnce.Do(func() { t.initErr = t.initTransport() })
	return t.initErr
}

func (t *Transport) initTransport() error {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.closed.Load() {
		return ErrTransportClosed
	}
	if t.QUICConfig == nil {
		t.QUICConfig = defaultQuicConfig.Clone()
		t.QUICConfig.EnableDatagrams = t.EnableDatagrams
	}
	if t.EnableDatagrams && !t.QUICConfig.EnableDatagrams {
		return errors.New("HTTP Datagrams enabled, but QUIC Datagrams disabled")
	}
	if len(t.QUICConfig.Versions) == 0 {
		t.QUICConfig = t.QUICConfig.Clone()
		t.QUICConfig.Versions = []quic.Version{quic.SupportedVersions()[0]}
	}
	if len(t.QUICConfig.Versions) != 1 {
		return errors.New("can only use a single QUIC version for dialing a HTTP/3 connection")
	}
	if t.QUICConfig.MaxIncomingStreams == 0 {
		t.QUICConfig.MaxIncomingStreams = -1 // don't allow any bidirectional streams
	}
	return nil
}

// RoundTripOpt is like RoundTrip, but takes options.
func (t *Transport) RoundTripOpt(req *http.Request, opt RoundTripOpt) (*http.Response, error) {
	if err := t.validateRequest(req); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	return t.doRoundTripOpt(req, opt, false)
}

func (t *Transport) validateRequest(req *http.Request) error {
	if err := t.init(); err != nil {
		return err
	}

	if req.URL == nil {
		return errors.New("http3: nil Request.URL")
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("http3: unsupported protocol scheme: %s", req.URL.Scheme)
	}
	if req.URL.Host == "" {
		return errors.New("http3: no Host in request URL")
	}
	if req.Header == nil {
		return errors.New("http3: nil Request.Header")
	}
	if req.Method != "" && !reqheader.ValidMethod(req.Method) {
		return fmt.Errorf("http3: invalid method %q", req.Method)
	}
	if err := reqheader.Validate(req.Header); err != "" {
		return fmt.Errorf("http3: invalid http header %s", err)
	}
	return nil
}

func (t *Transport) doRoundTripOpt(req *http.Request, opt RoundTripOpt, isRetried bool) (*http.Response, error) {
	hostname := netutil.AuthorityAddr("https", req.URL.Host)
	trace := httptrace.ContextClientTrace(req.Context())
	traceGetConn(trace, hostname)
	cl, isReused, err := t.getClient(req.Context(), hostname, opt.OnlyCachedConn)
	if err != ErrNoCachedConn && t.Options != nil && t.Debugf != nil {
		t.Debugf("HTTP/3 %s %s", req.Method, req.URL.String())
	}
	if err != nil {
		// A cache miss leaves an untouched body for the next protocol.
		if err != ErrNoCachedConn && req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}

	traceGotConn(trace, cl.conn, isReused)
	closeBody := requestCloser(req)
	rsp, err := cl.clientConn.roundTrip(req, closeBody)
	t.release(cl)
	if err == nil {
		return rsp, nil
	}
	if cl.conn.Context().Err() != nil || errors.Is(err, errGoAway) {
		t.removeClient(hostname, cl)
	}
	if isRetried || req.Context().Err() != nil {
		closeBody()
		return nil, err
	}
	var connErr *errConnUnusable
	if errors.As(err, &connErr) {
		// Opening the stream failed before the original body was used.
		return t.doRoundTripOpt(req, opt, true)
	}
	closeBody()
	var e *Error
	if !errors.As(err, &e) || e.ErrorCode != ErrCodeRequestRejected {
		return nil, err
	}
	if req.Body == nil || req.Body == http.NoBody {
		return t.doRoundTripOpt(req, opt, true)
	}
	if req.GetBody == nil {
		return nil, fmt.Errorf("http3: Transport: cannot retry err [%w] after Request.Body was written; define Request.GetBody to avoid this error", err)
	}
	replay := *req
	replay.Body, err = req.GetBody()
	if err != nil {
		return nil, err
	}
	rsp, err = t.doRoundTripOpt(&replay, opt, true)
	if err == ErrNoCachedConn && replay.Body != nil {
		replay.Body.Close() // Only the original body belongs to the caller on a miss.
	}
	return rsp, err
}

// RoundTrip does a round trip.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.RoundTripOpt(req, RoundTripOpt{})
}

// RoundTripOnlyCachedConn round trip only cached conn.
func (t *Transport) RoundTripOnlyCachedConn(req *http.Request) (*http.Response, error) {
	return t.RoundTripOpt(req, RoundTripOpt{OnlyCachedConn: true})
}

// AddConn add a http3 connection, dial new conn if not exists.
func (t *Transport) AddConn(ctx context.Context, addr string) error {
	if err := t.init(); err != nil {
		return err
	}
	addr = netutil.AuthorityAddr("https", addr)
	cl, _, err := t.getClient(ctx, addr, false)
	if err == nil {
		t.release(cl)
	}
	return err
}

func (t *Transport) getClient(ctx context.Context, hostname string, onlyCached bool) (rtc *roundTripperWithCount, isReused bool, err error) {
	cl, reused, err := t.reserveClient(ctx, hostname, onlyCached)
	if err != nil {
		return nil, false, err
	}
	select {
	case <-cl.dialing:
		if cl.dialErr == nil {
			return cl, reused, nil
		}
		t.removeClient(hostname, cl)
		err = cl.dialErr
	case <-ctx.Done():
		err = context.Cause(ctx)
	}
	t.release(cl)
	return nil, false, err
}

func (t *Transport) reserveClient(ctx context.Context, hostname string, onlyCached bool) (rtc *roundTripperWithCount, isReused bool, err error) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.closed.Load() {
		return nil, false, ErrTransportClosed
	}

	if t.clients == nil {
		t.clients = make(map[string]*roundTripperWithCount)
	}

	cl, ok := t.clients[hostname]
	if !ok {
		if onlyCached {
			return nil, false, ErrNoCachedConn
		}
		ctx, cancel := context.WithCancel(ctx)
		cl = &roundTripperWithCount{
			dialing: make(chan struct{}),
			cancel:  cancel,
		}
		go func() {
			defer close(cl.dialing)
			defer cancel()
			conn, rt, err := t.dial(ctx, hostname)
			if err != nil {
				cl.dialErr = err
				return
			}
			cl.conn = conn
			cl.clientConn = rt
		}()
		t.clients[hostname] = cl
	}
	select {
	case <-cl.dialing:
		if cl.dialErr == nil {
			select {
			case <-cl.conn.HandshakeComplete():
				isReused = true
			default:
			}
		}
	default:
	}
	cl.useCount.Add(1)
	return cl, isReused, nil
}

func (t *Transport) settings() settingsFrame {
	maxBytes := t.MaxResponseHeaderBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxResponseHeaderBytes
	}
	return settingsFrame{
		Datagram: t.EnableDatagrams, ExtendedConnect: t.EnableExtendedConnect,
		Other: t.AdditionalSettings, MaxFieldSectionSize: int64(maxBytes),
	}
}

func (t *Transport) dial(ctx context.Context, hostname string) (*quic.Conn, *ClientConn, error) {
	if err := t.settings().validate(); err != nil {
		return nil, nil, err
	}
	var tlsConf *tls.Config
	if t.TLSClientConfig == nil {
		tlsConf = &tls.Config{}
	} else {
		tlsConf = t.TLSClientConfig.Clone()
	}
	if tlsConf.ServerName == "" {
		sni, _, err := net.SplitHostPort(hostname)
		if err != nil {
			// It's ok if net.SplitHostPort returns an error - it could be a hostname/IP address without a port.
			sni = hostname
		}
		tlsConf.ServerName = sni
	}
	// Replace existing ALPNs by H3
	tlsConf.NextProtos = []string{NextProtoH3}

	dial := t.Dial
	if dial == nil {
		dial = func(ctx context.Context, addr string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
			network := "udp"
			udpAddr, err := t.resolveUDPAddr(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			trace := httptrace.ContextClientTrace(ctx)
			traceConnectStart(trace, network, udpAddr.String())
			traceTLSHandshakeStart(trace)
			// DialAddrEarly owns the socket until this pooled QUIC connection closes.
			conn, err := quic.DialAddrEarly(ctx, udpAddr.String(), tlsCfg, cfg)
			var state tls.ConnectionState
			if conn != nil {
				state = conn.ConnectionState().TLS
			}
			traceTLSHandshakeDone(trace, state, err)
			traceConnectDone(trace, network, udpAddr.String(), err)
			return conn, err
		}
	}
	conn, err := dial(ctx, hostname, tlsConf, t.QUICConfig)
	if err != nil {
		return nil, nil, err
	}
	return conn, t.NewClientConn(conn), nil
}

// startUnidirectionalStreamAcceptLoop starts a goroutine that accepts incoming
// unidirectional streams and passes them to the clientConn for handling.
func startUnidirectionalStreamAcceptLoop(conn *quic.Conn, cc *ClientConn) {
	go func() {
		for {
			str, err := conn.AcceptUniStream(context.Background())
			if err != nil {
				return
			}
			go cc.conn.handleUnidirectionalStream(str)
		}
	}()
}

func (t *Transport) resolveUDPAddr(ctx context.Context, network, addr string) (*net.UDPAddr, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := net.LookupPort(network, portStr)
	if err != nil {
		return nil, err
	}
	resolver := t.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ipAddrs, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	addrs := addrList(ipAddrs)
	ip := addrs.forResolve(network, addr)
	return &net.UDPAddr{IP: ip.IP, Port: port, Zone: ip.Zone}, nil
}

func (t *Transport) removeClient(hostname string, cl *roundTripperWithCount) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.clients[hostname] == cl {
		delete(t.clients, hostname)
	}
}

// NewClientConn creates a new HTTP/3 client connection on top of a QUIC connection.
// Most users should use RoundTrip instead of creating a connection directly.
// Specifically, it is not needed to perform GET, POST, HEAD and CONNECT requests.
//
// Obtaining a ClientConn is only needed for more advanced use cases, such as
// using Extended CONNECT for WebTransport or the various MASQUE protocols.
func (t *Transport) NewClientConn(conn *quic.Conn) *ClientConn {
	c := t.newClientConn(conn)
	startUnidirectionalStreamAcceptLoop(conn, c)
	return c
}

// NewRawClientConn creates a new low-level HTTP/3 client connection on top of a QUIC connection.
// Unlike NewClientConn, the returned RawClientConn allows the application to take control
// of the stream accept loops, by calling HandleUnidirectionalStream for incoming unidirectional
// streams and HandleBidirectionalStream for incoming bidirectional streams.
func (t *Transport) NewRawClientConn(conn *quic.Conn) *RawClientConn {
	return &RawClientConn{ClientConn: t.newClientConn(conn)}
}

// Close closes the QUIC connections that this Transport has used.
// A Transport cannot be used after it has been closed.
func (t *Transport) Close() error {
	t.mutex.Lock()
	clients := t.clients
	t.clients = nil
	t.closed.Store(true)
	t.mutex.Unlock()
	var err error
	for _, cl := range clients {
		err = errors.Join(err, cl.Close())
	}
	return err
}

func (t *Transport) release(cl *roundTripperWithCount) {
	if cl.useCount.Add(-1) == 0 && t.closed.Load() {
		t.CloseIdleConnections()
	}
}

// CloseWhenIdle stops new dials and drains in-flight requests after HTTP/3 is disabled.
func (t *Transport) CloseWhenIdle() {
	t.closed.Store(true)
	t.CloseIdleConnections()
}

// CloseIdleConnections closes any QUIC connections in the transport's pool that are currently idle.
// An idle connection is one that was previously used for requests but is now sitting unused.
// This method does not interrupt any connections currently in use.
// It also does not affect connections obtained via NewClientConn.
func (t *Transport) CloseIdleConnections() {
	var idle []*roundTripperWithCount
	t.mutex.Lock()
	drain := t.closed.Load()
	for hostname, cl := range t.clients {
		if cl.useCount.Load() != 0 {
			continue
		}
		select {
		case <-cl.dialing:
		default:
			if drain {
				delete(t.clients, hostname)
				idle = append(idle, cl)
			}
			continue
		}
		// RoundTrip returns as soon as headers arrive. A body may still be active.
		if cl.clientConn != nil {
			c := cl.clientConn.conn
			c.streamMx.Lock()
			active := len(c.streams) > 0
			c.draining = drain
			c.streamMx.Unlock()
			if active {
				if drain {
					delete(t.clients, hostname)
				}
				continue
			}
		}
		delete(t.clients, hostname)
		idle = append(idle, cl)
	}
	t.mutex.Unlock()
	for _, cl := range idle {
		cl.Close()
	}
}
