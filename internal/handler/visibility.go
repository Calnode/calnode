package handler

// Visibility is how an event type is exposed. It replaces the old is_public boolean,
// which could only express "listed and bookable" vs "invisible and unbookable" and
// could not describe a link-only or credential-only type (#272).
//
// There is exactly one place that decides what a state means (this file); every
// surface asks these predicates rather than testing the raw string. That is the lesson
// from the destination-calendar bug in calselect.go: five separate checks of the same
// concept drift, and the drift is invisible until someone's booking lands in the wrong
// place.
type Visibility string

const (
	// VisibilityPublic is listed in directories and bookable by anyone.
	VisibilityPublic Visibility = "public"
	// VisibilityUnlisted is hidden from directories but bookable by anyone with the link.
	VisibilityUnlisted Visibility = "unlisted"
	// VisibilityInternal is hidden from every public surface and bookable only by an
	// authenticated caller. NOT YET SETTABLE: it needs optional authentication on the
	// public booking/slots endpoints, which is step 2 (#269). The value exists now so
	// the schema does not need a table rebuild when that lands.
	VisibilityInternal Visibility = "internal"
	// VisibilityPrivate is bookable by nobody. This is what is_public=false became.
	VisibilityPrivate Visibility = "private"
)

// parseVisibility maps a stored value to a state, failing closed: an unknown string is
// treated as private, so a corrupt or hand-edited row can never leak a booking page.
func parseVisibility(raw string) Visibility {
	switch Visibility(raw) {
	case VisibilityPublic, VisibilityUnlisted, VisibilityPrivate:
		return Visibility(raw)
	case VisibilityInternal:
		// Known, but only meaningful once step 2 exists. Treat it as private until then
		// rather than exposing a public surface that cannot honour it.
		return VisibilityPrivate
	default:
		return VisibilityPrivate
	}
}

// Listed reports whether the event type appears in directories and discovery listings.
// Only public does; a link-only type must not be discoverable.
func (v Visibility) Listed() bool { return v == VisibilityPublic }

// PublicBookable reports whether an anonymous request may fetch slots and book it.
func (v Visibility) PublicBookable() bool {
	return v == VisibilityPublic || v == VisibilityUnlisted
}

// Bookable reports whether a caller may book it, given whether that caller is
// authenticated. Step 1 has no authenticated path into the public booking endpoints,
// so no caller passes true yet; the signature exists so step 2 does not have to change
// every caller again.
func (v Visibility) Bookable(authenticated bool) bool {
	if v == VisibilityInternal {
		return authenticated
	}
	return v.PublicBookable()
}

// settable reports whether the API may store this value. Internal is deliberately
// excluded until step 2: accepting it would let an operator select a state whose
// booking path does not exist, which fails silently at booking time.
func (v Visibility) settable() bool {
	return v == VisibilityPublic || v == VisibilityUnlisted || v == VisibilityPrivate
}
