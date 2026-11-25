package guide

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"quizroom/internal/format"
)

const (
	StepTimeout    = 90 * time.Second
	MaxFolderPages = 12
	MaxPageText    = 40_000
	MaxText        = 150_000
)

const (
	whyTimeUp   = "not read in time"
	whyTextFull = "the text limit was reached"
)

// Page is one downloaded page, as text.
type Page struct {
	URL   string // where its download ended, after redirects
	Title string // its Heading, else its Title
	Text  string
	Cut   bool // text past a limit was cut
}

// Skipped is a page that was left out, and why.
type Skipped struct{ URL, Why string }

// Result is what Read found.
type Result struct {
	Guide   Page
	Exam    *Page     // the vendor's exam page, or nil
	Pages   []Page    // the guide's other pages, in link order
	Skipped []Skipped // pages left out, and why
}

// All lists the pages in the order the prompt uses and the text caps apply in.
func (r Result) All() []Page {
	all := []Page{r.Guide}
	if r.Exam != nil {
		all = append(all, *r.Exam)
	}
	return append(all, r.Pages...)
}

// Names reports whether s names the exam code, ignoring case, dash and space
// styles.
func Names(s, code string) bool {
	return strings.Contains(format.Norm(s), format.Norm(code))
}

// Read downloads the guide at guideURL, the vendor's exam page at examURL when
// there is one, and the guide's same-folder pages. Errors from the guide page
// are returned as they are; any other page's failure is a Skipped entry.
func (f *Fetcher) Read(ctx context.Context, code, guideURL, examURL string) (Result, error) {
	step := f.stepTimeout
	if step == 0 {
		step = StepTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, step)
	defer cancel()

	var res Result
	start, err := url.Parse(guideURL)
	if err != nil {
		return res, err
	}
	hops := 0
	gu, gdoc, err := f.fetch(ctx, start, &hops)
	if err != nil {
		return res, err
	}
	// A guide index, rather than the guide: take the one link that names the code.
	if !Names(gdoc.Title, code) {
		if link := codeLink(gu, gdoc, code); link != nil {
			hops++
			if hops > MaxRedirects {
				return res, fmt.Errorf("too many redirects (more than %d)", MaxRedirects)
			}
			if gu, gdoc, err = f.fetch(ctx, link, &hops); err != nil {
				return res, err
			}
		}
	}

	total := 0
	// add makes a Page from a downloaded doc, cut to what the caps leave room for.
	add := func(u *url.URL, doc Doc) Page {
		limit := min(MaxPageText, MaxText-total)
		text, cut := cutText(doc.Text, limit)
		total += len(text)
		if cut && limit < MaxPageText {
			total = MaxText // the page crossed the total cap: nothing more fits
		}
		title := doc.Heading
		if title == "" {
			title = doc.Title
		}
		return Page{URL: u.String(), Title: title, Text: text, Cut: cut}
	}
	res.Guide = add(gu, gdoc)
	seen := map[string]bool{gu.String(): true}

	if examURL != "" {
		eu, edoc, err := f.fetchOther(ctx, examURL)
		switch {
		case err != nil:
			res.Skipped = append(res.Skipped, Skipped{examURL, why(ctx, err)})
		case !seen[eu.String()]:
			seen[eu.String()] = true
			p := add(eu, edoc)
			res.Exam = &p
		}
	}

	for _, link := range folderLinks(gu, gdoc) {
		switch {
		case ctx.Err() != nil:
			res.Skipped = append(res.Skipped, Skipped{link, whyTimeUp})
			continue
		case total >= MaxText:
			res.Skipped = append(res.Skipped, Skipped{link, whyTextFull})
			continue
		}
		u, doc, err := f.fetchOther(ctx, link)
		if err != nil {
			res.Skipped = append(res.Skipped, Skipped{link, why(ctx, err)})
			continue
		}
		if seen[u.String()] {
			continue
		}
		seen[u.String()] = true
		res.Pages = append(res.Pages, add(u, doc))
	}
	return res, nil
}

// fetchOther downloads a page that isn't the guide, with its own hop counter.
func (f *Fetcher) fetchOther(ctx context.Context, raw string) (*url.URL, Doc, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, Doc{}, err
	}
	hops := 0
	return f.fetch(ctx, u, &hops)
}

// why says in words why a page was skipped.
func why(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return whyTimeUp
	}
	return err.Error()
}

// codeLink returns the first https link on the same host whose text names the
// code, or nil.
func codeLink(base *url.URL, doc Doc, code string) *url.URL {
	for _, l := range doc.Links {
		u, err := base.Parse(l.Href)
		if err != nil || u.Scheme != "https" || u.Host != base.Host {
			continue
		}
		if Names(l.Text, code) {
			return u
		}
	}
	return nil
}

// folderLinks returns up to MaxFolderPages distinct pages the guide links to
// in its own folder on its own host, without their query or fragment.
func folderLinks(guide *url.URL, doc Doc) []string {
	dir := path.Dir(guide.Path) // guide.Path is a file path here; its folder is the one that counts
	if strings.HasSuffix(guide.Path, "/") {
		dir = strings.TrimSuffix(guide.Path, "/")
	}
	if dir == "" {
		dir = "/"
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range doc.Links {
		u, err := guide.Parse(l.Href)
		if err != nil || u.Scheme != "https" || u.Host != guide.Host {
			continue
		}
		u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
		if u.Path == guide.Path || strings.HasSuffix(u.Path, "/") || path.Dir(u.Path) != dir {
			continue
		}
		if s := u.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
			if len(out) == MaxFolderPages {
				break
			}
		}
	}
	return out
}

// cutText cuts s to at most limit bytes: at the last line break before the
// cap when there is one, otherwise at a character boundary. It reports whether
// it cut.
func cutText(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	if limit <= 0 {
		return "", true
	}
	if i := strings.LastIndexByte(s[:limit], '\n'); i > 0 {
		return s[:i], true
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}
