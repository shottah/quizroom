package guide

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// counter wraps a handler and counts requests by path.
type counter struct {
	mu   sync.Mutex
	hits map[string]int
	h    http.Handler
}

func newCounter(h http.HandlerFunc) *counter { return &counter{hits: map[string]int{}, h: h} }

func (c *counter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.hits[r.URL.Path]++
	c.mu.Unlock()
	c.h.ServeHTTP(w, r)
}

func (c *counter) count(p string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[p]
}

func (c *counter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.hits {
		n += v
	}
	return n
}

func guidePage(title, h1, body string) string {
	return fmt.Sprintf(`<html><head><title>%s</title></head><body><main><h1>%s</h1>%s</main></body></html>`, title, h1, body)
}

func TestReadFollowsCodeLink(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/examguides/old.html":
			http.Redirect(w, r, "/examguides/", http.StatusFound)
		case "/examguides/":
			servePage(w, `<html><head><meta http-equiv="refresh" content="0; url=all.html"></head></html>`)
		case "/examguides/all.html":
			servePage(w, guidePage("Exam guides", "Exam guides",
				`<p>INDEXTEXT</p><a href="../ex-200.html">Example Pro (EX-200)</a><a href="../ex-100.html">Example Associate (EX-100)</a>`))
		case "/ex-100.html":
			servePage(w, `<html><head><meta http-equiv="refresh" content="0; url=ex-100/ex-100.html"></head></html>`)
		case "/ex-100/ex-100.html":
			servePage(w, guidePage("Example Associate (EX-100) - Example", "Example Associate (EX-100)", "<p>GUIDETEXT</p>"))
		default:
			http.NotFound(w, r)
		}
	}), "docs.example.com")
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/examguides/old.html", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Guide.URL != "https://docs.example.com/ex-100/ex-100.html" || res.Guide.Title != "Example Associate (EX-100)" {
		t.Fatalf("guide = %s %q", res.Guide.URL, res.Guide.Title)
	}
	for _, p := range res.All() {
		if strings.Contains(p.Text, "INDEXTEXT") {
			t.Fatalf("index text kept: %q", p.Text)
		}
	}
	if !strings.Contains(res.Guide.Text, "GUIDETEXT") {
		t.Fatalf("text = %q", res.Guide.Text)
	}
}

func TestReadNoHopWhenTitleNamesCode(t *testing.T) {
	c := newCounter(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/g/ex-100.html":
			servePage(w, guidePage("example (ex-100)", "Overview", `<a href="/other/ex-100.html">Also EX-100</a>`))
		default:
			http.NotFound(w, r)
		}
	})
	f := testFetcher(t, c, "docs.example.com")
	if _, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/g/ex-100.html", ""); err != nil {
		t.Fatal(err)
	}
	if n := c.total(); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestReadCodeLinkCountsAsRedirect(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			http.Redirect(w, r, "/b", http.StatusFound)
		case "/b":
			http.Redirect(w, r, "/c", http.StatusFound)
		case "/c":
			http.Redirect(w, r, "/d", http.StatusFound)
		case "/d":
			http.Redirect(w, r, "/e", http.StatusFound)
		case "/e":
			http.Redirect(w, r, "/f", http.StatusFound)
		case "/f":
			servePage(w, guidePage("Index", "Index", `<a href="/g">EX-100</a>`))
		default:
			servePage(w, guidePage("EX-100", "EX-100", ""))
		}
	}), "docs.example.com")
	_, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/a", "")
	if err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadFolderPages(t *testing.T) {
	var links strings.Builder
	for _, h := range []string{"./d2.html", "d1.html?x=1#top", "/ex-100/d1.html", "ex-100.html", "../other/page.html",
		"sub/deep.html", "https://www.example.com/ex-100/z.html", "https://docs.example.com/de_de/ex-100/ex-100.html",
		"mailto:a@example.com", "javascript:void(0)"} {
		fmt.Fprintf(&links, `<a href="%s">l</a>`, h)
	}
	for i := 1; i <= 15; i++ {
		fmt.Fprintf(&links, `<a href="p%d.html">p</a>`, i)
	}
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ex-100/ex-100.html" {
			servePage(w, guidePage("EX-100", "EX-100", links.String()))
			return
		}
		servePage(w, guidePage("Sub", "Sub", "<p>"+r.URL.Path+"</p>"))
	}), "docs.example.com", "www.example.com")
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/ex-100/ex-100.html", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"d2", "d1"}
	for i := 1; i <= 10; i++ {
		want = append(want, fmt.Sprintf("p%d", i))
	}
	if len(res.Pages) != len(want) {
		t.Fatalf("pages = %d, want %d", len(res.Pages), len(want))
	}
	for i, p := range res.Pages {
		if p.URL != "https://docs.example.com/ex-100/"+want[i]+".html" {
			t.Fatalf("page %d = %s", i, p.URL)
		}
	}
}

