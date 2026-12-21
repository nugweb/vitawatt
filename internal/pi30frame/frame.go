// Package pi30frame builds and checks PI30 (Voltronic) protocol frames.
//
// The wire format is the same in both directions:
//
//	command  : <cmd>          <crc-hi><crc-lo>\r
//	response : (<payload>      <crc-hi><crc-lo>\r
//
// The CRC is CRC-16/XMODEM over the bytes before the CRC (the leading '(' of a
// response is part of the covered data; the CR is not). Data bytes 0x28,
// 0x0D and 0x0A are incremented by one so they cannot be mistaken for the
// leading bracket or line terminator, and CRC bytes with those values (or
// 0x00) are incremented the same way so a frame always ends at its CR.
package pi30frame

import (
	"errors"
	"fmt"
	"io"
)

// MaxFrameLen bounds a single frame so a noisy line cannot buffer forever.
const MaxFrameLen = 2048

var (
	// ErrShort means a frame is too small to carry a CRC and a CR.
	ErrShort = errors.New("pi30frame: frame too short")
	// ErrPrefix means a response does not start with '('.
	ErrPrefix = errors.New("pi30frame: response does not start with '('")
	// ErrTerminator means a frame does not end with CR.
	ErrTerminator = errors.New("pi30frame: frame does not end with CR")
	// ErrCRC means the checksum does not match the data.
	ErrCRC = errors.New("pi30frame: checksum mismatch")
	// ErrTooLong means a frame exceeded MaxFrameLen.
	ErrTooLong = errors.New("pi30frame: frame too long")
)

// CRC16 computes CRC-16/XMODEM (poly 0x1021, init 0) over data.
func CRC16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func reserved(b byte) bool {
	return b == 0x00 || b == 0x28 || b == 0x0D || b == 0x0A
}

// frameCRC returns the two CRC bytes as they appear on the wire.
func frameCRC(data []byte) (hi, lo byte) {
	c := CRC16(data)
	hi, lo = byte(c>>8), byte(c&0xFF) //nolint:gosec // a uint16 always fits in two bytes
	if reserved(hi) {
		hi++
	}
	if reserved(lo) {
		lo++
	}
	return hi, lo
}

func escape(data []byte) []byte {
	out := make([]byte, len(data))
	for i, b := range data {
		if b == 0x28 || b == 0x0D || b == 0x0A {
			b++
		}
		out[i] = b
	}
	return out
}

func unescape(data []byte) []byte {
	out := make([]byte, len(data))
	for i, b := range data {
		switch b {
		case 0x29, 0x0E, 0x0B:
			b--
		}
		out[i] = b
	}
	return out
}

// Command encodes a command (without the leading '(') as a wire frame.
func Command(cmd string) []byte {
	body := escape([]byte(cmd))
	hi, lo := frameCRC(body)
	out := make([]byte, 0, len(body)+3)
	out = append(out, body...)
	out = append(out, hi, lo, '\r')
	return out
}

// DecodeCommand checks a command frame (including its trailing CR) and returns
// the command text.
func DecodeCommand(wire []byte) (string, error) {
	if len(wire) < 3 {
		return "", ErrShort
	}
	if wire[len(wire)-1] != '\r' {
		return "", ErrTerminator
	}
	inner := wire[:len(wire)-1]
	body, got := inner[:len(inner)-2], inner[len(inner)-2:]
	hi, lo := frameCRC(body)
	if got[0] != hi || got[1] != lo {
		return "", ErrCRC
	}
	return string(unescape(body)), nil
}

// Response encodes a response payload as a wire frame.
func Response(payload string) []byte {
	body := escape([]byte(payload))
	covered := make([]byte, 0, len(body)+1)
	covered = append(covered, '(')
	covered = append(covered, body...)
	hi, lo := frameCRC(covered)
	out := make([]byte, 0, len(covered)+3)
	out = append(out, covered...)
	out = append(out, hi, lo, '\r')
	return out
}

// DecodeResponse checks a response frame (including its trailing CR) and
// returns the payload without the leading bracket.
func DecodeResponse(wire []byte) (string, error) {
	if len(wire) < 4 {
		return "", ErrShort
	}
	if wire[0] != '(' {
		return "", ErrPrefix
	}
	if wire[len(wire)-1] != '\r' {
		return "", ErrTerminator
	}
	inner := wire[:len(wire)-1] // includes '(' and the CRC
	body, got := inner[:len(inner)-2], inner[len(inner)-2:]
	hi, lo := frameCRC(body)
	if got[0] != hi || got[1] != lo {
		return "", ErrCRC
	}
	return string(unescape(body[1:])), nil
}

// Read reads one frame, including its trailing CR, from r.
func Read(r io.Reader) ([]byte, error) {
	var buf []byte
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		if n > 0 {
			buf = append(buf, one[0])
			if one[0] == '\r' {
				return buf, nil
			}
			if len(buf) > MaxFrameLen {
				return nil, ErrTooLong
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return nil, fmt.Errorf("%w: EOF before CR", ErrTerminator)
			}
			return nil, err
		}
	}
}
