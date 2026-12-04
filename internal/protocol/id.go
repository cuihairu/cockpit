package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
)

var idCounter uint64
var idMutex sync.Mutex

// GenerateID generates a unique ID
// Format: {prefix}-{counter}-{random}
func GenerateID() string {
	idMutex.Lock()
	idCounter++
	count := idCounter
	idMutex.Unlock()

	// Generate the random part
	randomBytes := make([]byte, 4)
	rand.Read(randomBytes)
	randomPart := hex.EncodeToString(randomBytes)

	return formatID(count, randomPart)
}

// GenerateIDWithPrefix generates an ID with a prefix
func GenerateIDWithPrefix(prefix string) string {
	id := GenerateID()
	if prefix != "" {
		return prefix + "-" + id
	}
	return id
}

// formatID formats an ID
func formatID(count uint64, random string) string {
	// Hex-encode the counter to make the ID shorter
	countPart := hex.EncodeToString([]byte{
		byte(count >> 24),
		byte(count >> 16),
		byte(count >> 8),
		byte(count),
	})
	return countPart + "-" + random
}
