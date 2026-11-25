package guide

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestNewSitesDefaults(t *testing.T) {
	s, rejected := NewSites("")
	if !reflect.DeepEqual(s.List(), DefaultSites) {
		t.Errorf("List() = %v, want the defaults", s.List())
	}
	if len(rejected) != 0 {
		t.Errorf("rejected = %v, want none", rejected)
	}
}

func TestNewSitesAddsNormalised(t *testing.T) {
	s, rejected := NewSites(" Docs.Example.com. , ,www.example.org,docs.aws.amazon.com")
	want := append(append([]string{}, DefaultSites...), "docs.example.com", "www.example.org")
	if !reflect.DeepEqual(s.List(), want) {
		t.Errorf("List() = %v, want %v", s.List(), want)
	}
	if len(rejected) != 0 {
		t.Errorf("rejected = %v, want none", rejected)
	}
}

func TestNewSitesRejects(t *testing.T) {
	bad := []string{"*.example.com", "https://example.com", "example.com/path", "example.com:8443",
		"user@example.com", "localhost", "backend", "10.0.0.1", "[::1]", "-bad.example.com",
		"exa mple.com", strings.Repeat("a", 64) + ".example.com", "example-.com", "a..example.com"}
	s, rejected := NewSites(" " + strings.Join(bad, ", ") + " ")
	if !reflect.DeepEqual(rejected, bad) {
		t.Errorf("rejected = %q, want %q", rejected, bad)
	}
	if !reflect.DeepEqual(s.List(), DefaultSites) {
		t.Errorf("List() = %v, want the defaults", s.List())
	}
}

func TestListIsACopy(t *testing.T) {
	s, _ := NewSites("")
	s.List()[0] = "evil.example.com"
	if !reflect.DeepEqual(s.List(), DefaultSites) {
		t.Error("changing List()'s result changed the set")
	}
}

func TestCheck(t *testing.T) {
	s, _ := NewSites("")
	for _, raw := range []string{"https://docs.aws.amazon.com/x", "https://DOCS.AWS.AMAZON.COM./x", "https://docs.aws.amazon.com:443/x"} {
		u, _ := url.Parse(raw)
		if err := s.Check(u); err != nil {
			t.Errorf("Check(%s) = %v, want nil", raw, err)
		}
	}
	u, _ := url.Parse("http://docs.aws.amazon.com/x")
	if err := s.Check(u); !errors.Is(err, ErrNotHTTPS) {
		t.Errorf("http: got %v, want ErrNotHTTPS", err)
	}
	for raw, host := range map[string]string{
		"https://example.org/":              "example.org",
		"https://docs.aws.amazon.com:8443/": "docs.aws.amazon.com:8443",
		"https://user@docs.aws.amazon.com/": "docs.aws.amazon.com",
		"https://127.0.0.1/":                "127.0.0.1",
	} {
		u, _ := url.Parse(raw)
		err := s.Check(u)
		if !reflect.DeepEqual(err, error(&OffListError{Host: host})) {
			t.Errorf("Check(%s) = %#v, want OffListError{%s}", raw, err, host)
		}
	}
	if got := (&OffListError{Host: "example.org"}).Error(); got != "example.org isn't on the exam sites list" {
		t.Errorf("Error() = %q", got)
	}

	// Go lowercases U+0130 (dotted capital I) and U+212A (the Kelvin sign) to
	// ASCII, but a request dials the host's IDNA form, which is a different
	// name. So a host with any non-ASCII byte is off the list, as typed or
	// percent-encoded.
	k, _ := NewSites("kexample.com")
	for raw, host := range map[string]string{
		"https://learn.m\u0130crosoft.com/": "learn.m\u0130crosoft.com",
		"https://learn.m%C4%B0crosoft.com/": "learn.m\u0130crosoft.com",
		"https://\u212Aexample.com/":        "\u212Aexample.com",
	} {
		err := k.Check(mustURL(t, raw))
		if !reflect.DeepEqual(err, error(&OffListError{Host: host})) {
			t.Errorf("Check(%s) = %#v, want OffListError{%s}", raw, err, host)
		}
	}

	// No address over 2,000 bytes.
	long := "https://docs.aws.amazon.com/"
	long += strings.Repeat("a", MaxURLBytes-len(long))
	if err := s.Check(mustURL(t, long)); err != nil {
		t.Errorf("a %d-byte address: %v, want nil", len(long), err)
	}
	if err := s.Check(mustURL(t, long+"a")); !errors.Is(err, ErrLongURL) || err.Error() != "address too long" {
		t.Errorf("a %d-byte address: %v, want ErrLongURL", len(long)+1, err)
	}
}
