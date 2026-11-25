// Package guide downloads official exam guides from the exam vendors' sites.
// Claude never downloads anything; this package does, under the checks below.
package guide

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"unicode/utf8"
)

// DefaultSites are the hostnames guides may be downloaded from, before any
// additions from EXAM_SITES.
var DefaultSites = []string{"aws.amazon.com", "docs.aws.amazon.com", "d1.awsstatic.com", "learn.microsoft.com",
	"cloud.google.com", "services.google.com", "training.linuxfoundation.org", "www.cncf.io",
	"developer.hashicorp.com", "www.cisco.com", "www.comptia.org", "www.isc2.org", "www.redhat.com"}

// ErrNotHTTPS is returned by Check for any scheme other than https.
var ErrNotHTTPS = errors.New("not an https address")

// MaxURLBytes is the longest address Check allows, in its String form.
const MaxURLBytes = 2000

// ErrLongURL is returned by Check for an address over MaxURLBytes.
var ErrLongURL = errors.New("address too long")

// OffListError is returned by Check when a URL may not be downloaded from.
type OffListError struct{ Host string }

func (e *OffListError) Error() string { return e.Host + " isn't on the exam sites list" }

// Sites is the set of hostnames downloads may go to.
type Sites struct {
	list []string
	set  map[string]bool
}

// NewSites returns DefaultSites plus the comma-separated entries of extra, and
// the entries it rejected (trimmed, otherwise as typed, in input order).
func NewSites(extra string) (Sites, []string) {
	s := Sites{set: map[string]bool{}}
	for _, h := range DefaultSites {
		s.add(h)
	}
	var rejected []string
	for _, entry := range strings.Split(extra, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		host := strings.TrimSuffix(strings.ToLower(entry), ".")
		if !validHost(host) {
			rejected = append(rejected, entry)
			continue
		}
		s.add(host)
	}
	return s, rejected
}

func (s *Sites) add(host string) {
	if s.set[host] {
		return
	}
	s.set[host] = true
	s.list = append(s.list, host)
}

// List returns the hostnames, defaults first, then additions, without repeats.
func (s Sites) List() []string { return append([]string(nil), s.list...) }

// Check says whether u may be downloaded: nil, ErrLongURL, ErrNotHTTPS or
// *OffListError. A host with any non-ASCII byte is off the list: Go would
// lowercase some such letters to ASCII ones, but a request dials the host's
// IDNA form, a different name. No listed host has one.
func (s Sites) Check(u *url.URL) error {
	if len(u.String()) > MaxURLBytes {
		return ErrLongURL
	}
	if u.Scheme != "https" {
		return ErrNotHTTPS
	}
	h := u.Hostname()
	for i := 0; i < len(h); i++ {
		if h[i] >= utf8.RuneSelf {
			return &OffListError{Host: h}
		}
	}
	host := strings.TrimSuffix(strings.ToLower(h), ".")
	if port := u.Port(); port != "" && port != "443" {
		return &OffListError{Host: u.Host}
	}
	if u.User != nil || !s.set[host] {
		return &OffListError{Host: host}
	}
	return nil
}

// validHost reports whether h is a lowercase DNS name with at least two
// labels, each 1-63 letters, digits or hyphens not at either end, and not an
// IP address.
func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}
