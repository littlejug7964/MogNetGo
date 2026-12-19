// Package yssd encodes and decodes the Square Enix DS mail protocol used by
// Final Fantasy III and Ring of Fates, named after its magic. Every message, both directions:
//
//	u32 total length (header included) | u32 magic "YSSD" | u32 type | body
//
// all little-endian. Addresses in comments are overlay 6 of the US FF3 ROM;
// Ring of Fates (overlay 34) has the same code.
package yssd

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Magic is "YSSD" read as a little-endian u32.
const Magic uint32 = 0x44535359

// HeaderSize is length + magic + type.
const HeaderSize = 12

// MaxMessageSize bounds what the server reads. The largest DS message is a
// letter upload: 0x14 + 0x400 bytes.
const MaxMessageSize = 0x1000

// Message types.
const (
	// Generic replies (server -> DS), handled by 0x21452ec.
	TypeOK    uint32 = 0xC9 // {u32 value}
	TypeError uint32 = 0xCA // {u32 code}

	TypeGetLetter    uint32 = 0xCC // DS: {u32 box}; reply TypeLetterData chunks
	TypeUploadLetter uint32 = 0xCD // DS: {u32 box, u32 len, first ≤0x400 bytes}, then 0xCF chunks; reply OK{len} at the end
	TypeLetterData   uint32 = 0xCF // both ways: {u32 more, u32 len, data[len]}; a letter in chunks
	TypeAddress      uint32 = 0xD0 // DS: {u32 box, u32 recipient}; reply OK
	TypeNextLetter   uint32 = 0xD1 // DS: {u32 box}; reply OK
	TypeCheckMail    uint32 = 0xD2 // DS: {u32 box}; reply OK{count}
	TypeLogin        uint32 = 0xD3 // DS: {u32 0, u32 f1, u32 profile, token}
	TypeLoginOK      uint32 = 0xD4 // server: {u32 value}
	TypeResolve      uint32 = 0xD5 // DS: {u32 n, u32 ids[n]}; reply TypeResolved
	TypeResolved     uint32 = 0xD6 // server: {u32 n, u32 values[n]}
)

// MaxLetterSize bounds the letters the server accepts. The largest seen is
// a Ring of Fates item of 0x77c bytes.
const MaxLetterSize = 0x1000

// Limits the DS enforces.
const (
	MaxChunkSize    = 0x400 // data per 0xCD or 0xCF message (0x214595c)
	MaxTokenLen     = 0x12c // 300 characters; builder copies at most 0x12d with the NUL
	MaxResolveBatch = 32    // 0x2147df0
)

var (
	// ErrBadMagic means the message doesn't start with the YSSD magic.
	ErrBadMagic = errors.New("yssd: bad magic")
	// ErrBadLength means the length field is out of range.
	ErrBadLength = errors.New("yssd: bad length")
	// ErrShortBody means a message is too short for its type.
	ErrShortBody = errors.New("yssd: message body too short")
)

// Message is one framed message.
type Message struct {
	Type uint32
	Body []byte // everything after the 12-byte header
}

// Read reads one message.
func Read(r io.Reader) (Message, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:4]); err != nil {
		return Message{}, err
	}
	n := binary.LittleEndian.Uint32(hdr[:4])
	if n < HeaderSize || n > MaxMessageSize {
		return Message{}, fmt.Errorf("%w: %d", ErrBadLength, n)
	}
	if _, err := io.ReadFull(r, hdr[4:]); err != nil {
		return Message{}, fmt.Errorf("yssd: read header: %w", unexpectedEOF(err))
	}
	if m := binary.LittleEndian.Uint32(hdr[4:8]); m != Magic {
		return Message{}, fmt.Errorf("%w: %#x", ErrBadMagic, m)
	}
	body := make([]byte, n-HeaderSize)
	if _, err := io.ReadFull(r, body); err != nil {
		return Message{}, fmt.Errorf("yssd: read body: %w", unexpectedEOF(err))
	}
	return Message{Type: binary.LittleEndian.Uint32(hdr[8:12]), Body: body}, nil
}

func unexpectedEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Encode frames a message.
func Encode(typ uint32, body []byte) []byte {
	out := make([]byte, HeaderSize, HeaderSize+len(body))
	binary.LittleEndian.PutUint32(out[0:4], uint32(HeaderSize+len(body)))
	binary.LittleEndian.PutUint32(out[4:8], Magic)
	binary.LittleEndian.PutUint32(out[8:12], typ)
	return append(out, body...)
}

// Words encodes u32 fields as a body.
func Words(vals ...uint32) []byte {
	b := make([]byte, 0, 4*len(vals))
	for _, v := range vals {
		b = binary.LittleEndian.AppendUint32(b, v)
	}
	return b
}

func word(b []byte, i int) (uint32, error) {
	if len(b) < 4*(i+1) {
		return 0, ErrShortBody
	}
	return binary.LittleEndian.Uint32(b[4*i:]), nil
}

// Box returns the first u32 of a mail request (0xCC, 0xD1, 0xD2): which
// mailbox it is about. FF3 only uses box 1.
func (m Message) Box() (uint32, error) { return word(m.Body, 0) }

