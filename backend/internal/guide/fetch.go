package guide

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"
)

const (
	MaxRedirects = 5
	PageTimeout  = 20 * time.Second
	MaxPageBytes = 2 << 20
	UserAgent    = "Quizroom (exam guide reader)"
)

// PDFError reports a page that is a PDF, which isn't read.
type PDFError struct{ URL string }

func (e *PDFError) Error() string { return e.URL + " is a PDF" }

// ErrPrivateAddress is returned when a connection would go to an address that
// isn't on the public internet.
var ErrPrivateAddress = errors.New("refused: not a public address")

// Fetcher downloads pages from the listed sites, and nowhere else.
type Fetcher struct {
	Sites Sites
	// transport is nil, meaning defaultTransport, except in this package's
	// tests, which pass their server's. Any other transport drops the
	// public-address and no-proxy guarantees, so it can't be set from outside.
	transport http.RoundTripper
	timeout   time.Duration // per request; 0 means PageTimeout (package tests shorten it)

	stepTimeout time.Duration // for a whole Read; 0 means StepTimeout (package tests shorten it)
}

// Allowed says whether raw may be downloaded: nil, ErrLongURL, ErrNotHTTPS,
// *OffListError or the error from parsing raw.
func (f *Fetcher) Allowed(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	return f.Sites.Check(u)
}

// SiteList returns the hostnames pages may be downloaded from.
func (f *Fetcher) SiteList() []string { return f.Sites.List() }

// defaultTransport is shared so connections are reused across fetches.
var defaultTransport = &http.Transport{
	DialContext:         publicDialer().DialContext,
	Proxy:               nil,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
}

// fetch downloads one page, following redirects and meta refreshes. hops
// counts redirects across a chain; the caller shares it along the chain.
func (f *Fetcher) fetch(ctx context.Context, u *url.URL, hops *int) (*url.URL, Doc, error) {
	var rt http.RoundTripper = defaultTransport
	if f.transport != nil {
		rt = f.transport
	}
	// No cookie jar, and redirects are followed here, where each hop is checked.
	client := &http.Client{
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	timeout := f.timeout
	if timeout == 0 {
		timeout = PageTimeout
	}
	for {
		if err := f.Sites.Check(u); err != nil {
			return nil, Doc{}, err
		}
		next, doc, err := f.fetchOnce(ctx, client, u, timeout)
		if err != nil {
			return nil, Doc{}, err
		}
		if next == nil {
			return u, doc, nil
		}
		*hops++
		if *hops > MaxRedirects {
			return nil, Doc{}, fmt.Errorf("too many redirects (more than %d)", MaxRedirects)
		}
		u = next
	}
}

// fetchOnce makes one request. It returns the next URL to go to when the
// answer is a redirect or a meta refresh, or the page's Doc when it is final.
func (f *Fetcher) fetchOnce(ctx context.Context, client *http.Client, u *url.URL, timeout time.Duration) (*url.URL, Doc, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, Doc{}, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, Doc{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := resp.Header.Get("Location"); loc != "" {
			next, err := u.Parse(loc)
			if err != nil {
				return nil, Doc{}, fmt.Errorf("bad redirect address: %w", err)
			}
			return next, Doc{}, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, Doc{}, fmt.Errorf("the page answered %d", resp.StatusCode)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt == "application/pdf" || strings.EqualFold(path.Ext(u.Path), ".pdf") {
		return nil, Doc{}, &PDFError{URL: u.String()}
	}
	if mt != "text/html" && mt != "application/xhtml+xml" {
		return nil, Doc{}, fmt.Errorf("not a web page (%s)", mt)
	}
	doc, err := Parse(io.LimitReader(resp.Body, MaxPageBytes))
	if err != nil {
		return nil, Doc{}, err
	}
	// Parse stops at the cap without reading to the end; a timeout that cut the
	// body short must still surface.
	if err := ctx.Err(); err != nil {
		return nil, Doc{}, err
	}
	if doc.Refresh != "" {
		next, err := u.Parse(doc.Refresh)
		if err != nil {
			return nil, Doc{}, fmt.Errorf("bad refresh address: %w", err)
		}
		return next, Doc{}, nil
	}
	return nil, doc, nil
}

// publicDialer returns a dialer that refuses any address that isn't public. It
// checks at connect time, after DNS, so a name pointing inward is caught.
func publicDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !publicAddr(ap.Addr()) {
				return ErrPrivateAddress
			}
			return nil
		},
	}
}

// publicAddr reports whether ip is on the public internet.
func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	return !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}
