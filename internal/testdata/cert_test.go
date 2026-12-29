package testdata

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLocalCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "foobar")
	}))
	srv.TLS = GetTLSConfig()
	srv.StartTLS()
	defer srv.Close()
	tr := srv.Client().Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{
		RootCAs: GetRootCA(), ServerName: "localhost",
		// The fixed fixture is valid from August 2020 to August 2030.
		Time: func() time.Time { return time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "foobar" || len(resp.TLS.VerifiedChains) == 0 {
		t.Fatalf("body=%q err=%v", data, err)
	}
}
