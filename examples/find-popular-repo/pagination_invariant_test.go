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

func TestPaginationInvariant(t *testing.T) {
	c := req.DefaultClient().GetClient()
	old := c.Transport
	defer func() { c.Transport = old }()
	for _, n := range []int{0, 1, 99, 100, 101, 200, 201, 302} {
		repos := make([]Repo, n)
		var best Repo
		for i := range repos {
			repos[i] = Repo{Name: strconv.Itoa(i), Star: i % 100}
			if i%100 == 0 {
				repos[i].Star = 100
				best = repos[i] // Last match wins ties.
			}
		}
		calls := 0
		c.Transport = req.HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			start := calls * 100
			calls++
			if start > n || r.URL.Query().Get("page") != strconv.Itoa(calls) || r.URL.Query().Get("per_page") != "100" {
				t.Fatalf("n=%d call=%d url=%s", n, calls, r.URL)
			}
			data, err := json.Marshal(repos[start:min(n, start+100)])
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
		})
		name, stars, err := findTheMostPopularRepo("u")
		if err != nil || calls != n/100+1 || name != best.Name || stars != best.Star {
			t.Fatalf("n=%d pages=%d repo=%q stars=%d err=%v", n, calls, name, stars, err)
		}
	}
}
