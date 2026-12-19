package yssd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"testing"
)

// readAll splits a capture into messages.
func readAll(t *testing.T, path string) []Message {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(data)
	var msgs []Message
	for {
		m, err := Read(r)
		if errors.Is(err, io.EOF) {
			return msgs
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		msgs = append(msgs, m)
	}
}

func types(msgs []Message) []uint32 {
	var out []uint32
	for _, m := range msgs {
		out = append(out, m.Type)
	}
	return out
}

// Golden tests against two real sessions between two DSes (profiles 572 and
// 573).
func TestGoldenReceiveSession(t *testing.T) {
	ds := readAll(t, "testdata/receive_ds.bin")
	srv := readAll(t, "testdata/receive_srv.bin")
	if got, want := types(ds), []uint32{TypeLogin, TypeCheckMail, TypeNextLetter, TypeGetLetter, TypeNextLetter, TypeGetLetter}; !slices.Equal(got, want) {
		t.Fatalf("DS types %x, want %x", got, want)
	}
	login, err := ParseLogin(ds[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	if login.TitleID != 1004 || login.ProfileID != 572 || len(login.Token) != 48 {
		t.Errorf("login %+v", login)
	}
	for _, m := range ds[1:] {
		if box, err := m.Box(); err != nil || box != 1 {
			t.Errorf("type %#x box %d, %v", m.Type, box, err)
		}
	}

	// Our encoders must reproduce the replies the DS accepted, byte for byte.
	letter1, letter2 := srv[3].Body[8:], srv[5].Body[8:]
	want := [][]byte{LoginOK(1), OK(2), OK(0), LetterData(letter1), OK(0), LetterData(letter2)}
	raw, err := os.ReadFile("testdata/receive_srv.bin")
	if err != nil {
		t.Fatal(err)
	}
	if got := bytes.Join(want, nil); !bytes.Equal(got, raw) {
		t.Errorf("re-encoded replies differ from capture")
	}
	if len(letter1) != 0x100 || len(letter2) != 0x100 {
		t.Errorf("letter sizes %d, %d", len(letter1), len(letter2))
	}
}

func TestGoldenSendSession(t *testing.T) {
	ds := readAll(t, "testdata/send_ds.bin")
	if got, want := types(ds), []uint32{TypeLogin, TypeUploadLetter, TypeResolve}; !slices.Equal(got, want) {
		t.Fatalf("DS types %x, want %x", got, want)
	}
	up, err := ParseUpload(ds[1].Body)
	if err != nil {
		t.Fatal(err)
	}
	if up.Box != 1 || up.Size != 0x100 || len(up.First) != 0x100 {
		t.Errorf("upload box %d size %d len %d", up.Box, up.Size, len(up.First))
	}
	ids, err := ParseResolve(ds[2].Body)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []uint32{573}) {
		t.Errorf("resolve ids %v", ids)
	}
	raw, err := os.ReadFile("testdata/send_srv.bin")
	if err != nil {
		t.Fatal(err)
	}
	if got := append(LoginOK(1), OK(0x100)...); !bytes.Equal(got, raw) {
		t.Errorf("re-encoded replies differ from capture")
	}
}

func TestRead(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want error
	}{
		{"ok", OK(5), nil},
		{"empty", nil, io.EOF},
		{"length too small", []byte{0x0b, 0, 0, 0}, ErrBadLength},
		{"length too large", []byte{0x01, 0x10, 0, 0}, ErrBadLength},
		{"bad magic", []byte{0x0c, 0, 0, 0, 'Y', 'S', 'S', 'X', 1, 0, 0, 0}, ErrBadMagic},
		{"truncated body", OK(5)[:14], io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Read(bytes.NewReader(tt.in))
			if !errors.Is(err, tt.want) {
				t.Errorf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestParsers(t *testing.T) {
	login := EncodeLogin(Login{TitleID: 1004, ProfileID: 9, Token: "tok"})
	m, err := Read(bytes.NewReader(login))
	if err != nil {
		t.Fatal(err)
	}
	if l, err := ParseLogin(m.Body); err != nil || l.Token != "tok" || l.ProfileID != 9 {
		t.Errorf("login round trip %+v %v", l, err)
	}

	tests := []struct {
		name string
		fn   func() error
		ok   bool
	}{
		{"login short", func() error { _, err := ParseLogin(Words(0, 1)); return err }, false},
		{"login long token", func() error {
			_, err := ParseLogin(append(Words(0, 1, 2), bytes.Repeat([]byte{'a'}, 400)...))
			return err
		}, false},
		{"upload too big", func() error { _, err := ParseUpload(Words(1, MaxLetterSize+1)); return err }, false},
		{"upload in chunks", func() error {
			u, err := ParseUpload(append(Words(2, 0x77c), make([]byte, 0x400)...))
			if err == nil && len(u.First) != 0x400 {
				err = fmt.Errorf("first chunk of %d bytes", len(u.First))
			}
			return err
		}, true},
		{"upload's first chunk truncated", func() error { _, err := ParseUpload(append(Words(2, 0x77c), make([]byte, 0x3ff)...)); return err }, false},
		{"upload truncated", func() error { _, err := ParseUpload(append(Words(1, 8), 1, 2)); return err }, false},
		{"resolve too many", func() error { _, err := ParseResolve(Words(33)); return err }, false},
		{"resolve truncated", func() error { _, err := ParseResolve(Words(2, 7)); return err }, false},
		{"resolve ok", func() error { _, err := ParseResolve(Words(2, 7, 8)); return err }, true},
		{"address short", func() error { _, err := ParseAddress(Words(1)); return err }, false},
		{"chunk too big", func() error { _, err := ParseChunk(Words(1, 0x401)); return err }, false},
		{"chunk truncated", func() error { _, err := ParseChunk(append(Words(1, 4), 1, 2)); return err }, false},
		{"chunk short", func() error { _, err := ParseChunk(Words(1)); return err }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.fn(); (err == nil) != tt.ok {
				t.Errorf("err = %v", err)
			}
		})
	}

	if got := Resolved([]uint32{573, 572}); !bytes.Equal(got[12:], Words(2, 573, 572)) {
		t.Errorf("Resolved body % x", got[12:])
	}
}

func TestParseChunk(t *testing.T) {
	tests := []struct {
		name string
		body []byte
		want Chunk
	}{
		{"more", append(Words(1, 3), 'a', 'b', 'c'), Chunk{More: true, Data: []byte("abc")}},
		{"last", append(Words(0, 2), 'd', 'e'), Chunk{Data: []byte("de")}},
		{"empty", Words(0, 0), Chunk{Data: []byte{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseChunk(tt.body)
			if err != nil || got.More != tt.want.More || !bytes.Equal(got.Data, tt.want.Data) {
				t.Errorf("got %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestLetterDataChunks(t *testing.T) {
	letter := make([]byte, 0x77c)
	for i := range letter {
		letter[i] = byte(i)
	}
	tests := []struct {
		name string
		in   []byte
		want []Chunk
	}{
		{"empty", nil, []Chunk{{Data: []byte{}}}},
		{"FF3 letter", letter[:0x100], []Chunk{{Data: letter[:0x100]}}},
		{"exactly one chunk", letter[:0x400], []Chunk{{Data: letter[:0x400]}}},
		{"Ring of Fates item", letter, []Chunk{{More: true, Data: letter[:0x400]}, {Data: letter[0x400:]}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := bytes.NewReader(LetterData(tt.in))
			var got []Chunk
			for r.Len() > 0 {
				m, err := Read(r)
				if err != nil {
					t.Fatal(err)
				}
				if m.Type != TypeLetterData {
					t.Fatalf("type %#x", m.Type)
				}
				c, err := ParseChunk(m.Body)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, c)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("%d chunks, want %d", len(got), len(tt.want))
			}
			for i := range got {
				if got[i].More != tt.want[i].More || !bytes.Equal(got[i].Data, tt.want[i].Data) {
					t.Errorf("chunk %d: more %v, %d bytes; want more %v, %d bytes", i, got[i].More, len(got[i].Data), tt.want[i].More, len(tt.want[i].Data))
				}
			}
		})
	}
}
