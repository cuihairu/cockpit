package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"gorm.io/gorm/schema"
)

// capabilitiesSerializer custom serializer for the agents.capabilities column
// (vault-design.md V6 wave 2 (3), decision D-2026-10-12-1): Capability.Config is the capability configuration declared
// by the inventory, historically stored in plaintext alongside the JSON (a known debt in the inventory table). The
// write path serializes Config and stores it as v1 ciphertext in config_enc (Config is set to nil so the plaintext
// key no longer appears); the read path decrypts back into the in-memory Config, and existing plaintext config keys
// stay compatible as-is. Config currently has zero consumers; the JSON response shape is unchanged (the config key remains, plaintext exists only in memory).
type capabilitiesSerializer struct{}

// encryptCapabilityConfigs returns an encrypted copy (the input is not modified — an in-memory agent's
// Config stays plaintext). Entries with an empty Config are copied as-is.
func encryptCapabilityConfigs(caps []Capability) ([]Capability, error) {
	if len(caps) == 0 {
		return caps, nil
	}
	out := make([]Capability, len(caps))
	copy(out, caps)
	for i := range out {
		if len(out[i].Config) == 0 {
			continue
		}
		b, err := json.Marshal(out[i].Config)
		if err != nil {
			return nil, fmt.Errorf("capability %s config: %w", out[i].Type, err)
		}
		ct, err := vaultEncrypt(string(b))
		if err != nil {
			return nil, fmt.Errorf("capability %s config: %w", out[i].Type, err)
		}
		out[i].Config = nil
		out[i].ConfigEnc = ct
	}
	return out, nil
}

// decryptCapabilityConfigs decrypts config_enc back into Config in place (existing plaintext config
// keys are left untouched). Decryption failures propagate (refuse service, do not degrade to no config).
func decryptCapabilityConfigs(caps []Capability) error {
	for i := range caps {
		if caps[i].ConfigEnc == "" {
			continue
		}
		plain, err := vaultDecrypt(caps[i].ConfigEnc)
		if err != nil {
			return fmt.Errorf("capability %s config: %w", caps[i].Type, err)
		}
		var cfg map[string]interface{}
		if err := json.Unmarshal([]byte(plain), &cfg); err != nil {
			return fmt.Errorf("capability %s config: %w", caps[i].Type, err)
		}
		caps[i].Config = cfg
		caps[i].ConfigEnc = ""
	}
	return nil
}

func (capabilitiesSerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, dbValue interface{}) error {
	var raw string
	switch v := dbValue.(type) {
	case nil:
		return nil
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("capabilities: unexpected column type %T", dbValue)
	}
	if raw == "" {
		return nil
	}
	var caps []Capability
	if err := json.Unmarshal([]byte(raw), &caps); err != nil {
		return err
	}
	if err := decryptCapabilityConfigs(caps); err != nil {
		return err
	}
	return field.Set(ctx, dst, caps)
}

func (capabilitiesSerializer) Value(ctx context.Context, field *schema.Field, dst reflect.Value, fieldValue interface{}) (interface{}, error) {
	caps, _ := fieldValue.([]Capability)
	enc, err := encryptCapabilityConfigs(caps)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(enc)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func init() {
	schema.RegisterSerializer("capconf", capabilitiesSerializer{})
}