// Login is a decoded 0xD3 (builder 0x21476f4).
type Login struct {
	Field0    uint32 // always 0 so far
	TitleID   uint32 // game and region; see package title
	ProfileID uint32 // the player's GameSpy profile id
	Token     string // NAS service-location token
}

// ParseLogin decodes a login body.
func ParseLogin(body []byte) (Login, error) {
	var l Login
	var err error
	if l.Field0, err = word(body, 0); err != nil {
		return l, err
	}
	if l.TitleID, err = word(body, 1); err != nil {
		return l, err
	}
	if l.ProfileID, err = word(body, 2); err != nil {
		return l, err
	}
	tok := body[12:]
	for i, c := range tok {
		if c == 0 {
			tok = tok[:i]
			break
		}
	}
	if len(tok) > MaxTokenLen {
		return l, fmt.Errorf("yssd: token of %d bytes", len(tok))
	}
	l.Token = string(tok)
	return l, nil
}

// EncodeLogin builds a login (for tests and tools).
func EncodeLogin(l Login) []byte {
	body := append(Words(l.Field0, l.TitleID, l.ProfileID), l.Token...)
	return Encode(TypeLogin, append(body, 0))
}

// Upload is a decoded 0xCD (builder 0x21458fc).
type Upload struct {
	Box   uint32 // mailbox; always 1 in FF3
	Size  uint32 // of the whole letter; the DS only accepts OK{Size} back
	First []byte // the first chunk; when shorter than Size, 0xCF chunks follow
}

// ParseUpload decodes a letter upload.
func ParseUpload(body []byte) (Upload, error) {
	var u Upload
	var err error
	if u.Box, err = word(body, 0); err != nil {
		return u, err
	}
	if u.Size, err = word(body, 1); err != nil {
		return u, err
	}
	if u.Size > MaxLetterSize {
		return u, fmt.Errorf("yssd: letter of %d bytes", u.Size)
	}
	n := min(u.Size, MaxChunkSize)
	if len(body) < 8+int(n) {
		return u, ErrShortBody
	}
	u.First = body[8 : 8+n]
	return u, nil
}

// Chunk is a decoded 0xCF: part of a letter, after the part in 0xCD.
type Chunk struct {
	More bool // more chunks follow
	Data []byte
}

// ParseChunk decodes a letter chunk.
func ParseChunk(body []byte) (Chunk, error) {
	more, err := word(body, 0)
	if err != nil {
		return Chunk{}, err
	}
	n, err := word(body, 1)
	if err != nil {
		return Chunk{}, err
	}
	if n > MaxChunkSize {
		return Chunk{}, fmt.Errorf("yssd: chunk of %d bytes", n)
	}
	if len(body) < 8+int(n) {
		return Chunk{}, ErrShortBody
	}
	return Chunk{More: more != 0, Data: body[8 : 8+n]}, nil
}

// ParseResolve decodes a 0xD5 batch of GameSpy profile ids (0x2147dc8).
func ParseResolve(body []byte) ([]uint32, error) {
	n, err := word(body, 0)
	if err != nil {
		return nil, err
	}
	if n > MaxResolveBatch {
		return nil, fmt.Errorf("yssd: resolve batch of %d", n)
	}
	ids := make([]uint32, n)
	for i := range ids {
		if ids[i], err = word(body, 1+i); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Address is a decoded 0xD0.
type Address struct {
	Box       uint32 // mailbox, as in the upload
	Recipient uint32 // a value from 0xD6
}

// ParseAddress decodes 0xD0.
func ParseAddress(body []byte) (Address, error) {
	var a Address
	var err error
	if a.Box, err = word(body, 0); err != nil {
		return a, err
	}
	if a.Recipient, err = word(body, 1); err != nil {
		return a, err
	}
	return a, nil
}

// Replies.

// OK is the generic success reply.
func OK(value uint32) []byte { return Encode(TypeOK, Words(value)) }

// Error is the generic error reply. Codes seen in the DS handler: 0x15,
// 0x18, 0x1B, 0x1D (screen text not yet known).
func Error(code uint32) []byte { return Encode(TypeError, Words(code)) }

// LoginOK answers a login. The DS stores value at ctx+0xDEC.
func LoginOK(value uint32) []byte { return Encode(TypeLoginOK, Words(value)) }

// LetterData sends a letter in as many 0xCF messages as it needs, sent back
// to back. The DS keeps reading chunks until one says no more follow.
func LetterData(letter []byte) []byte {
	var out []byte
	for {
		n := min(len(letter), MaxChunkSize)
		var more uint32
		if n < len(letter) {
			more = 1
		}
		out = append(out, Encode(TypeLetterData, append(Words(more, uint32(n)), letter[:n]...))...)
		if more == 0 {
			return out
		}
		letter = letter[n:]
	}
}

// Resolved answers a resolve batch; values must match the request 1:1.
func Resolved(values []uint32) []byte {
	return Encode(TypeResolved, append(Words(uint32(len(values))), Words(values...)...))
}
