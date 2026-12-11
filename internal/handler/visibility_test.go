package handler

import "testing"

// #272: one definition of what each state means. These predicates are what every
// surface calls, so a mistake here is a booking page or a directory listing that
// disagrees with the rest of the app.
func TestVisibilityPredicates(t *testing.T) {
	cases := []struct {
		v              Visibility
		listed         bool
		publicBookable bool
		bookableAnon   bool
		bookableAuth   bool
		settable       bool
	}{
		{VisibilityPublic, true, true, true, true, true},
		{VisibilityUnlisted, false, true, true, true, true},
		{VisibilityPrivate, false, false, false, false, true},
		// internal is a known state but not selectable until step 2 (#269), and is
		// treated as private for every public surface until then.
		{VisibilityInternal, false, false, false, true, false},
	}

	for _, c := range cases {
		if got := c.v.Listed(); got != c.listed {
			t.Errorf("%s: Listed() = %v; want %v", c.v, got, c.listed)
		}
		if got := c.v.PublicBookable(); got != c.publicBookable {
			t.Errorf("%s: PublicBookable() = %v; want %v", c.v, got, c.publicBookable)
		}
		if got := c.v.Bookable(false); got != c.bookableAnon {
			t.Errorf("%s: Bookable(false) = %v; want %v", c.v, got, c.bookableAnon)
		}
		if got := c.v.Bookable(true); got != c.bookableAuth {
			t.Errorf("%s: Bookable(true) = %v; want %v", c.v, got, c.bookableAuth)
		}
		if got := c.v.settable(); got != c.settable {
			t.Errorf("%s: settable() = %v; want %v", c.v, got, c.settable)
		}
	}
}

// Bookable(true) for internal is the one that has to be right when step 2 lands: it is
// the whole reason the state exists.
func TestVisibilityInternalIsBookableWhenAuthenticated(t *testing.T) {
	v := VisibilityInternal
	if !v.Bookable(true) {
		t.Error("internal should be bookable by an authenticated caller")
	}
	if v.Listed() || v.PublicBookable() {
		t.Error("internal must never be listed or publicly bookable")
	}
}

// A stored value nobody recognises must fail closed: an unknown string is private, not
// public. A corrupt row should hide a booking page, never expose one.
func TestParseVisibilityFailsClosed(t *testing.T) {
	for _, raw := range []string{"", "nonsense", "Public", "PUBLIC", "unlisted ", "internal"} {
		if got := parseVisibility(raw); got != VisibilityPrivate {
			t.Errorf("parseVisibility(%q) = %q; want private", raw, got)
		}
	}
	for _, raw := range []string{"public", "unlisted", "private"} {
		if got := parseVisibility(raw); string(got) != raw {
			t.Errorf("parseVisibility(%q) = %q; want %q", raw, got, raw)
		}
	}
}
