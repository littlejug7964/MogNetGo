// Package letter decodes the known fields of a Mognet letter. The server
// relays letters as opaque bytes; decoding is for logs and moderation.
//
// Layout (0x100 bytes from the DS's send buffer at arm9 0x020c5cac):
//
//	+0x00 u32       sender GameSpy profile id; the receiving DS drops letters
//	                whose sender isn't on its friend list (arm9 0x206dea0)
//	+0x04 i32       -1 so far (the recipient travels separately, in 0xD0)
//	+0x08 u32       850 so far
//	+0x0C u32       0 so far
//	+0x10 char[32]  sender name (copied into the receiver's friend entry)
//	+0x30 char[160] text
//	+0xD0 ...       not decoded
package letter

import (
	"encoding/binary"
	"errors"
	"strings"
)

// Size is the size of every letter seen so far.
const Size = 0x100

// Letter holds the decoded fields.
type Letter struct {
	SenderID uint32
	Field04  int32
	Kind     uint32
	Field0C  uint32
	Name     string
	Text     string
}

// ErrShort means the letter is too short to hold its header.
var ErrShort = errors.New("letter: too short")

// Decode reads the known fields. Text fields are cut at their first NUL;
// bytes outside printable ASCII become '?', since the text encoding isn't
// confirmed yet.
func Decode(b []byte) (Letter, error) {
	if len(b) < 0x30 {
		return Letter{}, ErrShort
	}
	l := Letter{
		SenderID: binary.LittleEndian.Uint32(b[0:]),
		Field04:  int32(binary.LittleEndian.Uint32(b[4:])),
		Kind:     binary.LittleEndian.Uint32(b[8:]),
		Field0C:  binary.LittleEndian.Uint32(b[12:]),
		Name:     cString(b[0x10:0x30]),
	}
	if len(b) > 0x30 {
		l.Text = cString(b[0x30:min(len(b), 0xd0)])
	}
	return l, nil
}

func cString(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		if c == 0 {
			break
		}
		if c < 0x20 || c > 0x7e {
			c = '?'
		}
		sb.WriteByte(c)
	}
	return sb.String()
}
