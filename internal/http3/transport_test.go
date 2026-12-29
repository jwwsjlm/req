package http3

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jwwsjlm/req/v3/internal/testcert"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/quicvarint"
)

func TestH3SettingBounds(t *testing.T) {
	dialed := errors.New("dialed")
	tr := &Transport{Dial: func(context.Context, string, *tls.Config, *quic.Config) (*quic.Conn, error) {
		return nil, dialed
	}}
	defer tr.Close()
	check := func(valid bool) {
		t.Helper()
		err := tr.AddConn(t.Context(), "example.test:443")
		if err == nil || errors.Is(err, dialed) != valid {
			t.Errorf("valid=%t settings=%v limit=%d err=%v", valid, tr.AdditionalSettings, tr.MaxResponseHeaderBytes, err)
		}
	}
	const max = quicvarint.Max
	for _, n := range []uint64{0, 63, 64, 16383, 16384, 1 << 30, max, max + 1, ^uint64(0)} {
		tr.AdditionalSettings = map[uint64]uint64{0x40: n}
		check(n <= max)
		tr.AdditionalSettings = map[uint64]uint64{n: 1}
		check(n <= max)
	}
	tr.AdditionalSettings = map[uint64]uint64{settingMaxFieldSectionSize: 1}
	check(false)
	for _, id := range []uint64{settingExtendedConnect, settingDatagram} {
		for _, enabled := range []bool{false, true} {
			tr.EnableExtendedConnect, tr.EnableDatagrams = enabled, enabled
			for _, value := range []uint64{0, 1, 2} {
				tr.AdditionalSettings = map[uint64]uint64{id: value}
				check(!enabled && value < 2)
			}
		}
	}
	if strconv.IntSize == 64 {
		tr.AdditionalSettings = nil
		for _, size := range []uint64{max, max + 1} {
			tr.MaxResponseHeaderBytes = int(size)
			check(size == max)
		}
	}
}

func TestTransportInit(t *testing.T) {
	tr := &Transport{}
	defer tr.Close()
	// Trigger init by calling RoundTrip with invalid request
	// This tests that init() doesn't panic
	_, err := tr.RoundTrip(&http.Request{})
	if err == nil {
		t.Fatal("expected error for nil URL")
	}
}

func TestTransportInitWithDatagrams(t *testing.T) {
	tr := &Transport{
		EnableDatagrams: true,
		QUICConfig: &quic.Config{
			EnableDatagrams: true,
		},
	}
	defer tr.Close()
	_, err := tr.RoundTrip(&http.Request{})
	if err == nil {
		t.Fatal("expected error for nil URL")
	}
}

func TestClosedBeforeInit(t *testing.T) {
	for _, preconnect := range []bool{false, true} {
		tr := &Transport{}
		tr.Close()
		defer tr.Close()
		var err error
		if preconnect {
			err = tr.AddConn(t.Context(), "example.test")
		} else {
			req, _ := http.NewRequest("GET", "https://example.test/", nil)
			_, err = tr.RoundTripOnlyCachedConn(req)
		}
		if err != ErrTransportClosed || len(tr.clients) != 0 {
			t.Errorf("preconnect=%t err=%v clients=%d", preconnect, err, len(tr.clients))
		}
	}
}

func TestTransportInitDatagramMismatch(t *testing.T) {
	tr := &Transport{
		EnableDatagrams: true,
		QUICConfig: &quic.Config{
			EnableDatagrams: false,
		},
	}
	_, err := tr.RoundTrip(&http.Request{})
	if err == nil || err.Error() != "HTTP Datagrams enabled, but QUIC Datagrams disabled" {
		t.Fatalf("expected datagram mismatch error, got: %v", err)
	}
}

func TestRawClientConnType(t *testing.T) {
	// Test that RawClientConn embeds ClientConn correctly
	// This is a compile-time type check
	type hasClientConn interface {
		RoundTrip(*http.Request) (*http.Response, error)
	}
	// Verify RawClientConn satisfies the same interface as ClientConn
	var _ hasClientConn = (*RawClientConn)(nil)
	var _ hasClientConn = (*ClientConn)(nil)
}

// TestNewClientConnAndRawClientConn tests the creation of client connections
func TestNewClientConnAndRawClientConn(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	// Create TLS config from test certificates
	cert, err := tls.X509KeyPair(testcert.LocalhostCert, testcert.LocalhostKey)
	if err != nil {
		t.Fatalf("failed to load test cert: %v", err)
	}
	serverTLSConfig := &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h3"},
	}

	// Start QUIC listener
	listener, err := quic.ListenAddr("127.0.0.1:0", serverTLSConfig, &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatalf("failed to start QUIC listener: %v", err)
	}
	defer listener.Close()

	serverAddr := listener.Addr().String()

	// Accept connections in background
	go func() {
		for {
			conn, err := listener.Accept(context.Background())
			if err != nil {
				return
			}
			conn.CloseWithError(0, "test done")
		}
	}()

	// Create client transport
	clientTLSConfig := &tls.Config{
		InsecureSkipVerify: true,
		NextProtos:         []string{"h3"},
	}

	tr := &Transport{
		TLSClientConfig: clientTLSConfig,
		QUICConfig: &quic.Config{
			MaxIdleTimeout:  5 * time.Second,
			EnableDatagrams: true,
		},
		EnableDatagrams:       true,
		EnableExtendedConnect: true,
		AdditionalSettings: map[uint64]uint64{
			0xffd277: 1,
		},
		MaxResponseHeaderBytes: 262144,
	}
	defer tr.Close()

	// Test dialing a QUIC connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	quicConn, err := quic.DialAddr(ctx, serverAddr, clientTLSConfig, tr.QUICConfig)
	if err != nil {
		t.Fatalf("failed to dial QUIC: %v", err)
	}
	defer quicConn.CloseWithError(0, "")

	// Test NewClientConn
	clientConn := tr.NewClientConn(quicConn)
	if clientConn == nil {
		t.Fatal("NewClientConn returned nil")
	}

	// Test NewRawClientConn with a new connection
	quicConn2, err := quic.DialAddr(ctx, serverAddr, clientTLSConfig, tr.QUICConfig)
	if err != nil {
		t.Fatalf("failed to dial QUIC for raw conn: %v", err)
	}
	defer quicConn2.CloseWithError(0, "")

	rawConn := tr.NewRawClientConn(quicConn2)
	if rawConn == nil {
		t.Fatal("NewRawClientConn returned nil")
	}
	if rawConn.ClientConn == nil {
		t.Fatal("RawClientConn.ClientConn is nil")
	}
	for _, cc := range []*ClientConn{clientConn, rawConn.ClientConn} {
		s := cc.settings
		if !s.Datagram || !s.ExtendedConnect || s.Other[0xffd277] != 1 || s.MaxFieldSectionSize != 262144 {
			t.Errorf("unexpected client settings: %+v", s)
		}
	}
}
