// Package proxyproto reads PROXY protocol v1 headers, as sent by v3courier
// (serve -proxy-protocol), to recover the DS's real address.
package proxyproto

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// maxHeader is the longest valid v1 header, CRLF included.
const maxHeader = 107

// ErrBadHeader means the connection didn't start with a valid v1 header.
var ErrBadHeader = errors.New("proxyproto: bad PROXY v1 header")

// ReadV1 reads a v1 header from r and returns the source address. For
// "PROXY UNKNOWN" it returns nil and no error.
func ReadV1(r *bufio.Reader) (net.Addr, error) {
	var line []byte
	for len(line) < maxHeader {
		c, err := r.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("proxyproto: read header: %w", err)
		}
		line = append(line, c)
		if c == '\n' {
			break
		}
	}
	s := string(line)
	if !strings.HasSuffix(s, "\r\n") {
		return nil, fmt.Errorf("%w: not terminated", ErrBadHeader)
	}
	fields := strings.Fields(strings.TrimSuffix(s, "\r\n"))
	if len(fields) < 2 || fields[0] != "PROXY" {
		return nil, ErrBadHeader
	}
	if fields[1] == "UNKNOWN" {
		return nil, nil
	}
	if len(fields) != 6 || (fields[1] != "TCP4" && fields[1] != "TCP6") {
		return nil, fmt.Errorf("%w: %q", ErrBadHeader, s)
	}
	ip := net.ParseIP(fields[2])
	if ip == nil || (fields[1] == "TCP4") != (ip.To4() != nil && !strings.Contains(fields[2], ":")) {
		return nil, fmt.Errorf("%w: source address %q", ErrBadHeader, fields[2])
	}
	if net.ParseIP(fields[3]) == nil {
		return nil, fmt.Errorf("%w: destination address %q", ErrBadHeader, fields[3])
	}
	port, err := strconv.ParseUint(fields[4], 10, 16)
	if err != nil {
		return nil, fmt.Errorf("%w: source port %q", ErrBadHeader, fields[4])
	}
	if _, err := strconv.ParseUint(fields[5], 10, 16); err != nil {
		return nil, fmt.Errorf("%w: destination port %q", ErrBadHeader, fields[5])
	}
	return &net.TCPAddr{IP: ip, Port: int(port)}, nil
}
