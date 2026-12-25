package req

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHistoricalURL(t *testing.T) {
	for n := 0; n < 6; n++ {
		for _, scheme := range []string{"http", "https"} {
			base := scheme + "://example.test/api" + strings.Repeat("/", n)
			for _, suffix := range []string{"", "users", "/users", "?q=1"} {
				c := C().SetBaseURL(base)
				r := c.R()
				r.RawURL = suffix
				want := base
				if suffix != "" {
					want = strings.TrimRight(base, "/") + "/" + strings.TrimPrefix(suffix, "/")
				}
				if err := parseRequestURL(c, r); err != nil || r.URL.String() != want {
					t.Fatalf("base=%s suffix=%q got=%v err=%v", base, suffix, r.URL, err)
				}
			}
			c := C().SetScheme(scheme)
			value := strings.Repeat("/ +%中", n)
			q := url.Values{"q": {value, "", "last"}}
			r := c.R().SetQueryString(" " + q.Encode() + " ")
			r.RawURL = "example.test/p"
			if err := parseRequestURL(c, r); err != nil || r.URL.Host != "example.test" || r.URL.Scheme != scheme || !slices.Equal(r.URL.Query()["q"], q["q"]) {
				t.Fatalf("n=%d scheme=%s url=%v err=%v", n, scheme, r.URL, err)
			}
		}
	}
}

func TestHistoricalHeaders(t *testing.T) {
	for n := 1; n <= 8; n++ {
		values := make([]string, n, n+2)
		for i := range values {
			values[i] = strconv.Itoa(i)
		}
		want := slices.Clone(values)
		c := C()
		c.Headers = http.Header{"X-Multi": values}
		a, b := c.R(), c.R()
		for _, r := range []*Request{a, b} {
			if err := parseRequestHeader(c, r); err != nil {
				t.Fatal(err)
			}
		}
		a.Headers["X-Multi"][n-1] = "changed"
		a.Headers.Add("X-Multi", "a")
		b.Headers.Add("X-Multi", "b")
		if !slices.Equal(values, want) || !slices.Equal(b.Headers.Values("X-Multi"), append(want, "b")) || a.Headers["X-Multi"][n] != "a" {
			t.Fatalf("n=%d client=%v a=%v b=%v", n, c.Headers, a.Headers, b.Headers)
		}
	}
}

func TestHistoricalPayload(t *testing.T) {
	type Item struct{ Value string }
	for _, s := range []string{"", "a+b &", "<&>", "中文"} {
		for _, ct := range []string{"application/json", "application/xml; charset=utf-8", "application/vnd.test+json"} {
			c := C().SetCommonContentType(ct)
			v := Item{s}
			r := c.R().SetBody(v)
			r.Method = "POST"
			if err := parseRequestBody(c, r); err != nil {
				t.Fatal(err)
			}
			var got Item
			decode := json.Unmarshal
			if strings.Contains(ct, "xml") {
				decode = xml.Unmarshal
			}
			if err := decode(r.Body, &got); err != nil || got != v {
				t.Fatalf("ct=%s input=%q body=%q err=%v", ct, s, r.Body, err)
			}
		}
		c := C()
		r := c.R().EnableForceMultipart().DisableForceMultipart().SetFormData(map[string]string{"key": s})
		r.Method = "POST"
		if err := parseRequestBody(c, r); err != nil || r.Headers.Get("Content-Type") != "application/x-www-form-urlencoded" || string(r.Body) != "key="+url.QueryEscape(s) {
			t.Fatalf("form %q header=%v body=%q err=%v", s, r.Headers, r.Body, err)
		}
		for _, method := range []string{"GET", "HEAD", "OPTIONS", "POST"} {
			for _, allow := range []bool{true, false} {
				c := C()
				if !allow {
					c.DisableAllowGetMethodPayload()
				}
				r := c.R().SetBodyString(s)
				r.Method = method
				if err := parseRequestBody(c, r); err != nil {
					t.Fatal(err)
				}
				keep := method == "POST" || method == "GET" && allow
				if (r.GetBody != nil) != keep || keep && string(r.Body) != s || !keep && r.Body != nil {
					t.Fatalf("method=%s allow=%v body=%q", method, allow, r.Body)
				}
			}
		}
	}
}

