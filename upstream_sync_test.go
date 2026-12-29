package req

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jwwsjlm/req/v3/http2"
	utls "github.com/refraction-networking/utls"
)

func TestHistoricalDigestFields(t *testing.T) {
	const quoted = "Digest realm=\"a,\\\"\tb\""
	if s := digestWhitespace(quoted + ",\tnonce=\"n\""); s != quoted+", nonce=\"n\"" {
		t.Errorf("changed quoted text: %q", s)
	}
	for _, separator := range []string{",", ", ", ",\t"} {
		for _, algorithm := range []string{"MD5", `"MD5"`} {
			for _, qop := range []string{"", "auth", "future, auth", "auth, auth-int"} {
				parts := []string{`realm="a,b"`, `nonce="n"`, "algorithm=" + algorithm, `extension="ignored"`}
				if qop != "" {
					parts = append(parts, `qop="`+qop+`"`)
				}
				h := make(http.Header)
				h.Add("WWW-Authenticate", `Digest realm="missing nonce"`)
				if _, err := findDigestChallenge(h); err == nil {
					t.Fatal("accepted an incomplete challenge")
				}
				h.Add("WWW-Authenticate", "Digest "+strings.Join(parts, separator))
				got, err := findDigestChallenge(h)
				if err != nil || got.Realm != "a,b" || got.Nonce != "n" || got.Algorithm != "MD5" ||
					qop == "" && len(got.QOP) != 0 || qop != "" && !slices.Contains(got.QOP, "auth") {
					t.Errorf("fields=%q got=%+v err=%v", h, got, err)
				}
			}
		}
	}
}

func TestHistoricalTLSConfig(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Proto)
	}))
	server.EnableHTTP2 = true
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	for _, proto := range []int{1, 2} {
		for _, mode := range []string{"standard", "preset", "dial"} {
			for _, trusted := range []bool{false, true} {
				roots := x509.NewCertPool()
				if trusted {
					roots.AddCert(server.Certificate())
				}
				c := C().SetTimeout(3 * time.Second)
				if mode == "preset" {
					c.SetTLSFingerprintChrome()
				}
				tr := c.Transport.SetProxy(nil).SetTLSClientConfig(&tls.Config{RootCAs: roots})
				if mode == "dial" {
					tr.SetDialTLS(func(ctx context.Context, network, addr string) (net.Conn, error) {
						raw, err := new(net.Dialer).DialContext(ctx, network, addr)
						if err != nil {
							return nil, err
						}
						versions := []string{"http/1.1", "h2"}
						return tls.Client(raw, &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, NextProtos: versions[proto-1 : proto]}), nil
					})
				}
				if proto == 1 {
					tr.EnableForceHTTP1()
				} else {
					tr.EnableForceHTTP2()
				}
				for _, client := range []*Client{c, c.Clone()} {
					var starts, ends atomic.Int32
					ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
						TLSHandshakeStart: func() { starts.Add(1) },
						TLSHandshakeDone: func(s tls.ConnectionState, err error) {
							if s.HandshakeComplete != trusted || (err == nil) != trusted {
								t.Errorf("h%d %s handshake complete=%t err=%v", proto, mode, s.HandshakeComplete, err)
							}
							ends.Add(1)
						},
					})
					res, err := client.R().SetContext(ctx).Get(server.URL)
					client.CloseIdleConnections()
					if starts.Load() != 1 || ends.Load() != 1 {
						t.Errorf("h%d %s starts=%d ends=%d", proto, mode, starts.Load(), ends.Load())
					}
					if !trusted {
						var unknown x509.UnknownAuthorityError
						if !errors.As(err, &unknown) {
							t.Errorf("h%d %s missing untrusted certificate error: %v", proto, mode, err)
						}
					} else if err != nil || res.ProtoMajor != proto || res.TLS == nil || len(res.TLS.VerifiedChains) == 0 {
						t.Errorf("h%d %s trusted fixture failed: %v", proto, mode, err)
					}
				}
			}
		}
	}
}

