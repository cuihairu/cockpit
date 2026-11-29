package storage

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm/schema"
)

// acmePrivKeySerializer encrypting serializer for the ACME private key column (vault-design.md V6
// wave 2 (2), decision D-2026-10-12-1): writes go through vault.Encrypt (v1 ciphertext), reads stay compatible
// with existing plaintext PEM rows (the historical column was never encrypted, the v0 reality). Error messages
// never carry plaintext. Certificate/issuer PEM is public material and is not encrypted.
type acmePrivKeySerializer struct{}

// vaultCiphertextV1 version prefix of vault core (internal/vault crypto.go);
// the storage side only recognizes the prefix; encoding/decoding all goes through vault.Encrypt/Decrypt.
const vaultCiphertextV1 = "v1:"

// legacyPEMPrefix prefix for recognizing plaintext PEM rows (v0 compatibility: the historical column is plaintext PEM)
const legacyPEMPrefix = "-----BEGIN"

func (acmePrivKeySerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, dbValue interface{}) error {
	var raw string
	switch v := dbValue.(type) {
	case nil:
		return nil
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("acme: unexpected private key column type %T", dbValue)
	}
	if raw == "" {
		return nil
	}
	plain := raw
	switch {
	case strings.HasPrefix(raw, vaultCiphertextV1):
		dec, err := vaultDecrypt(raw)
		if err != nil {
			return err
		}
		plain = dec
	case strings.HasPrefix(raw, legacyPEMPrefix):
		// existing plaintext rows are read back as-is (v0 compatibility; converted to ciphertext from the next save on)
	default:
		return errors.New("acme: private key column neither PEM nor encrypted")
	}
	return field.Set(ctx, dst, plain)
}

func (acmePrivKeySerializer) Value(ctx context.Context, field *schema.Field, dst reflect.Value, fieldValue interface{}) (interface{}, error) {
	plain, ok := fieldValue.(string)
	if !ok || plain == "" {
		return "", nil
	}
	return vaultEncrypt(plain)
}

func init() {
	schema.RegisterSerializer("acmeprivkey", acmePrivKeySerializer{})
}
