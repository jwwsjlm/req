// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license described in THIRD_PARTY_NOTICES.md.

//go:build js && wasm

package req

import (
	"net/http"
	"strings"
	"syscall/js"
)

var jsFetchMissing = js.Global().Get("fetch").IsUndefined()
var jsFetchDisabled = js.Global().Get("process").Type() == js.TypeObject &&
	strings.HasPrefix(js.Global().Get("process").Get("argv0").String(), "node")

// A zero-value net/http transport uses Fetch in the browser.
var fetchTransport http.Transport

// RoundTrip uses the standard Fetch transport in WebAssembly browsers.
//
// RoundTrip 在浏览器 WebAssembly 环境使用标准库 Fetch，保留自定义拨号与 Node.js 的回退路径。
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.DialContext != nil || t.DialTLSContext != nil || jsFetchMissing || jsFetchDisabled {
		return t.roundTrip(req)
	}
	return fetchTransport.RoundTrip(req)
}
