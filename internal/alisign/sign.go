// Package alisign holds pure Alibaba Cloud RPC V1 signing (HMAC-SHA1) functions, reused by every
// Alibaba Cloud product API client: internal/dns (DNS resolution) and internal/cloud/aliyun (ECS adapter).
// Flow: params sorted by name, percentEncoded, joined into the canonical query →
// StringToSign = "GET&%2F&" + percentEncode(canonical) →
// base64 after HMAC-SHA1(key = secret + "&").
package alisign

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PercentEncode follows the Alibaba Cloud rule: RFC3986 unreserved (letters, digits and -_.~) are not escaped,
// everything else becomes %UPPERHEX; space is encoded as %20, not +
func PercentEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// CanonicalQuery sorts params by name, then joins them one by one after percentEncoding
func CanonicalQuery(params url.Values) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, PercentEncode(k)+"="+PercentEncode(params.Get(k)))
	}
	return strings.Join(parts, "&")
}

// Sign applies HMAC-SHA1 (key = secret + "&") to StringToSign and then base64-encodes the result
func Sign(stringToSign, secret string) string {
	mac := hmac.New(sha1.New, []byte(secret+"&"))
	mac.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// SignQuery is the one-step version: it produces the complete signed query (canonical + Signature)
func SignQuery(secret string, params url.Values) string {
	canonical := CanonicalQuery(params)
	stringToSign := "GET&%2F&" + PercentEncode(canonical)
	return canonical + "&Signature=" + PercentEncode(Sign(stringToSign, secret))
}

// RandRead is an injection point: go1.26 crypto/rand.Read never fails, so the error branch exists only for test coverage.
var RandRead = rand.Read

// Nonce is the signature unique number: crypto/rand 16 bytes as hex; on failure it degrades to a nanosecond timestamp
func Nonce() string {
	var b [16]byte
	if _, err := RandRead(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return hex.EncodeToString(b[:])
}
