package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// DecodePayload decodes Message.Payload (map[string]interface{}) into the generic struct T.
//
// Internally: first marshal payload to JSON, then unmarshal it into T.
// Applies when payload is already a deserialized map and needs typed per-field extraction.
//
// Note: the caller must ensure T is a pointer to a struct with json tags or an addressable type.
func DecodePayload[T any](msg *Message) (T, error) {
	var zero T
	if msg == nil {
		return zero, fmt.Errorf("nil message")
	}
	if msg.Payload == nil {
		return zero, fmt.Errorf("nil payload")
	}

	raw, err := json.Marshal(msg.Payload)
	if err != nil {
		return zero, fmt.Errorf("marshal payload: %w", err)
	}

	var result T
	if err := json.Unmarshal(raw, &result); err != nil {
		return zero, fmt.Errorf("unmarshal payload: %w", err)
	}
	return result, nil
}

// DecodeRegister parses the registration message
func DecodeRegister(msg *Message) (RegisterPayload, error) {
	return DecodePayload[RegisterPayload](msg)
}

// DecodeHeartbeat parses the heartbeat message
func DecodeHeartbeat(msg *Message) (HeartbeatPayload, error) {
	return DecodePayload[HeartbeatPayload](msg)
}

// DecodeRPCRequest parses the RPC request
func DecodeRPCRequest(msg *Message) (RPCRequestPayload, error) {
	return DecodePayload[RPCRequestPayload](msg)
}

// DecodeRPCResponse parses the RPC response
func DecodeRPCResponse(msg *Message) (RPCResponsePayload, error) {
	return DecodePayload[RPCResponsePayload](msg)
}

// DecodeProxyNew parses the new proxy connection message
func DecodeProxyNew(msg *Message) (ProxyNewPayload, error) {
	return DecodePayload[ProxyNewPayload](msg)
}

// DecodeProxyData parses the proxy data message
//
// The Data field has three compatible wire formats:
//   - base64 string (most common, json.Unmarshal can restore it to []byte directly)
//   - JSON numeric array (legacy client compatibility)
//   - raw []byte (internal codec call)
//
// The main path goes straight through standard JSON decoding; when Data is not a string (a numeric array),
// extract the other fields and convert Data manually.
func DecodeProxyData(msg *Message) (ProxyDataPayload, error) {
	primary, err := DecodePayload[ProxyDataPayload](msg)
	if err == nil {
		return primary, nil
	}

	// Fallback: Data is not a string, so it cannot be decoded as []byte
	// extract fields manually + stay compatible with the three Data formats
	var p ProxyDataPayload
	if v, ok := msg.Payload["proxyId"].(string); ok {
		p.ProxyID = v
	}
	if v, ok := msg.Payload["connId"].(string); ok {
		p.ConnID = v
	}
	if v, ok := msg.Payload["newConn"].(bool); ok {
		p.NewConn = v
	}
	p.Data = decodeDataField(msg.Payload["data"])
	if p.Data == nil {
		return primary, fmt.Errorf("decode proxy data: %w", err)
	}
	return p, nil
}

// decodeDataField compatibly decodes the three wire formats of the Data field
func decodeDataField(v interface{}) []byte {
	switch d := v.(type) {
	case string:
		decoded, err := base64.StdEncoding.DecodeString(d)
		if err != nil {
			return []byte(d)
		}
		return decoded
	case []byte:
		return d
	case []interface{}:
		buf := make([]byte, len(d))
		for i, b := range d {
			if f, ok := b.(float64); ok {
				buf[i] = byte(f)
			}
		}
		return buf
	}
	return nil
}

// DecodeProxyClose parses the proxy connection close message
func DecodeProxyClose(msg *Message) (ProxyClosePayload, error) {
	return DecodePayload[ProxyClosePayload](msg)
}

// DecodeProxyError parses the proxy error message
func DecodeProxyError(msg *Message) (ProxyErrorPayload, error) {
	return DecodePayload[ProxyErrorPayload](msg)
}
