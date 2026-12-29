package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"

	"opentelemetry-jaeger-tracing/github"

	"github.com/jwwsjlm/req/v3"
)

func TestPaginationInvariant(t *testing.T) {
	old := githubClient
	defer func() { githubClient = old }()
	githubClient = github.NewClient()
	c := githubClient.GetClient()
	for _, n := range []int{0, 1, 99, 100, 101, 200, 201, 302} {
		repos := make([]github.Repo, n)
		var best github.Repo
		for i := range repos {
			repos[i] = github.Repo{Name: strconv.Itoa(i), Star: i % 100}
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
		got, err := findMostPopularRepo(t.Context(), "u")
		if calls != n/100+1 || (err != nil) != (n == 0) || n > 0 && (got == nil || got.Name != best.Name || got.Star != best.Star) {
			t.Fatalf("n=%d pages=%d repo=%+v err=%v", n, calls, got, err)
		}
	}
}
