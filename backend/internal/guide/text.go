package guide

import (
	"io"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Link is one <a href> in a page.
type Link struct{ Href, Text string } // href as written; the link's text, spaces collapsed

// Doc is one page, read.
type Doc struct {
	Title   string // <title>, spaces collapsed
	Heading string // the first <h1>'s text, or ""
	Text    string // the readable text, one line per block
	Links   []Link // every <a href> in the page, navigation included, in order
	Refresh string // the URL of a <meta http-equiv="refresh">, as written; "" when none
}

// Parse turns one HTML page into readable text, plus what a downloader needs.
func Parse(r io.Reader) (Doc, error) {
	root, err := html.Parse(r)
	if err != nil {
		return Doc{}, err
	}
	var d Doc
	scan(root, &d)
	w := &writer{}
	w.walk(root, false)
	w.flush()
	d.Text = strings.ToValidUTF8(strings.Join(w.lines, "\n"), "�")
	d.Title = strings.ToValidUTF8(d.Title, "�")
	d.Heading = strings.ToValidUTF8(d.Heading, "�")
	return d, nil
}

// scan collects title, first h1, links and the refresh target from the whole
// tree, including the parts the text leaves out.
func scan(n *html.Node, d *Doc) {
	if n.Type == html.ElementNode {
		switch n.DataAtom {
		case atom.Title:
			if d.Title == "" {
				d.Title = collapse(rawText(n))
			}
		case atom.H1:
			if d.Heading == "" {
				d.Heading = collapse(rawText(n))
			}
		case atom.A:
			if href, ok := attr(n, "href"); ok {
				d.Links = append(d.Links, Link{href, collapse(rawText(n))})
			}
		case atom.Meta:
			if d.Refresh == "" {
				if eq, _ := attr(n, "http-equiv"); strings.EqualFold(strings.TrimSpace(eq), "refresh") {
					content, _ := attr(n, "content")
					d.Refresh = refreshURL(content)
				}
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		scan(c, d)
	}
}

// refreshURL returns the URL in a refresh meta's content ("0; url=next.html").
func refreshURL(content string) string {
	_, rest, ok := strings.Cut(content, ";")
	if !ok {
		return ""
	}
	rest = strings.TrimSpace(rest)
	if len(rest) >= 4 && strings.EqualFold(rest[:4], "url=") {
		rest = strings.TrimSpace(rest[4:])
	}
	if len(rest) >= 2 && (rest[0] == '\'' || rest[0] == '"') && rest[len(rest)-1] == rest[0] {
		rest = rest[1 : len(rest)-1]
	}
	return strings.TrimSpace(rest)
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

// rawText is all the text under n, scripts and styles excepted.
func rawText(n *html.Node) string {
	var sb strings.Builder
	var rec func(*html.Node)
	rec = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		if n.Type == html.ElementNode && (n.DataAtom == atom.Script || n.DataAtom == atom.Style) {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			rec(c)
		}
	}
	rec(n)
	return sb.String()
}

func dropped(a atom.Atom, inMain bool) bool {
	switch a {
	case atom.Head, atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Svg, atom.Iframe, atom.Nav:
		return true
	case atom.Header, atom.Footer, atom.Aside:
		return !inMain
	}
	return false
}

func isBlock(a atom.Atom) bool {
	switch a {
	case atom.P, atom.Div, atom.Section, atom.Article, atom.Main, atom.Li, atom.Tr,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Dt, atom.Dd,
		atom.Pre, atom.Blockquote, atom.Table, atom.Ul, atom.Ol, atom.Br,
		atom.Header, atom.Footer, atom.Aside, atom.Body, atom.Html:
		return true
	}
	return false
}

// writer builds the text one line at a time.
type writer struct {
	lines  []string
	cur    strings.Builder
	prefix string // goes in front of the next non-empty line
}

func (w *writer) flush() {
	if text := collapse(w.cur.String()); text != "" {
		w.lines = append(w.lines, w.prefix+text)
		w.prefix = ""
	}
	w.cur.Reset()
}

func (w *writer) walk(n *html.Node, inMain bool) {
	switch n.Type {
	case html.TextNode:
		w.cur.WriteString(n.Data)
		return
	case html.ElementNode:
		if dropped(n.DataAtom, inMain) {
			return
		}
		if n.DataAtom == atom.Main || n.DataAtom == atom.Article {
			inMain = true
		}
		if n.DataAtom == atom.Tr {
			w.flush()
			w.row(n, inMain)
			return
		}
		if isBlock(n.DataAtom) {
			w.flush()
		}
		switch n.DataAtom {
		case atom.Li:
			w.prefix = "- "
		case atom.H1:
			w.prefix = "# "
		case atom.H2:
			w.prefix = "## "
		case atom.H3:
			w.prefix = "### "
		case atom.H4:
			w.prefix = "#### "
		case atom.H5:
			w.prefix = "##### "
		case atom.H6:
			w.prefix = "###### "
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		w.walk(c, inMain)
	}
	if n.Type == html.ElementNode && isBlock(n.DataAtom) {
		w.flush()
		if n.DataAtom == atom.Li || isHeading(n.DataAtom) {
			w.prefix = ""
		}
	}
}

func isHeading(a atom.Atom) bool {
	switch a {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		return true
	}
	return false
}

// row writes a table row as its cells joined with " | ".
func (w *writer) row(tr *html.Node, inMain bool) {
	var cells []string
	for c := tr.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || (c.DataAtom != atom.Td && c.DataAtom != atom.Th) {
			continue
		}
		sub := &writer{}
		sub.walk(c, inMain)
		sub.flush()
		cells = append(cells, strings.Join(sub.lines, " "))
	}
	if line := strings.Join(cells, " | "); strings.Trim(line, " |") != "" {
		w.lines = append(w.lines, line)
	}
}
