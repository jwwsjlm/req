// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license described in THIRD_PARTY_NOTICES.md.

package header

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// ValidMethod checks the token grammar shared by methods and header names.
func ValidMethod(method string) bool {
	return httpguts.ValidHeaderFieldName(method)
}

// RequestTarget resolves :authority and :path before the encoder is modified.
func RequestTarget(req *http.Request, protocol string, extendedConnect bool) (host, path string, err error) {
	host = req.Host
	if host == "" {
		host = req.URL.Host
	}
	host, err = httpguts.PunycodeHostPort(host)
	if err != nil {
		return "", "", err
	}
	if !httpguts.ValidHostHeader(host) {
		return "", "", errors.New(protocol + ": invalid Host header")
	}
	if req.Method == http.MethodConnect && !extendedConnect {
		return host, "", nil
	}

	path = req.URL.RequestURI()
	if !validPseudoPath(path) {
		// Opaque URLs may include the scheme and authority (Go issue 16847).
		orig := path
		path = strings.TrimPrefix(path, req.URL.Scheme+"://"+host)
		if !validPseudoPath(path) {
			if req.URL.Opaque != "" {
				return "", "", fmt.Errorf("invalid request :path %q from URL.Opaque = %q", orig, req.URL.Opaque)
			}
			return "", "", fmt.Errorf("invalid request :path %q", orig)
		}
	}
	return host, path, nil
}

// A leading double slash is valid here too (Go issue 19103).
func validPseudoPath(path string) bool {
	return strings.HasPrefix(path, "/") || path == "*"
}

// FieldWriter buffers a group of fields only when the request specifies an order.
type FieldWriter struct {
	Emit   func(name, value string)
	Order  []string
	fields []KeyValues
}

// Add emits a single value without allocating a slice on the unordered path.
func (w *FieldWriter) Add(name, value string) {
	if len(w.Order) == 0 {
		w.Emit(name, value)
		return
	}
	w.AddValues(name, []string{value})
}

// AddValues keeps all the values of an HTTP/2 field at one sorting position.
func (w *FieldWriter) AddValues(name string, values []string) {
	if len(w.Order) != 0 {
		w.fields = append(w.fields, KeyValues{Key: name, Values: values})
		return
	}
	for _, value := range values {
		w.Emit(name, value)
	}
}

// Flush writes the current group in the requested order.
func (w *FieldWriter) Flush() {
	if len(w.fields) == 0 {
		return
	}
	SortKeyValues(w.fields, w.Order)
	for _, field := range w.fields {
		for _, value := range field.Values {
			w.Emit(field.Key, value)
		}
	}
	w.fields = w.fields[:0]
}

// Finish adds the implicit request fields before sorting regular headers.
func (w *FieldWriter) Finish(method string, length int64, gzip, didUA bool) {
	if length > 0 || length == 0 && (method == "POST" || method == "PUT" || method == "PATCH") {
		w.Add("content-length", strconv.FormatInt(length, 10))
	}
	if gzip {
		w.Add("accept-encoding", "gzip")
	}
	if !didUA {
		w.Add("user-agent", DefaultUserAgent)
	}
	w.Flush()
}
