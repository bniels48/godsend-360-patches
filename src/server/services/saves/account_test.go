package saves

import (
	"crypto/hmac"
	"crypto/rc4"
	"crypto/sha1"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func TestBlockToOffsetMatchesSTFS(t *testing.T) {
	const header = 0x971A // data starts at 0xA000
	cases := []struct {
		block   uint32
		sep     byte
		backing uint32
	}{
		{0, 0, 2}, {1, 0, 3}, {0xA9, 0, 0xAB}, // read-write: L0 pair first
		{1017, 0, 1031},            // past 0xAA: L0 pairs plus the L1 pair
		{1, 1, 2}, {0xAA, 1, 0xAD}, // read-only: single tables
	}
	for _, c := range cases {
		if got := blockToOffset(header, c.block, c.sep, 0); got != 0xA000+c.backing*0x1000 {
			t.Errorf("block %d sep %d: offset %#x, want backing %d (%#x)", c.block, c.sep, got, c.backing, 0xA000+c.backing*0x1000)
		}
	}
}

// buildProfile makes a minimal read-write STFS package holding one encrypted
// Account file, the way the console writes them.
func buildProfile(t *testing.T, gamertag string) []byte {
	t.Helper()
	const header = 0x971A
	data := make([]byte, 0xA000+6*0x1000)
	copy(data, "CON ")
	binary.BigEndian.PutUint32(data[vdHeaderSizeOff:], header)
	data[vdBlockSeparationOff] = 0 // read-write
	binary.LittleEndian.PutUint16(data[vdFileTableBlockCount:], 1)
	binary.BigEndian.PutUint32(data[vdTotalAllocBlocks:], 2)

	// Account plaintext: 8-byte confounder, two flag words, UTF-16BE tag.
	plain := make([]byte, 0x184)
	for i, u := range utf16.Encode([]rune(gamertag)) {
		binary.BigEndian.PutUint16(plain[0x10+2*i:], u)
	}
	mac := hmac.New(sha1.New, retailAccountKey)
	mac.Write(plain)
	hash := mac.Sum(nil)[:0x10]
	mac = hmac.New(sha1.New, retailAccountKey)
	mac.Write(hash)
	c, _ := rc4.NewCipher(mac.Sum(nil)[:0x10])
	enc := make([]byte, len(plain))
	c.XORKeyStream(enc, plain)
	account := append(append([]byte{}, hash...), enc...)

	// File table in block 0, Account in block 1.
	ft := blockToOffset(header, 0, 0, 2)
	entry := data[ft : ft+0x40]
	copy(entry, "Account")
	entry[0x28] = 0x40 | byte(len("Account"))
	entry[0x2F] = 1 // start block
	binary.BigEndian.PutUint32(entry[0x34:], uint32(len(account)))
	copy(data[blockToOffset(header, 1, 0, 2):], account)
	return data
}

func TestExtractGamertagFromProfilePackage(t *testing.T) {
	if got := ExtractGamertagFromProfilePackage(buildProfile(t, "Major Nelson")); got != "Major Nelson" {
		t.Fatalf("gamertag = %q", got)
	}
}
