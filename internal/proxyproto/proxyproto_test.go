package proxyproto

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadV1(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantAddr string // "" means nil
		wantErr  bool
		rest     string
	}{
		{"tcp4", "PROXY TCP4 192.168.100.2 10.0.0.5 51838 54927\r\nIYSSD", "192.168.100.2:51838", false, "IYSSD"},
		{"tcp6", "PROXY TCP6 2001:db8::1 2001:db8::2 1000 1004\r\n", "[2001:db8::1]:1000", false, ""},
		{"mapped v4 in tcp6", "PROXY TCP6 ::ffff:192.168.1.2 2001:db8::2 1 2\r\n", "192.168.1.2:1", false, ""},
		{"unknown", "PROXY UNKNOWN\r\n", "", false, ""},
		{"no proxy header", "I\x00\x00\x00YSSD", "", true, ""},
		{"bare LF", "PROXY TCP4 1.2.3.4 5.6.7.8 1 2\n", "", true, ""},
		{"bad port", "PROXY TCP4 1.2.3.4 5.6.7.8 99999 2\r\n", "", true, ""},
		{"family mismatch", "PROXY TCP4 2001:db8::1 5.6.7.8 1 2\r\n", "", true, ""},
		{"too long", "PROXY " + strings.Repeat("x", 200), "", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := bufio.NewReader(strings.NewReader(tt.in))
			addr, err := ReadV1(r)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err %v", err)
			}
			if tt.wantErr {
				return
			}
			got := ""
			if addr != nil {
				got = addr.String()
			}
			if got != tt.wantAddr {
				t.Errorf("addr %q, want %q", got, tt.wantAddr)
			}
			rest := make([]byte, 16)
			n, err := r.Read(rest)
			if err != nil && !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			if string(rest[:n]) != tt.rest {
				t.Errorf("rest %q, want %q", rest[:n], tt.rest)
			}
		})
	}
	if _, err := ReadV1(bufio.NewReader(strings.NewReader("GET / HTTP/1.0\r\n"))); !errors.Is(err, ErrBadHeader) {
		t.Errorf("got %v", err)
	}
}
