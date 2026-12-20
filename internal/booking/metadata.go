package booking

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"unicode/utf8"
)

// Limits on a booking's metadata (migration 00082): integration data such as UTM values
// and ad click ids, set by the embed or an API client and delivered only in webhooks
// that select it. embed.js mirrors these limits so a bad attribute is dropped in the
// browser instead of failing the attendee's booking; keep the two in step.
const (
	MaxMetadataKeys       = 20
	MaxMetadataValueChars = 500
	MaxMetadataBytes      = 4096
)

var metadataKey = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// EncodeMetadata validates raw, an untrusted JSON value from a create request, as a flat
// object of string values within the limits above, and returns the form to store. Absent,
// null and {} all mean "no metadata" and return "", which is stored as NULL. The error
// text is meant for the API caller.
func EncodeMetadata(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", errors.New("metadata must be a JSON object")
	}
	if len(fields) == 0 {
		return "", nil
	}
	if len(fields) > MaxMetadataKeys {
		return "", fmt.Errorf("metadata may have at most %d keys", MaxMetadataKeys)
	}
	out := make(map[string]string, len(fields))
	// Sorted, so a request with several faults always gets the same error.
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		v := fields[k]
		if !metadataKey.MatchString(k) {
			return "", fmt.Errorf("metadata key %q must be 1-40 characters of a-z, 0-9 and _", k)
		}
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("metadata value for %q must be a string", k)
		}
		if utf8.RuneCountInString(s) > MaxMetadataValueChars {
			return "", fmt.Errorf("metadata value for %q must be at most %d characters", k, MaxMetadataValueChars)
		}
		out[k] = s
	}
	// Measured without HTML escaping, as JSON.stringify writes it, so the widget's
	// byte count and this one agree.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return "", fmt.Errorf("booking: encode metadata: %w", err)
	}
	encoded := bytes.TrimRight(buf.Bytes(), "\n")
	if len(encoded) > MaxMetadataBytes {
		return "", fmt.Errorf("metadata must be at most %d bytes when serialized", MaxMetadataBytes)
	}
	return string(encoded), nil
}
