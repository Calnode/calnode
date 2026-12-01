package handler

import (
	"regexp"
	"strings"
)

// questionTypePhone is the intake-question type whose answer is a phone number stored
// in E.164 (#260).
const questionTypePhone = "phone"

// countryCodeRe is a default country calling code as stored: '+', then 1-3 digits, not
// starting with 0.
var countryCodeRe = regexp.MustCompile(`^\+[1-9][0-9]{0,2}$`)

// normalizeCountryCode accepts "+48", "48" or " +48 " and returns "+48". Empty means no
// default. ok is false for anything that is not a calling code.
func normalizeCountryCode(raw string) (code string, ok bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if !strings.HasPrefix(v, "+") {
		v = "+" + v
	}
	if !countryCodeRe.MatchString(v) {
		return "", false
	}
	return v, true
}

// trunkZeroIsPartOfNumber lists calling codes whose national numbers keep their leading
// 0 after the country code (the Italian numbering plan: +39 06 ..., shared by San Marino
// and Vatican City). Everywhere else a leading 0 written nationally is the trunk prefix
// and is dropped: 020 7946 0958 with +44 is +442079460958.
// trunkZeroInParens is a "(0)" written after an international prefix, as in
// +44 (0)20 ... or 0044 ( 0 )20 ...: the national trunk prefix, not part of the number.
var trunkZeroInParens = regexp.MustCompile(`\(\s*0\s*\)`)

// hasInternationalPrefix reports whether a typed number starts with + or 00, i.e.
// carries its own country code.
func hasInternationalPrefix(v string) bool {
	v = strings.TrimSpace(v)
	return strings.HasPrefix(v, "+") || strings.HasPrefix(v, "00")
}

var trunkZeroIsPartOfNumber = map[string]bool{"39": true, "378": true, "379": true}

// normalizePhoneAnswer turns what an attendee typed into E.164, or reports that it can't.
//
//   - It must pass validPhone, the same lenient check the phone location uses.
//   - An explicit international prefix (+ or 00) wins: +44 is never rewritten to the
//     default country. "(0)" written after it, as in +44 (0)20 ... or 0044 (0)20 ...,
//     is dropped, whatever the spacing inside the brackets.
//   - Without one, defaultCC is prepended, after dropping a national trunk 0 (see
//     trunkZeroIsPartOfNumber). Without a defaultCC there is nothing to normalise
//     against, so the number is refused.
//   - An extension (x123) has no E.164 form, so it is refused too.
//   - The result must be 8-15 digits after the +, the first not 0.
//
// Refusing, rather than storing the raw input, is the point (#260): the value is meant
// to be handed to an SMS gateway as is. This is deliberately not a full numbering-plan
// validator; it guarantees the shape, not that the number is in service.
func normalizePhoneAnswer(raw, defaultCC string) (string, bool) {
	v := strings.TrimSpace(raw)
	if !validPhone(v) || strings.ContainsAny(v, "xX") {
		return "", false
	}
	international := strings.HasPrefix(v, "+")
	if hasInternationalPrefix(v) {
		v = trunkZeroInParens.ReplaceAllString(v, "")
	}
	var b strings.Builder
	for _, r := range v {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	if !international && strings.HasPrefix(digits, "00") {
		international = true
		digits = digits[2:]
	}
	if !international {
		cc := strings.TrimPrefix(defaultCC, "+")
		if cc == "" {
			return "", false
		}
		if strings.HasPrefix(digits, "0") && !trunkZeroIsPartOfNumber[cc] {
			digits = digits[1:]
		}
		digits = cc + digits
	}
	if len(digits) < 8 || len(digits) > 15 || digits[0] == '0' {
		return "", false
	}
	return "+" + digits, true
}
