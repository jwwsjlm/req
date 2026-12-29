// Copyright 2012 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license described in THIRD_PARTY_NOTICES.md.

package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http/httptrace"
	"time"

	reqtls "github.com/jwwsjlm/req/v3/pkg/tls"
)

type TLSHandshakeTimeoutError struct{}

func (TLSHandshakeTimeoutError) Timeout() bool   { return true }
func (TLSHandshakeTimeoutError) Temporary() bool { return true }
func (TLSHandshakeTimeoutError) Error() string   { return "net/http: TLS handshake timeout" }

func Dial(ctx context.Context, opts *Options, network, addr string) (net.Conn, error) {
	if opts.DialContext == nil {
		return (&net.Dialer{Resolver: opts.Resolver}).DialContext(ctx, network, addr)
	}
	c, err := opts.DialContext(ctx, network, addr)
	if c == nil && err == nil {
		err = errors.New("net/http: Transport.DialContext hook returned (nil, nil)")
	}
	return c, err
}

func handshakeContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout != 0 {
		return context.WithTimeoutCause(ctx, timeout, TLSHandshakeTimeoutError{})
	}
	return context.WithCancel(ctx)
}

func handshakeStart(trace *httptrace.ClientTrace) {
	if trace != nil && trace.TLSHandshakeStart != nil {
		trace.TLSHandshakeStart()
	}
}

func handshakeDone(trace *httptrace.ClientTrace, state *tls.ConnectionState, err error) {
	if trace != nil && trace.TLSHandshakeDone != nil {
		if err != nil {
			trace.TLSHandshakeDone(tls.ConnectionState{}, err)
		} else {
			trace.TLSHandshakeDone(*state, nil)
		}
	}
}

// Handshake also completes lazy TLS connections returned by DialTLSContext.
func Handshake(ctx context.Context, trace *httptrace.ClientTrace, conn reqtls.Conn, timeout time.Duration) (*tls.ConnectionState, error) {
	if timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = handshakeContext(ctx, timeout)
		defer cancel()
	}
	handshakeStart(trace)
	err := conn.HandshakeContext(ctx)
	if err != nil {
		if context.Cause(ctx) == (TLSHandshakeTimeoutError{}) {
			err = TLSHandshakeTimeoutError{}
		}
		go conn.Close()
		handshakeDone(trace, nil, err)
		return nil, err
	}
	state := conn.ConnectionState()
	handshakeDone(trace, &state, nil)
	return &state, nil
}

// CustomHandshake transfers the plain connection to the hook only on success.
func CustomHandshake(ctx context.Context, trace *httptrace.ClientTrace, opts *Options, host string, plain net.Conn, requireTLS bool) (net.Conn, *tls.ConnectionState, error) {
	hookCtx, cancel := handshakeContext(ctx, opts.TLSHandshakeTimeout)
	defer cancel()
	handshakeStart(trace)
	type result struct {
		conn  net.Conn
		state *tls.ConnectionState
		err   error
	}
	results := make(chan result)
	handshake := opts.TLSHandshakeContext
	go func() {
		conn, state, err := handshake(hookCtx, host, plain)
		select {
		case results <- result{conn, state, err}:
		case <-hookCtx.Done():
			if conn != nil {
				conn.Close()
			}
		}
	}()

	var r result
	select {
	case r = <-results:
		if r.err == nil && (r.conn == nil || r.state == nil) {
			r.err = errors.New("net/http: TLSHandshakeContext hook returned an incomplete result")
		}
		if _, ok := r.conn.(reqtls.Conn); requireTLS && !ok && r.err == nil {
			r.err = errors.New("net/http: TLSHandshakeContext hook returned a connection without TLS state support")
		}
	case <-hookCtx.Done():
		r.err = hookCtx.Err()
	}
	if context.Cause(hookCtx) == (TLSHandshakeTimeoutError{}) {
		r.err = TLSHandshakeTimeoutError{}
	}
	if r.err != nil {
		plain.Close()
		if r.conn != nil {
			r.conn.Close()
		}
		r.conn, r.state = nil, nil
	}
	handshakeDone(trace, r.state, r.err)
	return r.conn, r.state, r.err
}
