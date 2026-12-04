// Package tcsign implements the Tencent Cloud API 3.0 TC3-HMAC-SHA256 signature (pure
// functions, no network), shared by every Tencent Cloud product client: internal/cloud/tencent
// (the CVM adapter) is the only current consumer, and later ones such as DNS just import it.
// Flow (official TC3 doc): POST + JSON body; the canonical request signs only the three headers
// content-type/host/x-tc-action, and the body joins the signature via its sha256hex digest; three-level
// key derivation SecretDate → SecretService → SecretSigning, then HMAC-SHA256 over stringToSign.
package tcsign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// HashSHA256Hex hex-encodes a SHA256 digest (shared by the payload digest and the canonicalRequest digest).
func HashSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hmacSHA256 single-step HMAC-SHA256 (shared by the key derivation chain and the final signature).
func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

// scope builds the CredentialScope: date/service/tc3_request (date is the UTC date).
func scope(secretKey, service string, timestamp int64) string {
	date := time.Unix(timestamp, 0).UTC().Format("2006-01-02")
	return date + "/" + service + "/tc3_request"
}

// CanonicalRequest assembles the canonical request. Contract: POST, path /, empty query,
// the three signed headers in fixed order, with the body digest appended at the end.
func CanonicalRequest(host, action string, timestamp int64, payload []byte) string {
	headers := "content-type:application/json; charset=utf-8\n" +
		"host:" + host + "\n" +
		"x-tc-action:" + strings.ToLower(action) + "\n"
	signedHeaders := "content-type;host;x-tc-action"
	return "POST\n/\n\n" + headers + "\n" + signedHeaders + "\n" + HashSHA256Hex(payload)
}

// StringToSign assembles the TC3 string to sign.
func StringToSign(secretKey, service, host, action string, timestamp int64, payload []byte) string {
	canonical := CanonicalRequest(host, action, timestamp, payload)
	return "TC3-HMAC-SHA256\n" + strconv.FormatInt(timestamp, 10) + "\n" +
		scope(secretKey, service, timestamp) + "\n" + HashSHA256Hex([]byte(canonical))
}

// Sign computes the signature: three-level key derivation, then HMAC-SHA256 over stringToSign, hex-encoded.
func Sign(secretKey, service string, timestamp int64, stringToSign string) string {
	date := time.Unix(timestamp, 0).UTC().Format("2006-01-02")
	secretDate := hmacSHA256([]byte(secretKey), date)
	secretService := hmacSHA256(secretDate, service)
	secretSigning := hmacSHA256(secretService, "tc3_request")
	return hex.EncodeToString(hmacSHA256(secretSigning, stringToSign))
}

// Authorization assembles the Authorization header value. host must be the Host
// actually sent by the request (default endpoint: cvm.tencentcloudapi.com; test endpoint: 127.0.0.1:port).
func Authorization(secretID, secretKey, service, host, action string, timestamp int64, payload []byte) string {
	signature := Sign(secretKey, service, timestamp,
		StringToSign(secretKey, service, host, action, timestamp, payload))
	return "TC3-HMAC-SHA256 Credential=" + secretID + "/" + scope(secretKey, service, timestamp) +
		", SignedHeaders=content-type;host;x-tc-action, Signature=" + signature
}