func TestHistoricalProxyTLS(t *testing.T) {
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Peer", r.RemoteAddr)
		io.WriteString(w, r.Proto)
	}))
	target.EnableHTTP2 = true
	target.StartTLS()
	defer target.Close()
	addr := target.Listener.Addr().String()
	h1only := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("HTTP/1 request reached a target under forced HTTP/2")
	}))
	h1only.TLS = &tls.Config{NextProtos: []string{}}
	h1only.StartTLS()
	defer h1only.Close()
	h1addr := h1only.Listener.Addr().String()
	for _, secure := range []bool{false, true} {
		var tunnels atomic.Int32
		proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" || (r.Host != addr && r.Host != h1addr) || r.ProtoMajor != 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			up, err := net.DialTimeout("tcp", r.Host, time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer up.Close()
			down, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer down.Close()
			tunnels.Add(1)
			io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
			go io.Copy(up, down)
			io.Copy(down, up)
		}))
		roots := x509.NewCertPool()
		roots.AddCert(target.Certificate())
		roots.AddCert(h1only.Certificate())
		if secure {
			proxy.EnableHTTP2 = true
			proxy.StartTLS()
			roots.AddCert(proxy.Certificate())
		} else {
			proxy.Start()
		}
		defer proxy.Close()
		for _, preset := range []bool{false, true} {
			for _, force := range []int{0, 1, 2} {
				c := C().SetTimeout(3 * time.Second).SetProxyURL(proxy.URL)
				c.TLSClientConfig.RootCAs = roots
				if preset {
					c.SetTLSFingerprintChrome()
				}
				want := 2
				if force == 1 {
					c.Transport.EnableForceHTTP1()
					want = 1
				} else if force == 2 {
					c.Transport.EnableForceHTTP2()
				}
				before := tunnels.Load()
				for range 2 {
					r, err := c.R().Get(target.URL)
					if err != nil || r.ProtoMajor != want || r.String() != r.Proto || tunnels.Load() != before+1 {
						t.Errorf("secure=%t preset=%t force=%d tunnels=%d err=%v", secure, preset, force, tunnels.Load()-before, err)
						break
					}
				}
				c.CloseIdleConnections()
			}
		}
		c := C().SetTimeout(3 * time.Second)
		c.TLSClientConfig.RootCAs = roots
		routeErr := errors.New("route unavailable")
		c.Transport.EnableForceHTTP2().SetProxy(func(req *http.Request) (*url.URL, error) {
			switch req.URL.Path {
			case "/through":
				return url.Parse(proxy.URL)
			case "/failed":
				return nil, routeErr
			}
			return nil, nil
		})
		peers := make(map[string]string)
		before := tunnels.Load()
		for _, path := range []string{"/direct", "/through", "/direct", "/failed", "/through"} {
			resp, err := c.R().Get(target.URL + path)
			if path == "/failed" {
				if !errors.Is(err, routeErr) {
					t.Errorf("cached connection ignored route error: %v", err)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			peer := resp.GetHeader("X-Peer")
			if prev := peers[path]; prev != "" && peer != prev {
				t.Errorf("route %s failed to reuse %s, got %s", path, prev, peer)
			}
			peers[path] = peer
		}
		c.CloseIdleConnections()
		if peers["/direct"] == peers["/through"] || tunnels.Load() != before+1 {
			t.Errorf("mixed routes: peers=%v tunnels=%d", peers, tunnels.Load()-before)
		}
		_, err := c.R().Get(h1only.URL + "/through")
		if err == nil || !strings.Contains(err.Error(), "server does not support http2") || tunnels.Load() != before+2 {
			t.Errorf("forced h2 over proxy accepted http/1 or skipped CONNECT: %v", err)
		}
		c.CloseIdleConnections()
	}
}

