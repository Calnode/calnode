package handler

import "testing"

func TestNormalizePhoneAnswer(t *testing.T) {
	ok := []struct{ raw, cc, want string }{
		// The three forms from #260 all land on the same number.
		{"+48 600 100 200", "+48", "+48600100200"},
		{"0048 600 100 200", "+48", "+48600100200"},
		{"600-100-200", "+48", "+48600100200"},
		// An explicit international prefix is never rewritten to the default country.
		{"+44 20 7946 0958", "+48", "+442079460958"},
		{"0044 20 7946 0958", "+48", "+442079460958"},
		// "(0)" after the country code is the national trunk prefix, not part of it.
		{"+44 (0)20 7946 0958", "", "+442079460958"},
		{"0044 (0)20 7946 0958", "+48", "+442079460958"},
		{"+44 ( 0)20 7946 0958", "", "+442079460958"},
		{"+44( 0 )20 7946 0958", "", "+442079460958"},
		// A national trunk 0 is dropped before the default country code...
		{"020 7946 0958", "+44", "+442079460958"},
		// ...except where it belongs to the number (Italian numbering plan).
		{"06 1234 5678", "+39", "+390612345678"},
		{"(600) 100.200", "+48", "+48600100200"},
		{" +1 (415) 555-0132 ", "", "+14155550132"},
	}
	for _, c := range ok {
		got, valid := normalizePhoneAnswer(c.raw, c.cc)
		if !valid || got != c.want {
			t.Errorf("normalizePhoneAnswer(%q, %q) = %q, %v; want %q", c.raw, c.cc, got, valid, c.want)
		}
	}
	for _, c := range []struct{ raw, cc string }{
		{"600 100 200", ""},            // national, and no default to normalise against
		{"+48 600 100 200 x12", "+48"}, // an extension has no E.164 form
		{"call me", "+48"},             // not a number
		{"12345", "+48"},               // fewer than validPhone's 6 digits
		{"+48 1234", ""},               // too short to be a full number
		{"+1234567890123456", ""},      // more than 15 digits
		{"+0 600 100 200", ""},         // a country code can't start with 0
		{"600 100 200; DROP", "+48"},   // stray characters
	} {
		if got, valid := normalizePhoneAnswer(c.raw, c.cc); valid {
			t.Errorf("normalizePhoneAnswer(%q, %q) accepted it as %q", c.raw, c.cc, got)
		}
	}
}

func TestNormalizeCountryCode(t *testing.T) {
	for in, want := range map[string]string{"": "", "+48": "+48", "48": "+48", " +1 ": "+1", "+420": "+420"} {
		if got, ok := normalizeCountryCode(in); !ok || got != want {
			t.Errorf("normalizeCountryCode(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"+0", "+4800", "PL", "+4 8", "++48"} {
		if got, ok := normalizeCountryCode(in); ok {
			t.Errorf("normalizeCountryCode(%q) accepted it as %q", in, got)
		}
	}
}