func TestReadExamPage(t *testing.T) {
	c := newCounter(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Host == "www.example.com" && r.URL.Path == "/exam":
			servePage(w, guidePage("Exam page", "Exam page", `<p>EXAMTEXT</p><a href="/exam/x.html">x</a>`))
		case r.URL.Path == "/g/ex-100.html":
			servePage(w, guidePage("EX-100", "EX-100", `<p>GUIDETEXT</p>`))
		default:
			http.NotFound(w, r)
		}
	})
	f := testFetcher(t, c, "docs.example.com", "www.example.com")
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/g/ex-100.html", "https://www.example.com/exam")
	if err != nil {
		t.Fatal(err)
	}
	if res.Exam == nil || !strings.Contains(res.Exam.Text, "EXAMTEXT") {
		t.Fatalf("exam = %+v", res.Exam)
	}
	if c.count("/exam/x.html") != 0 {
		t.Fatal("exam page's link was followed")
	}
	if all := res.All(); len(all) != 2 || all[1].Text != res.Exam.Text {
		t.Fatalf("all = %d", len(all))
	}
}

func TestReadDropsExamPageSameAsGuide(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		servePage(w, guidePage("EX-100", "EX-100", "<p>SAME</p>"))
	}), "docs.example.com")
	u := "https://docs.example.com/g/ex-100.html"
	res, err := f.Read(context.Background(), "EX-100", u, u)
	if err != nil {
		t.Fatal(err)
	}
	if res.Exam != nil || len(res.All()) != 1 {
		t.Fatalf("exam = %+v", res.Exam)
	}
}

func TestReadSkips(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/g/ex-100.html":
			servePage(w, guidePage("EX-100", "EX-100", `<a href="missing.html">a</a><a href="doc.html">b</a><a href="away.html">c</a>`))
		case "/g/doc.html":
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "%PDF-1.4")
		case "/g/away.html":
			http.Redirect(w, r, "https://other.example.org/x", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}), "docs.example.com")
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/g/ex-100.html", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 0 || len(res.Skipped) != 3 {
		t.Fatalf("pages = %d, skipped = %+v", len(res.Pages), res.Skipped)
	}
	for i, why := range []string{"404", "a PDF", "isn't on the exam sites list"} {
		if !strings.Contains(res.Skipped[i].Why, why) {
			t.Fatalf("skipped %d = %+v, want %q", i, res.Skipped[i], why)
		}
	}
}

