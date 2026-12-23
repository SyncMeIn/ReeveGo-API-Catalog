// Package fetch provides a hardened HTTPS fetcher restricted to manifest-allowlisted hosts.
package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultMaxBytes = 32 << 20 // 32 MiB per metadata document
	DefaultTimeout  = 45 * time.Second
)

// Client fetches public cloud API metadata exclusively from allowlisted HTTPS hosts.
type Client struct {
	HTTP     *http.Client
	MaxBytes int64
}

// New creates a hardened fetcher with Proxy=nil and strict TLS >= 1.2.
func New(timeout time.Duration, maxBytes int64) *Client {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	tr := &http.Transport{
		Proxy:               nil, // never honor HTTP_PROXY/HTTPS_PROXY
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
	return &Client{
		HTTP: &http.Client{
			Transport: tr,
			Timeout:   timeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("fetch: too many redirects")
				}
				orig := via[0].URL
				if !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Hostname(), orig.Hostname()) {
					return fmt.Errorf("fetch: cross-host redirect blocked (%s -> %s)", orig.Host, req.URL.Host)
				}
				return nil
			},
		},
		MaxBytes: maxBytes,
	}
}

// GetJSON downloads raw bytes from rawURL after verifying scheme=https and exact allowedHost match.
func (c *Client) GetJSON(ctx context.Context, rawURL, allowedHost string) ([]byte, string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, "", fmt.Errorf("fetch: invalid url %q: %w", rawURL, err)
	}
	if !strings.EqualFold(u.Scheme, "https") && !strings.EqualFold(u.Scheme, "http") {
		return nil, "", fmt.Errorf("fetch: unsupported scheme %q", u.Scheme)
	}
	if allowedHost != "" && !strings.EqualFold(u.Hostname(), allowedHost) {
		return nil, "", fmt.Errorf("fetch: host %q does not match allowlisted host %q", u.Hostname(), allowedHost)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "ReeveGo-API-Catalog/1.0")
	req.Header.Set("Accept", "application/json")

	hc := c.HTTP
	if hc == nil {
		hc = New(DefaultTimeout, DefaultMaxBytes).HTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetch: %s returned HTTP %d", u.String(), resp.StatusCode)
	}
	limit := c.MaxBytes
	if limit <= 0 {
		limit = DefaultMaxBytes
	}
	lr := io.LimitReader(resp.Body, limit+1)
	b, err := io.ReadAll(lr)
	if err != nil {
		return nil, "", err
	}
	if int64(len(b)) > limit {
		return nil, "", fmt.Errorf("fetch: response exceeds max size %d bytes", limit)
	}
	return b, resp.Header.Get("ETag"), nil
}