func TestHistoricalTransportSettings(t *testing.T) {
	for _, n := range []uint32{0, 1, 127, 255, 65535} {
		c := C()
		settings := []http2.Setting{{ID: http2.SettingHeaderTableSize, Val: n}, {ID: http2.SettingInitialWindowSize, Val: 2 * n}}
		priority := http2.PriorityParam{StreamDep: n, Weight: uint8(n), Exclusive: n%2 != 0}
		tr := c.Transport.SetHTTP2SettingsFrame(settings...).SetHTTP2HeaderPriority(priority)
		if tr != c.Transport || tr.t2.HeaderPriority != priority || !slices.Equal(tr.t2.Settings, settings) {
			t.Fatal("HTTP/2 configuration lost", n)
		}
		clone := c.Clone()
		clone.Transport.t2.Settings[0].Val++
		if tr.t2.Settings[0].Val != n || clone.Transport.t2.HeaderPriority != priority {
			t.Fatal("HTTP/2 settings shared by clone", n)
		}
	}
	for _, platform := range []BrowserOS{BrowserOSWindows, BrowserOSMacOS, BrowserOSLinux, BrowserOSAndroid, BrowserOSIOS} {
		for _, method := range []string{"GET", "POST"} {
			h := captureProfileHeaders(t, C().ImpersonateChromeWithOS(platform), method)
			if (method == "GET") != strings.Contains(h.Get("Accept"), "application/json") ||
				(platform == BrowserOSAndroid || platform == BrowserOSIOS) != (h.Get("Sec-Ch-Ua-Mobile") == "?1") {
				t.Errorf("platform=%s method=%s accept=%s mobile=%s", platform, method, h.Get("Accept"), h.Get("Sec-Ch-Ua-Mobile"))
			}
		}
	}
}

