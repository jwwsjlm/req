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
	"net/http/httptrace"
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
	for n := 0; n <= 6; n++ {
		values := []string{"first", "", "+", "a&", "中文", "last"}[:n]
		in := url.Values{"k": slices.Clone(values), "empty": {}, "nil": nil}
		c := C().SetLogger(nil).SetCommonQueryString("k=base").SetCommonQueryParamsFromValues(in).
			SetCommonQueryString("k=drop&x=%GG").SetCommonFormDataFromValues(in)
		r := c.R().SetQueryString("k=base").SetQueryParamsFromValues(in).
			SetQueryString("k=drop&x=%GG").SetFormDataFromValues(in)
		if n > 0 {
			in["k"][0] = "changed"
		}
		for _, q := range []url.Values{c.QueryParams, r.QueryParams} {
			if len(q) != 1 || !slices.Equal(q["k"], append([]string{"base"}, values...)) {
				t.Fatalf("query n=%d got=%v", n, q)
			}
		}
		for _, f := range []url.Values{c.FormData, r.FormData} {
			if f == nil || f.Has("empty") || f.Has("nil") || f.Has("k") != (n > 0) || !slices.Equal(f["k"], values) {
				t.Fatalf("form n=%d got=%v", n, f)
			}
		}
	}
	t.Run("overlap", func(t *testing.T) {
		original := []string{"a", "b", "c", "d", "", "中"}
		for n := 0; n <= len(original); n++ {
			for start := 0; start <= len(original); start++ {
				for end := start; end <= len(original); end++ {
					buf := slices.Clone(original)
					r := &Request{QueryParams: url.Values{"k": buf[:n]}}
					r.SetQueryParamsFromValues(url.Values{"k": buf[start:end]})
					want := slices.Concat(original[:n], original[start:end])
					if got := r.QueryParams["k"]; !slices.Equal(got, want) {
						t.Fatalf("prefix=%d input=[%d:%d] got=%q want=%q", n, start, end, got, want)
					}
				}
			}
		}
		buf := []string{"a", "b", "c", "d"}
		src := url.Values{"a": buf[:1], "b": buf[1:]}
		c := C().SetCommonFormDataFromValues(src).SetCommonFormDataFromValues(url.Values{"a": {"new"}})
		if !slices.Equal(buf, []string{"a", "b", "c", "d"}) || !slices.Equal(c.FormData["b"], []string{"b", "c", "d"}) {
			t.Fatalf("overwrote another key or input: %q %q", c.FormData, buf)
		}
	})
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
			value := strings.Repeat("/ +%中", n)
			c := C().SetScheme(scheme).SetCommonQueryString("  k=1&k=2&q=default  ").
				SetCommonQueryParams(map[string]string{"v": value})
			q := url.Values{"q": {value, "", "last"}}
			r := c.R().SetQueryString(" " + q.Encode() + " ")
			r.RawURL = "example.test/p"
			if err := parseRequestURL(c, r); err != nil || r.URL.Host != "example.test" || r.URL.Scheme != scheme ||
				!slices.Equal(r.URL.Query()["q"], q["q"]) || !slices.Equal(r.URL.Query()["k"], []string{"1", "2"}) ||
				!slices.Equal(r.URL.Query()["v"], []string{value}) {
				t.Fatalf("n=%d scheme=%s url=%v err=%v", n, scheme, r.URL, err)
			}
		}
	}
}

func TestHistoricalPathTemplates(t *testing.T) {
	c := C().SetCommonPathParams(map[string]string{"k": "escaped", "v": "a/b"}).
		SetCommonPathRawParams(map[string]string{"k": "raw/path"})
	r := c.Get("https://example.test/{k}/{v}")
	if err := parseRequestURL(c, r); err != nil || r.URL.EscapedPath() != "/raw/path/a%2Fb" {
		t.Fatalf("path defaults: url=%v err=%v", r.URL, err)
	}
	for _, local := range []string{"", "v/t", "+% %", "中文", "{x}"} {
		for _, key := range []string{"", "x", "a{b", "a}b", "{a}", "a}{b"} {
			for _, raw := range []bool{true, false} {
				for _, count := range []int{0, 1, 2, 7} {
					c := C().SetCommonPathParam(key, "ignored").SetCommonPathParam("y", "tail")
					r := c.R().SetPathParam(key, local)
					want := url.PathEscape(local)
					if raw {
						r.SetPathRawParam(key, "raw/x")
						want = "raw/x"
					}
					r.RawURL = "https://example.test" + strings.Repeat("/{"+key+"}", count) + "/end"
					if err := parseRequestURL(c, r); err != nil || r.URL.EscapedPath() != strings.Repeat("/"+want, count)+"/end" {
						t.Fatalf("raw=%v key=%q value=%q count=%d url=%v err=%v", raw, key, local, count, r.URL, err)
					}
				}
			}
		}
	}
}

type failingHeaderWriter struct{ bytes.Buffer }

func (w *failingHeaderWriter) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("X-List")) {
		return 0, io.ErrClosedPipe
	}
	return w.Buffer.Write(p)
}

