package domain

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"
)

// NewUUIDv7 формирует упорядоченный по времени UUID версии 7.
func NewUUIDv7() string {
	const (
		uuidLen     = 16
		versionBits = 0x70
		versionMask = 0x0f
		variantBits = 0x80
		variantMask = 0x3f
		timeBytes   = 6
		tsBufLen    = 8
	)

	var raw [uuidLen]byte
	_, _ = rand.Read(raw[:])

	nowMs := uint64(max(time.Now().UnixMilli(), 0))
	var tsBuf [tsBufLen]byte
	binary.BigEndian.PutUint64(tsBuf[:], nowMs)
	copy(raw[:timeBytes], tsBuf[2:])

	raw[6] = versionBits | (raw[6] & versionMask)
	raw[8] = variantBits | (raw[8] & variantMask)

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}