func TestReadGuideErrors(t *testing.T) {
	c := newCounter(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
		case "/500":
			http.Error(w, "no", http.StatusInternalServerError)
		}
	})
	f := testFetcher(t, c, "docs.example.com")
	ctx := context.Background()
	_, err := f.Read(ctx, "EX-100", "https://other.example.org/x", "")
	var off *OffListError
	if !errors.As(err, &off) || c.total() != 0 {
		t.Fatalf("err = %v, requests = %d", err, c.total())
	}
	_, err = f.Read(ctx, "EX-100", "https://docs.example.com/pdf", "")
	var pdf *PDFError
	if !errors.As(err, &pdf) {
		t.Fatalf("err = %v", err)
	}
	_, err = f.Read(ctx, "EX-100", "https://docs.example.com/500", "")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadTextCaps(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/g/ex-100.html":
			servePage(w, guidePage("EX-100", "EX-100", `<a href="a.html">a</a><a href="b.html">b</a><a href="c.html">c</a><a href="d.html">d</a><a href="e.html">e</a><a href="f.html">f</a><a href="g.html">g</a>`))
		case "/exam":
			servePage(w, guidePage("Exam", "Exam", "<p>EXAMTEXT</p>"))
		default:
			// about 50,000 bytes of short paragraphs
			servePage(w, guidePage("P", "P", strings.Repeat("<p>aaaa bbbb</p>", 5000)))
		}
	}), "docs.example.com")
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/g/ex-100.html", "https://docs.example.com/exam")
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, p := range res.All() {
		total += len(p.Text)
	}
	if total > MaxText {
		t.Fatalf("total = %d", total)
	}
	if res.Exam == nil || !strings.Contains(res.Exam.Text, "EXAMTEXT") || res.Exam.Cut {
		t.Fatalf("exam = %+v", res.Exam)
	}
	if len(res.Pages) < 3 {
		t.Fatalf("pages = %d", len(res.Pages))
	}
	if p := res.Pages[0]; len(p.Text) > MaxPageText || !p.Cut {
		t.Fatalf("page %s len %d cut %v", p.URL, len(p.Text), p.Cut)
	}
	if last := res.Pages[len(res.Pages)-1]; !last.Cut || total < MaxText-100 || len(res.Pages) != 4 {
		t.Fatalf("last cut = %v, total = %d", last.Cut, total)
	}
	if len(res.Skipped) == 0 || res.Skipped[0].Why != "the text limit was reached" {
		t.Fatalf("skipped = %+v total %d", res.Skipped, total)
	}
}

func TestCutText(t *testing.T) {
	got, cut := cutText("one\ntwo\nthree", 10)
	if got != "one\ntwo" || !cut {
		t.Fatalf("got %q %v", got, cut)
	}
	got, cut = cutText("short", 10)
	if got != "short" || cut {
		t.Fatalf("got %q %v", got, cut)
	}
	// "é" is 2 bytes; a cap in the middle of one moves back.
	got, cut = cutText("aéé", 4)
	if got != "aé" || !cut || !utf8.ValidString(got) {
		t.Fatalf("got %q %v", got, cut)
	}
}

func TestReadStepDeadline(t *testing.T) {
	f := testFetcher(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/g/ex-100.html":
			servePage(w, guidePage("EX-100", "EX-100", `<a href="slow.html">s</a><a href="b.html">b</a>`))
		case "/g/slow.html":
			time.Sleep(300 * time.Millisecond)
			servePage(w, guidePage("S", "S", "x"))
		case "/g/slowguide.html":
			time.Sleep(500 * time.Millisecond)
			servePage(w, guidePage("EX-100", "EX-100", "x"))
		default:
			servePage(w, guidePage("B", "B", "x"))
		}
	}), "docs.example.com")
	f.stepTimeout = 150 * time.Millisecond
	res, err := f.Read(context.Background(), "EX-100", "https://docs.example.com/g/ex-100.html", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pages) != 0 || len(res.Skipped) != 2 {
		t.Fatalf("pages = %d, skipped = %+v", len(res.Pages), res.Skipped)
	}
	for _, s := range res.Skipped {
		if s.Why != "not read in time" {
			t.Fatalf("skipped = %+v", s)
		}
	}
	_, err = f.Read(context.Background(), "EX-100", "https://docs.example.com/g/slowguide.html", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
}

func TestNames(t *testing.T) {
	if !Names("AWS Certified Solutions Architect – Associate (SAA-C03)", "saa-c03") {
		t.Fatal("want true")
	}
	if Names("Exam guides", "SAA-C03") {
		t.Fatal("want false")
	}
	if !Names("Terraform Associate 003", "terraform  associate 003") {
		t.Fatal("want true")
	}
}