// Digest 接受带空白的 qop 列表和未知指令，但拒绝缺少 nonce 的挑战。
func TestDigestChallengeCompatibility(t *testing.T) {
	for _, tc := range []struct {
		challenge string
		wantErr   bool
	}{
		{`Digest realm="test", nonce="n", qop="future, auth", extension="ignored"`, false},
		{`Digest realm="test", nonce="n", qop="auth, auth-int"`, false},
		{`Digest realm="test", qop="auth"`, true},
		{`Digest extension="ignored"`, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				w.Header().Set("WWW-Authenticate", tc.challenge)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Authorization"), "qop=auth") {
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		c := C().SetCommonDigestAuth("user", "password")
		resp, err := c.R().Get(server.URL)
		c.CloseIdleConnections()
		server.Close()
		if (err != nil) != tc.wantErr || (!tc.wantErr && resp.StatusCode != http.StatusOK) {
			t.Errorf("challenge %q: response=%v error=%v", tc.challenge, resp, err)
		}
	}
}

// 空路径保留基础 URL 的尾斜杠，非空路径保持已有拼接语义。
func TestBaseURLPreservesTrailingSlash(t *testing.T) {
	for _, tc := range []struct{ base, path, want string }{
		{"https://example.test/api/", "", "https://example.test/api/"},
		{"https://example.test/api", "", "https://example.test/api"},
		{"https://example.test/api/", "/", "https://example.test/api/"},
		{"https://example.test/api/", "users", "https://example.test/api/users"},
		{"https://example.test/api/", "/users", "https://example.test/api/users"},
		{"https://example.test/api/", "?page=2", "https://example.test/api/?page=2"},
		{"https://example.test/api/", "https://other.test/", "https://other.test/"},
	} {
		c := C().SetBaseURL(tc.base)
		r := c.R()
		r.RawURL = tc.path
		if err := parseRequestURL(c, r); err != nil {
			t.Fatal(err)
		}
		if got := r.URL.String(); got != tc.want {
			t.Errorf("base %q path %q: got %q, want %q", tc.base, tc.path, got, tc.want)
		}
	}
}

// 预留容量会暴露共享切片问题：两个请求的 Add 不应互相覆盖。
func TestRequestHeadersDoNotAliasClient(t *testing.T) {
	c := C()
	c.Headers = http.Header{"X-Values": make([]string, 3, 4)}
	copy(c.Headers["X-Values"], []string{"a", "b", "c"})
	first, second := c.R(), c.R()
	for _, r := range []*Request{first, second} {
		if err := parseRequestHeader(c, r); err != nil {
			t.Fatal(err)
		}
	}
	first.Headers.Add("X-Values", "first")
	second.Headers.Add("X-Values", "second")
	first.Headers["X-Values"][0] = "changed"
	if first.Headers["X-Values"][3] != "first" || second.Headers["X-Values"][0] != "a" || c.Headers["X-Values"][0] != "a" {
		t.Fatal("request headers share client or sibling backing storage")
	}
}

// 校验实际编码后的 ClientHello；扩展顺序逐次变化，根证书标识字节保持固定。
func TestChrome152ClientHello(t *testing.T) {
	orders := make(map[string]bool)
	for range 5 {
		uconn := utls.UClient(nil, &utls.Config{ServerName: "example.test", OmitEmptyPsk: true}, utls.HelloCustom)
		if err := uconn.ApplyPreset(chrome152Spec()); err != nil {
			t.Fatal(err)
		}
		if err := uconn.BuildHandshakeState(); err != nil {
			t.Fatal(err)
		}
		raw := uconn.HandshakeState.Hello.Raw
		record := append([]byte{22, 3, 1, byte(len(raw) >> 8), byte(len(raw))}, raw...)
		fp := utls.Fingerprinter{AllowBluntMimicry: true}
		spec, err := fp.RawClientHello(record)
		if err != nil {
			t.Fatal(err)
		}
		var order string
		var anchorsFound, signaturesFound bool
		for _, ext := range spec.Extensions {
			order += fmt.Sprintf("%T,", ext)
			switch ext := ext.(type) {
			case *utls.GenericExtension:
				if ext.Id == 0xca34 {
					anchorsFound = true
					if len(ext.Data) != 206 || binary.BigEndian.Uint16(ext.Data) != 204 || fmt.Sprintf("%x", sha256.Sum256(ext.Data)) != "fe2dad53a54c3bed0033dbf687247b4654627612c27dfb235a78dc927cf7234a" {
						t.Fatal("Chrome 152 trust-anchor bytes changed")
					}
				}
			case *utls.SignatureAlgorithmsExtension:
				signaturesFound = true
				sig := ext.SupportedSignatureAlgorithms
				if len(sig) != 12 || uint16(sig[0])&0x0f0f != 0x0a0a || sig[1] != 0x0904 || sig[2] != 0x0905 || sig[3] != 0x0906 {
					t.Fatalf("unexpected signature algorithms: %v", sig)
				}
			}
		}
		if !anchorsFound || !signaturesFound {
			t.Fatal("Chrome 152 extensions are missing")
		}
		orders[order] = true
	}
	if len(orders) == 1 {
		t.Fatal("extension order stayed fixed across handshakes")
	}
}

// 用本地 TLS 服务验证新版 preset、协商曲线状态及 Chrome 的第二次连接恢复。
func TestUpdatedBrowserTLSProfiles(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "browser profile")
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	for _, profile := range []struct {
		name  string
		apply func(*Client) *Client
	}{
		{"chrome", (*Client).ImpersonateChrome},
		{"firefox", (*Client).ImpersonateFirefox},
		{"safari", (*Client).ImpersonateSafari},
	} {
		t.Run(profile.name, func(t *testing.T) {
			c := profile.apply(C())
			c.Transport.SetTLSClientConfig(&tls.Config{
				RootCAs: roots, ClientSessionCache: tls.NewLRUClientSessionCache(4),
			})
			c.Transport.DisableKeepAlives = true
			defer c.CloseIdleConnections()
			for attempt := range 2 {
				resp, err := c.R().Get(server.URL)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(resp.Bytes(), []byte("browser profile")) || resp.TLS.CurveID == 0 {
					t.Fatal("TLS response or negotiated curve was lost")
				}
				if profile.name == "chrome" && attempt == 1 && !resp.TLS.DidResume {
					t.Fatal("Chrome did not resume its TLS session")
				}
			}
		})
	}
	state := tlsConnectionStateFromUTLS(utls.ConnectionState{CurveID: utls.X25519, HelloRetryRequest: true})
	if state.CurveID != tls.X25519 || !state.HelloRetryRequest {
		t.Fatal("TLS state conversion lost curve or HelloRetryRequest")
	}
}
