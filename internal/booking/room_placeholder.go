package booking

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// RoomPlaceholder is the token an owner can put in a "Video link" URL to get a
// separate, unguessable room for every booking, e.g.
//
//	https://meet.jit.si/consult-[random]  →  https://meet.jit.si/consult-9f3a6c01d2b84e57
//
// It is resolved once, when the booking is created, and the resulting plain URL is
// stored in bookings.location_value like any other link. Everything downstream
// (emails, calendar event, ICS, API, webhooks, reschedule) reads that stored value,
// so none of it knows about the placeholder.
const RoomPlaceholder = "[random]"

// roomTokenBytes is 8 random bytes = 16 hex characters = 64 bits. A room name is a
// bearer capability (whoever has the URL can join, and Jitsi-style rooms have no
// password), so the value is deliberately not a short number.
const roomTokenBytes = 8

// RoomPlaceholderLocation reports whether locType is a location type whose URL may
// carry RoomPlaceholder. Zoom, Meet, Teams and the built-in video room mint their own
// rooms, so a placeholder there is meaningless.
func RoomPlaceholderLocation(locType string) bool {
	return locType == "link" || locType == "custom_video"
}

// HasRoomPlaceholder reports whether v contains RoomPlaceholder.
func HasRoomPlaceholder(v string) bool {
	return strings.Contains(v, RoomPlaceholder)
}

// ResolveRoomPlaceholder replaces RoomPlaceholder in a video-link value with a fresh
// random token. Every occurrence in v gets the same token. Values without the
// placeholder, and location types that do not support it, are returned unchanged.
func ResolveRoomPlaceholder(locType, v string) string {
	if !RoomPlaceholderLocation(locType) || !HasRoomPlaceholder(v) {
		return v
	}
	return strings.ReplaceAll(v, RoomPlaceholder, newRoomToken())
}

func newRoomToken() string {
	b := make([]byte, roomTokenBytes)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing means the platform RNG is broken; a predictable room
		// name would silently defeat the point of the feature, so do not fall back.
		panic("booking: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}
