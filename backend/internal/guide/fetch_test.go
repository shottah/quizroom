package guide

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// testFetcher serves handler over TLS and routes every https address to it, so
// https://<any-host>/... reaches the server and r.Host says which was asked for.
func testFetcher(t *testing.T, handler http.Handler, hosts ...string) *Fetcher {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true // one connection per request, so no spare is mid-handshake at Close
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	cfg := tr.TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	tr.TLSClientConfig = cfg
	sites, _ := NewSites(strings.Join(hosts, ","))
	return &Fetcher{Sites: sites, transport: tr}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func servePage(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, body)
}

func TestFetchFollowsRedirects(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			http.Redirect(w, r, "/index/", http.StatusFound)
		case "/index/":
			servePage(w, `<html><head><meta http-equiv="refresh" content="0; url=guides.html"></head></html>`)
		case "/index/guides.html":
			servePage(w, `<html><head><title>Guide</title></head><body><h1>Exam guide</h1><p>Hello</p></body></html>`)
		default:
			http.NotFound(w, r)
		}
	}), "docs.example.com")
	hops := 0
	u, doc, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/old"), &hops)
	if err != nil {
		t.Fatal(err)
	}
	if u.String() != "https://docs.example.com/index/guides.html" {
		t.Fatalf("url = %s", u)
	}
	if doc.Title != "Guide" || doc.Heading != "Exam guide" || !strings.Contains(doc.Text, "Hello") {
		t.Fatalf("doc = %+v", doc)
	}
	if hops != 2 {
		t.Fatalf("hops = %d, want 2", hops)
	}
}

func TestFetchRefusesOffListHop(t *testing.T) {
	var mu sync.Mutex
	var hosts []string
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		http.Redirect(w, r, "https://other.example.org/x", http.StatusFound)
	}), "docs.example.com")
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/a"), &hops)
	var off *OffListError
	if !errors.As(err, &off) || off.Host != "other.example.org" {
		t.Fatalf("err = %v, want OffListError for other.example.org", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, h := range hosts {
		if strings.HasPrefix(h, "other.example.org") {
			t.Fatalf("a request reached %s", h)
		}
	}
}

func TestFetchRefusesOffListStart(t *testing.T) {
	f := testFetcher(t, http.NotFoundHandler(), "docs.example.com")
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://other.example.org/"), &hops)
	var off *OffListError
	if !errors.As(err, &off) {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchRefusesHTTPHop(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://docs.example.com/x", http.StatusFound)
	}), "docs.example.com")
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/a"), &hops)
	if !errors.Is(err, ErrNotHTTPS) {
		t.Fatalf("err = %v, want ErrNotHTTPS", err)
	}
}

func TestFetchRedirectLimit(t *testing.T) {
	chain := func(n int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var i int
			if _, err := fmt.Sscanf(r.URL.Path, "/r%d", &i); err != nil {
				i = 0
			}
			if i < n {
				http.Redirect(w, r, fmt.Sprintf("/r%d", i+1), http.StatusFound)
				return
			}
			servePage(w, `<html><body>done</body></html>`)
		})
	}
	f := testFetcher(t, chain(6), "docs.example.com")
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/r0"), &hops)
	if err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("err = %v, want too many redirects", err)
	}
	f = testFetcher(t, chain(5), "docs.example.com")
	hops = 0
	if _, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/r0"), &hops); err != nil {
		t.Fatalf("chain of 5: %v", err)
	}
}

func TestFetchPDF(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/g.PDF" {
			w.Header().Set("Content-Type", "application/octet-stream")
		} else {
			w.Header().Set("Content-Type", "application/pdf; charset=binary")
		}
		fmt.Fprint(w, "%PDF-1.4")
	}), "docs.example.com")
	for _, raw := range []string{"https://docs.example.com/guide", "https://docs.example.com/g.PDF"} {
		hops := 0
		_, _, err := f.fetch(context.Background(), mustURL(t, raw), &hops)
		var p *PDFError
		if !errors.As(err, &p) || p.URL != raw {
			t.Fatalf("%s: err = %v, want PDFError", raw, err)
		}
	}
}

