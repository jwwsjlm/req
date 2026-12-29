package req

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/icholy/digest"
)

// cchal is a cached challenge and the number of times it's been used.
type cchal struct {
	c *digest.Challenge
	n int
}

type digestAuth struct {
	Username   string
	Password   string
	HttpClient *http.Client
	cache      map[string]*cchal
	cacheMu    sync.Mutex
}

func (da *digestAuth) digest(req *http.Request, chal *digest.Challenge, count int) (*digest.Credentials, error) {
	opt := digest.Options{
		Method:   req.Method,
		URI:      req.URL.RequestURI(),
		GetBody:  req.GetBody,
		Count:    count,
		Username: da.Username,
		Password: da.Password,
	}
	return digest.Digest(chal, opt)
}

// challenge returns a cached challenge and count for the provided request
func (da *digestAuth) challenge(req *http.Request) (*digest.Challenge, int, bool) {
	da.cacheMu.Lock()
	defer da.cacheMu.Unlock()
	host := req.URL.Hostname()
	cc, ok := da.cache[host]
	if !ok {
		return nil, 0, false
	}
	cc.n++
	return cc.c, cc.n, true
}

// prepare attempts to find a cached challenge that matches the
// requested domain, and use it to set the Authorization header
func (da *digestAuth) prepare(req *http.Request) error {
	// add cookies
	if da.HttpClient.Jar != nil {
		for _, cookie := range da.HttpClient.Jar.Cookies(req.URL) {
			req.AddCookie(cookie)
		}
	}
	// add auth
	chal, count, ok := da.challenge(req)
	if !ok {
		return nil
	}
	cred, err := da.digest(req, chal, count)
	if err != nil {
		return err
	}
	if cred != nil {
		req.Header.Set("Authorization", cred.String())
	}
	return nil
}

// HttpRoundTripWrapper 重试可支持的 Digest 挑战，并将规范化后的挑战放入缓存。
func (da *digestAuth) HttpRoundTripWrapper(rt http.RoundTripper) HttpRoundTripFunc {
	return HttpRoundTripFunc(func(req *http.Request) (resp *http.Response, err error) {
		clone, err := cloner(req)
		if err != nil {
			return nil, err
		}

		// make a copy of the request
		first, err := clone()
		if err != nil {
			return nil, err
		}

		// prepare the first request using a cached challenge
		if err := da.prepare(first); err != nil {
			return nil, err
		}

		// the first request will either succeed or return a 401
		res, err := rt.RoundTrip(first)
		if err != nil || res.StatusCode != http.StatusUnauthorized {
			return res, err
		}

		// drain and close the first message body
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()

		// find and cache the challenge
		host := req.URL.Hostname()
		chal, err := findDigestChallenge(res.Header)
		if err != nil {
			// existing cached challenge didn't work, so remove it
			da.cacheMu.Lock()
			delete(da.cache, host)
			da.cacheMu.Unlock()
			if err == digest.ErrNoChallenge {
				return res, nil
			}
			return nil, err
		} else {
			// found new challenge, so cache it
			da.cacheMu.Lock()
			da.cache[host] = &cchal{c: chal}
			da.cacheMu.Unlock()
		}

		// make a second copy of the request
		second, err := clone()
		if err != nil {
			return nil, err
		}

		// prepare the second request based on the new challenge
		if err := da.prepare(second); err != nil {
			return nil, err
		}

		return rt.RoundTrip(second)
	})
}

// Normalize whitespace outside quoted parameters without changing the challenge data.
func digestWhitespace(header string) string {
	if !strings.Contains(header, "\t") {
		return header
	}
	b := []byte(header)
	quoted := false
	for i := 0; i < len(b); i++ {
		switch {
		case quoted && b[i] == '\\':
			i++
		case b[i] == '"':
			quoted = !quoted
		case !quoted && b[i] == '\t':
			b[i] = ' '
		}
	}
	return string(b)
}

// 在 CanDigest 之前规范化，避免漏掉 "future, auth" 中可用的 auth。
func findDigestChallenge(headers http.Header) (*digest.Challenge, error) {
	lastErr := digest.ErrNoChallenge
	for _, header := range headers.Values("WWW-Authenticate") {
		if !digest.IsDigest(header) {
			continue
		}
		challenge, err := digest.ParseChallenge(digestWhitespace(header))
		if err != nil {
			lastErr = err
			continue
		}
		if challenge.Nonce == "" {
			lastErr = fmt.Errorf("req: digest challenge is missing nonce")
			continue
		}
		for i, qop := range challenge.QOP {
			challenge.QOP[i] = strings.TrimSpace(qop)
		}
		if digest.CanDigest(challenge) {
			return challenge, nil
		}
	}
	return nil, lastErr
}

// cloner returns a function which makes clones of the provided request
func cloner(req *http.Request) (func() (*http.Request, error), error) {
	getbody := req.GetBody
	// if there's no GetBody function set we have to copy the body
	// into memory to use for future clones
	if getbody == nil {
		if req.Body == nil || req.Body == http.NoBody {
			getbody = func() (io.ReadCloser, error) {
				return http.NoBody, nil
			}
		} else {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if err := req.Body.Close(); err != nil {
				return nil, err
			}
			getbody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
	}
	return func() (*http.Request, error) {
		clone := req.Clone(req.Context())
		body, err := getbody()
		if err != nil {
			return nil, err
		}
		clone.Body = body
		clone.GetBody = getbody
		return clone, nil
	}, nil
}