func TestHistoricalMultipart(t *testing.T) {
	dir := t.TempDir()
	for _, size := range []int{0, 1, 511, 512, 513, 32769} {
		data := bytes.Repeat([]byte("z"), size)
		path := filepath.Join(dir, "sample.txt")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"bytes", "file", "reader", "callback"} {
			c := C()
			r := c.R()
			r.Method = "PATCH"
			var progress []int64
			switch mode {
			case "file":
				r.SetFile("part", path)
			case "reader":
				r.SetFileReader("part", "sample.txt", bytes.NewReader(data))
			case "callback":
				r.SetFileBytes("part", "sample.txt", data).SetUploadCallbackWithInterval(func(info UploadInfo) { progress = append(progress, info.UploadedSize) }, time.Hour)
			default:
				r.SetFileBytes("part", "sample.txt", data)
			}
			if mode != "reader" {
				r.SetFormData(map[string]string{"text": "x + y"})
			}
			if err := parseRequestBody(c, r); err != nil || r.Body != nil || r.GetBody == nil {
				t.Fatalf("size=%d mode=%s streaming setup err=%v", size, mode, err)
			}
			_, params, err := mime.ParseMediaType(r.Headers.Get("Content-Type"))
			if err != nil {
				t.Fatal(err)
			}
			for attempt := 0; attempt < 3; attempt++ {
				if mode == "reader" && attempt != 0 {
					break
				}
				r.RetryAttempt = attempt
				progress = nil
				body, err := r.GetBody()
				if err != nil {
					t.Fatal(err)
				}
				wire, err := io.ReadAll(body)
				body.Close()
				if err != nil {
					t.Fatal(err)
				}
				known := size > 0 && (mode == "file" || mode == "bytes")
				if known && r.contentLength != int64(len(wire)) || !known && r.contentLength != -1 {
					t.Fatalf("size=%d mode=%s length=%d wire=%d", size, mode, r.contentLength, len(wire))
				}
				reader := multipart.NewReader(bytes.NewReader(wire), params["boundary"])
				if mode != "reader" {
					p, err := reader.NextPart()
					if err != nil || p.FormName() != "text" {
						t.Fatalf("form part: %v", err)
					}
					v, err := io.ReadAll(p)
					if err != nil || string(v) != "x + y" {
						t.Fatalf("form=%q err=%v", v, err)
					}
				}
				p, err := reader.NextPart()
				if err != nil || p.FormName() != "part" || p.FileName() != "sample.txt" {
					t.Fatalf("file part: %v, err=%v", p, err)
				}
				got, err := io.ReadAll(p)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("size=%d mode=%s attempt=%d bytes=%d err=%v", size, mode, attempt, len(got), err)
				}
				if _, err = reader.NextPart(); err != io.EOF {
					t.Fatalf("multipart end: %v", err)
				}
				if mode == "callback" && size > 0 && !slices.Equal(progress, []int64{int64(size)}) {
					t.Fatalf("size=%d progress=%v", size, progress)
				}
			}
		}
	}
}

func TestHistoricalMultipartErrors(t *testing.T) {
	for n := 0; n < 5; n++ {
		c := C()
		r := c.R().SetFileUpload(FileUpload{ParamName: "f", FileName: "a", GetFileContent: func() (io.ReadCloser, error) { return nil, os.ErrNotExist }})
		if n > 0 {
			r.SetOrderedFormData(make([]string, 2*n)...)
		}
		if err := handleMultiPart(c, r); err != nil {
			t.Fatal(err)
		}
		body, err := r.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, body)
		body.Close()
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("fields=%d err=%v", n, err)
		}
		r = c.R().EnableForceMultipart().SetOrderedFormData(make([]string, 2*n+1)...)
		if err := handleMultiPart(c, r); !errors.Is(err, errBadOrderedFormData) {
			t.Fatalf("fields=%d err=%v", n, err)
		}
		if n > 0 {
			_, err := c.R().SetRetryCount(n).SetFileReader("f", "a", strings.NewReader("x")).Post("://")
			if !errors.Is(err, errRetryableWithUnReplayableBody) {
				t.Fatalf("retries=%d err=%v", n, err)
			}
		}
	}
	for mask := 0; mask < 7; mask++ {
		var f FileUpload
		if mask&1 != 0 {
			f.ParamName = "file"
		}
		if mask&2 != 0 {
			f.FileName = "name"
		}
		if mask&4 != 0 {
			f.GetFileContent = func() (io.ReadCloser, error) { return http.NoBody, nil }
		}
		r := C().R().SetFileUpload(f)
		for i, e := range []error{errMissingParamName, errMissingFileName, errMissingFileContent} {
			if errors.Is(r.error, e) != (mask&(1<<i) == 0) || len(r.uploadFiles) != 0 {
				t.Fatalf("mask=%d error=%v", mask, r.error)
			}
		}
	}
}