func TestFetchNotHTML(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}), "docs.example.com")
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/data"), &hops)
	if err == nil || !strings.Contains(err.Error(), "not a web page") {
		t.Fatalf("err = %v", err)
	}
	_, _, err = f.fetch(context.Background(), mustURL(t, "https://docs.example.com/missing"), &hops)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchSizeCap(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body><p>EARLY</p><!--")
		fmt.Fprint(w, strings.Repeat("x", 3<<20))
		fmt.Fprint(w, "--><p>LATE</p></body></html>")
	}), "docs.example.com")
	hops := 0
	_, doc, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/big"), &hops)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc.Text, "EARLY") || strings.Contains(doc.Text, "LATE") {
		t.Fatalf("text = %.80q", doc.Text)
	}
}

func TestFetchTimeout(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		servePage(w, "<html></html>")
	}), "docs.example.com")
	f.timeout = 50 * time.Millisecond
	hops := 0
	_, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/slow"), &hops)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
}

func TestFetchRequestShape(t *testing.T) {
	var mu sync.Mutex
	var seen []*http.Request
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
		if r.URL.Path == "/start" {
			http.SetCookie(w, &http.Cookie{Name: "s", Value: "1"})
			http.Redirect(w, r, "/next", http.StatusFound)
			return
		}
		servePage(w, "<html><body>ok</body></html>")
	}), "docs.example.com")
	hops := 0
	if _, _, err := f.fetch(context.Background(), mustURL(t, "https://docs.example.com/start"), &hops); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("%d requests", len(seen))
	}
	for _, r := range seen {
		if r.Method != http.MethodGet || r.Header.Get("User-Agent") != UserAgent {
			t.Fatalf("request = %s %q", r.Method, r.Header.Get("User-Agent"))
		}
	}
	if c := seen[1].Header.Get("Cookie"); c != "" {
		t.Fatalf("second request sent Cookie %q", c)
	}
}

func TestAllowed(t *testing.T) {
	f := &Fetcher{}
	f.Sites, _ = NewSites("docs.example.com")
	if err := f.Allowed("https://docs.example.com/x"); err != nil {
		t.Fatal(err)
	}
	if err := f.Allowed("http://docs.example.com/x"); !errors.Is(err, ErrNotHTTPS) {
		t.Fatalf("err = %v", err)
	}
	if err := f.Allowed("https://nope.example.org/"); err == nil {
		t.Fatal("off-list allowed")
	}
	if err := f.Allowed("://bad"); err == nil {
		t.Fatal("bad URL allowed")
	}
	if got := f.SiteList(); len(got) != len(DefaultSites)+1 {
		t.Fatalf("SiteList = %v", got)
	}
}

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "::", "fc00::1", "fe80::1", "224.0.0.1", "::ffff:127.0.0.1"} {
		if publicAddr(netip.MustParseAddr(s)) {
			t.Fatalf("%s counted as public", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicAddr(netip.MustParseAddr(s)) {
			t.Fatalf("%s counted as private", s)
		}
	}
}

func TestPublicDialerRefusesLoopback(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	if _, err := publicDialer().DialContext(context.Background(), "tcp", ln.Addr().String()); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v, want ErrPrivateAddress", err)
	}
}

// The transport every download uses outside this package's tests: no proxy,
// and connections to public addresses only.
func TestDefaultTransportRefusesLoopback(t *testing.T) {
	if defaultTransport.Proxy != nil {
		t.Fatal("the default transport has a proxy")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err := defaultTransport.DialContext(context.Background(), "tcp", ln.Addr().String()); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("err = %v, want ErrPrivateAddress", err)
	}
	// A Fetcher with no transport set downloads through it, so even a listed
	// host is refused when it isn't public. (NewSites never lists an address;
	// this list is built by hand to reach the dialer.)
	f := &Fetcher{Sites: Sites{set: map[string]bool{"127.0.0.1": true}}}
	hops := 0
	if _, _, err := f.fetch(context.Background(), mustURL(t, "https://127.0.0.1/"), &hops); !errors.Is(err, ErrPrivateAddress) {
		t.Fatalf("fetch: err = %v, want ErrPrivateAddress", err)
	}
}
