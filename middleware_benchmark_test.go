package req

import (
	"net/url"
	"strconv"
	"testing"
)

var benchmarkParsedURL *url.URL

func BenchmarkQueryValues(b *testing.B) {
	for _, tc := range []struct{ n, batch int }{{1, 1}, {64, 1}, {64, 64}, {4096, 1}, {4096, 4096}} {
		input := url.Values{"tag": make([]string, tc.batch)}
		input["tag"][tc.batch-1] = "last"
		b.Run(strconv.Itoa(tc.n)+"/batch"+strconv.Itoa(tc.batch), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var r Request
				for range tc.n / tc.batch {
					r.SetQueryParamsFromValues(input)
				}
				if v := r.QueryParams["tag"]; len(v) != tc.n || v[tc.n-1] != "last" {
					b.Fatal("lost query values")
				}
			}
		})
	}
}

func BenchmarkMultipartHeader(b *testing.B) {
	for _, n := range []int{0, 2, 32, 256} {
		file := &FileUpload{ParamName: "part", FileName: "文件.txt"}
		if n > 0 {
			file.ExtraContentDisposition = new(ContentDisposition)
			for i := range n {
				file.ExtraContentDisposition.Add("param"+strconv.Itoa(i), "quoted \"value\"")
			}
		}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if createMultipartHeader(file, "text/plain").Get("Content-Disposition") == "" {
					b.Fatal("missing disposition")
				}
			}
		})
	}
}

func BenchmarkParseRequestURLPathDefaults(b *testing.B) {
	for _, n := range []int{0, 8, 64, 256} {
		c := C()
		for i := range n {
			c.SetCommonPathParam("item"+strconv.Itoa(i), "区域/业务组 "+strconv.Itoa(i))
		}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			r := c.Get("https://example.test/health")
			b.ReportAllocs()
			for b.Loop() {
				if err := parseRequestURL(c, r); err != nil || r.URL.Path != "/health" {
					b.Fatal(r.URL, err)
				}
			}
		})
	}
}

func BenchmarkParseRequestURLTemplate(b *testing.B) {
	for _, n := range []int{1, 8, 64, 256} {
		c := C()
		for i := range n {
			c.SetCommonPathParam("item"+strconv.Itoa(i), "区域/业务组 "+strconv.Itoa(i))
		}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			r := c.Get("https://example.test/v1/{item0}")
			b.ReportAllocs()
			for b.Loop() {
				if err := parseRequestURL(c, r); err != nil || r.URL.Path != "/v1/区域/业务组 0" {
					b.Fatal(r.URL, err)
				}
			}
		})
	}
}

func BenchmarkParseRequestURLClientQuery(b *testing.B) {
	c := C().
		SetBaseURL("https://api.example.com").
		SetCommonQueryParams(map[string]string{
			"account": "123456",
			"cursor":  "next-page-token",
			"expand":  "profile,settings",
			"filter":  "active",
			"lang":    "zh-CN",
			"limit":   "100",
			"region":  "cn-east-1",
			"sort":    "created_at",
		})
	r := c.R()
	r.RawURL = "/v1/users?source=benchmark"

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := parseRequestURL(c, r); err != nil {
			b.Fatal(err)
		}
		benchmarkParsedURL = r.URL
	}
}

func BenchmarkParseRequestURLMergedQuery(b *testing.B) {
	c := C().
		SetBaseURL("https://api.example.com").
		SetCommonQueryParams(map[string]string{
			"account": "123456",
			"cursor":  "next-page-token",
			"expand":  "profile,settings",
			"filter":  "active",
			"lang":    "zh-CN",
			"limit":   "100",
			"region":  "cn-east-1",
			"sort":    "created_at",
		})
	r := c.R().
		SetQueryParam("cursor", "request-cursor").
		SetQueryParam("filter", "verified").
		AddQueryParams("tag", "go", "http", "client")
	r.RawURL = "/v1/users?source=benchmark"

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := parseRequestURL(c, r); err != nil {
			b.Fatal(err)
		}
		benchmarkParsedURL = r.URL
	}
}
