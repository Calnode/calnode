package mailer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// signV4 signs r with AWS Signature Version 4, in headers. (internal/handler/s3presign.go
// signs URLs for S3, a different variant of the same scheme.) r's Content-Type must already
// be set, and its query, if any, must be sorted.
func signV4(r *http.Request, body []byte, accessKey, secretKey, region, service string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	scope := stamp[:8] + "/" + region + "/" + service + "/aws4_request"
	r.Header.Set("X-Amz-Date", stamp)

	const signed = "content-type;host;x-amz-date"
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canonical := strings.Join([]string{
		r.Method, path, r.URL.RawQuery,
		"content-type:" + r.Header.Get("Content-Type"),
		"host:" + r.URL.Host,
		"x-amz-date:" + stamp,
		"", signed, sha256Hex(body),
	}, "\n")

	key := []byte("AWS4" + secretKey)
	for _, part := range []string{stamp[:8], region, service, "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	signature := hex.EncodeToString(hmacSHA256(key,
		"AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+sha256Hex([]byte(canonical))))
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+signature)
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
