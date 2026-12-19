package letter

import (
	"encoding/binary"
	"errors"
	"testing"
)

func build(sender uint32, name, text string) []byte {
	b := make([]byte, Size)
	binary.LittleEndian.PutUint32(b[0:], sender)
	binary.LittleEndian.PutUint32(b[4:], 0xffffffff)
	binary.LittleEndian.PutUint32(b[8:], 850)
	copy(b[0x10:], name)
	copy(b[0x30:], text)
	return b
}

func TestDecode(t *testing.T) {
	long := build(1, "n", "")
	for i := 0x30; i < 0xd0; i++ {
		long[i] = 'x'
	}
	tests := []struct {
		name    string
		in      []byte
		want    Letter
		wantErr error
	}{
		{"captured shape", build(572, "melonDS", "HELLO"), Letter{SenderID: 572, Field04: -1, Kind: 850, Name: "melonDS", Text: "HELLO"}, nil},
		{"non-ASCII replaced", build(1, "a\x01b", "caf\xe9"), Letter{SenderID: 1, Field04: -1, Kind: 850, Name: "a?b", Text: "caf?"}, nil},
		{"text fills its field", long, Letter{SenderID: 1, Field04: -1, Kind: 850, Name: "n", Text: string(long[0x30:0xd0])}, nil},
		{"header only", build(7, "x", "")[:0x30], Letter{SenderID: 7, Field04: -1, Kind: 850, Name: "x"}, nil},
		{"too short", make([]byte, 0x2f), Letter{}, ErrShort},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Decode(tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err %v", err)
			}
			if got != tt.want {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}
