package telemetry

import (
	"crypto/sha256"
	"encoding/binary"
)

// TraceSampleBucket assigns a stable identifier to one of 10,000 trace cohorts.
func TraceSampleBucket(domainPrefix, stableID string) int {
	sum := sha256.Sum256([]byte(domainPrefix + "-v1:" + stableID))
	return int(binary.BigEndian.Uint64(sum[:8]) % 10000)
}
