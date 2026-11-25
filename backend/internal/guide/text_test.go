package guide

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

const page = `<html><head><title> T </title><style>.a{}</style><script>x()</script></head><body>
<header>site menu</header><nav><a href="/toc.html">toc</a></nav>
<main><article><header><h1>Exam guide (EX-100)</h1></header><h2>Domain 1</h2>
<p>Design   secure
 architectures</p><ul><li>One</li><li>Two</li></ul>
<table><tr><th>Domain</th><th>Weight</th></tr><tr><td>1</td><td>30%</td></tr></table>
<p><a href="./d1.html">Domain  1 page</a></p></article></main><footer>legal</footer></body></html>`

func TestParseText(t *testing.T) {
	d, err := Parse(strings.NewReader(page))
	want := "# Exam guide (EX-100)\n## Domain 1\nDesign secure architectures\n- One\n- Two\nDomain | Weight\n1 | 30%\nDomain 1 page"
	if err != nil || d.Text != want || d.Title != "T" || d.Heading != "Exam guide (EX-100)" {
		t.Fatalf("%v\n%q", err, d.Text)
	}
	for _, gone := range []string{"site menu", "toc", "x()", ".a{}", "legal"} {
		if strings.Contains(d.Text, gone) {
			t.Fatalf("text has %q", gone)
		}
	}
	if want := []Link{{"/toc.html", "toc"}, {"./d1.html", "Domain 1 page"}}; !reflect.DeepEqual(d.Links, want) {
		t.Fatalf("links %+v", d.Links)
	}
}

func TestParseRefresh(t *testing.T) {
	cases := map[string]string{
		`<meta http-equiv="refresh" content="0; url=next.html">`:          "next.html",
		`<meta http-equiv="Refresh" content="0;URL='q.html'">`:            "q.html",
		`<meta http-equiv="refresh" content="5; URL=&quot;r.html&quot;">`: "r.html",
		`<meta http-equiv="refresh" content="0">`:                         "",
		`<meta name="x" content="0; url=n.html">`:                         "",
	}
	for head, want := range cases {
		d, _ := Parse(strings.NewReader("<html><head>" + head + "</head><body></body></html>"))
		if d.Refresh != want {
			t.Fatalf("%s: %q, want %q", head, d.Refresh, want)
		}
	}
}

func TestParseInvalidUTF8(t *testing.T) {
	d, err := Parse(strings.NewReader("<p>caf\xe9 au lait</p>"))
	if err != nil || !utf8.ValidString(d.Text) || !strings.Contains(d.Text, "au lait") {
		t.Fatalf("%v %q", err, d.Text)
	}
}
