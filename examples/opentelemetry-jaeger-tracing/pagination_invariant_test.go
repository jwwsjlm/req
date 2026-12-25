//go:build reqinvariants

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

// X16 in docs/19-invariants.md records the current result, not the desired maximum.
func TestPaginationInvariant(t *testing.T) {
	old := githubClient
	defer func() { githubClient = old }()
	githubClient = github.NewClient()
	c := githubClient.GetClient()
	var first [100]github.Repo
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
	repo, err := findMostPopularRepo(t.Context(), "u")
	if err != nil || calls != 2 || repo == nil || repo.Star != 0 {
		t.Fatalf("pages %d, repo %+v, err %v", calls, repo, err)
	}
}
