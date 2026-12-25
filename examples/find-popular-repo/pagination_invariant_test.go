//go:build reqinvariants

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/jwwsjlm/req/v3"
)

// X15 in docs/19-invariants.md records the current result, not the desired maximum.
func TestPaginationInvariant(t *testing.T) {
	c := req.DefaultClient().GetClient()
	old := c.Transport
	defer func() { c.Transport = old }()
	var first [100]Repo
	for i := range first {
		first[i].Name = strconv.Itoa(i)
	}
	page, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.Transport = req.HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var data []byte
		switch r.URL.Query().Get("page") {
		case "1":
			data = page
		case "2":
			data = []byte(`[{"name":"best","stargazers_count":1}]`)
		default:
			t.Fatalf("unexpected page %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	_, stars, err := findTheMostPopularRepo("u")
	if err != nil || calls != 1 || stars != 0 {
		t.Fatalf("pages %d, stars %d, err %v", calls, stars, err)
	}
}
