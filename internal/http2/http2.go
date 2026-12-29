// Copyright 2014 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license described in THIRD_PARTY_NOTICES.md.

package http2

import (
	"crypto/tls"
	"errors"
	"fmt"

	wire "golang.org/x/net/http2"

	"github.com/jwwsjlm/req/v3/http2"
)

const (
	NextProtoTLS           = wire.NextProtoTLS
	initialHeaderTableSize = 4096
	initialWindowSize      = 65535
)

var errFromPeer = errors.New("received from peer")

func errorToken(code wire.ErrCode) string {
	if code > wire.ErrCodeHTTP11Required {
		return fmt.Sprintf("ERR_UNKNOWN_%d", code)
	}
	return code.String()
}

func wirePriority(p http2.PriorityParam) wire.PriorityParam {
	return wire.PriorityParam{StreamDep: p.StreamDep, Exclusive: p.Exclusive, Weight: p.Weight}
}

// mustUint31 保留负数检查；int32 本身已保证值不会超过 31 位正数上限。
func mustUint31(v int32) uint32 {
	if v < 0 {
		panic("out of range")
	}
	return uint32(v)
}

type httpError struct {
	_       incomparable
	msg     string
	timeout bool
}

func (e *httpError) Error() string { return e.msg }

func (e *httpError) Timeout() bool { return e.timeout }

func (e *httpError) Temporary() bool { return true }

var errH2Timeout error = &httpError{msg: "http2: timeout awaiting response headers", timeout: true}

type connectionStater interface {
	ConnectionState() tls.ConnectionState
}

// incomparable is a zero-width, non-comparable type. Adding it to a struct
// makes that struct also non-comparable, and generally doesn't add
// any size (as long as it's first).
type incomparable [0]func()