func (w *failingHeaderWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func TestHistoricalHeaders(t *testing.T) {
	t.Run("wire", func(t *testing.T) {
		for _, ordered := range []bool{false, true} {
			for _, traced := range []bool{false, true} {
				req, _ := http.NewRequest("GET", "http://example.test/", nil)
				req.Header["X-List"] = []string{"one", "  two\t", "three "}
				if ordered {
					req.Header[HeaderOderKey] = []string{"X-List", "Host", "User-Agent"}
				}
				var seen []string
				if traced {
					req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
						WroteHeaderField: func(key string, values []string) {
							if key == "X-List" {
								seen = slices.Clone(values)
							}
						},
					}))
				}
				pc := &persistConn{t: T()}
				var buf bytes.Buffer
				if err := pc.writeRequest(req, &buf, false, nil, nil); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(buf.String(), "X-List: one\r\nX-List: two\r\nX-List: three\r\n") ||
					traced && !slices.Equal(seen, []string{"one", "two", "three"}) ||
					!slices.Equal(req.Header["X-List"], []string{"one", "  two\t", "three "}) {
					t.Errorf("ordered=%v traced=%v input=%q trace=%q wire=%q", ordered, traced, req.Header["X-List"], seen, buf.String())
				}
				if err := pc.writeRequest(req, new(failingHeaderWriter), false, nil, nil); err != io.ErrClosedPipe {
					t.Errorf("ordered=%v traced=%v write err=%v", ordered, traced, err)
				}
			}
		}
	})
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
	for _, b := range [][]byte{{}, {0, 1}, []byte("<html>"), []byte("中文"), bytes.Repeat([]byte("x"), 513)} {
		for _, override := range []string{"", "text/custom"} {
			c := C()
			want := http.DetectContentType(b)
			if override != "" {
				c.SetCommonContentType(override)
				want = override
			}
			c.httpClient.Transport = HttpRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				defer req.Body.Close()
				if sent, err := io.ReadAll(req.Body); err != nil || !bytes.Equal(sent, b) {
					t.Errorf("POST size=%d sent=%d err=%v", len(b), len(sent), err)
				}
				if req.ContentLength != int64(len(b)) || req.Header.Get("Content-Type") != want {
					t.Errorf("size=%d length=%d type=%q want=%q", len(b), req.ContentLength, req.Header.Get("Content-Type"), want)
				}
				return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
			})
			r := c.Post("http://example.test").SetBodyBytes(b)
			for range 2 {
				rc, err := r.GetBody()
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(rc)
				if closeErr := rc.Close(); err != nil || closeErr != nil || !bytes.Equal(got, b) || r.RawRequest != nil {
					t.Fatalf("unsent POST size=%d got=%d read=%v close=%v", len(b), len(got), err, closeErr)
				}
			}
			if resp := r.Do(); resp.Err != nil {
				t.Fatal(resp.Err)
			}
		}
	}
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
	for _, value := range []string{"", "a\"b", "\\", "\t\n", "中文", "\xff"} {
		file := &FileUpload{ParamName: "part", FileName: value, ExtraContentDisposition: new(ContentDisposition).Add("x", value).Add("x", "")}
		want := `form-data; name="part"`
		if value != "" {
			want += "; filename=" + strconv.Quote(value)
		}
		want += "; x=" + strconv.Quote(value) + `; x=""`
		if got := createMultipartHeader(file, "").Get("Content-Disposition"); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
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
	for _, sizes := range [][]int64{{maxInt64}, {maxInt64 - 200}, {maxInt64 / 2, maxInt64 / 2}, {maxInt64, maxInt64, 10}} {
		c := C()
		r := c.R()
		for _, size := range sizes {
			r.SetFileUpload(FileUpload{ParamName: "f", FileName: "a", FileSize: size, ContentType: "text/plain",
				GetFileContent: func() (io.ReadCloser, error) { t.Fatal("size calculation opened file"); return nil, nil }})
		}
		if err := handleMultiPart(c, r); err != nil || r.contentLength != -1 {
			t.Errorf("sizes=%v length=%d err=%v", sizes, r.contentLength, err)
		}
	}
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

func TestHistoricalMultipartReaders(t *testing.T) {
	for n := 1; n <= 5; n++ {
		r := C().R()
		for i := range n {
			r.SetFileReader("f", "a.txt", strings.NewReader(strconv.Itoa(i)))
		}
		for i, file := range r.uploadFiles {
			rc, err := file.GetFileContent()
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil || string(data) != strconv.Itoa(i) {
				t.Errorf("file %d/%d got %q, err %v", i, n, data, err)
			}
		}
		for _, req := range []*Request{r, C().R().SetMultipartField("f", "a", "text/plain", strings.NewReader("a"))} {
			_, err := req.SetBodyString("ignored").SetRetryCount(n).Post("://")
			if !errors.Is(err, errRetryableWithUnReplayableBody) {
				t.Errorf("one-shot upload lost its retry guard: %v", err)
			}
		}
	}
}
