package pi30frame

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

func TestKnownCRC16Vectors(t *testing.T) {
	// Vector from the protocol documentation / mpp-solar command table.
	cases := map[string]uint16{
		"QPI":   0xBEAC,
		"QPIGS": 0xB7A9,
	}
	for s, want := range cases {
		if got := CRC16([]byte(s)); got != want {
			t.Errorf("CRC16(%q) = %04X, want %04X", s, got, want)
		}
	}
}

func TestCommandFramesMatchKnownBytes(t *testing.T) {
	cases := map[string]string{
		"QPI":   "515049" + "beac" + "0d",
		"QPIGS": "5150494753" + "b7a9" + "0d",
	}
	for cmd, want := range cases {
		wire := Command(cmd)
		if got := hex.EncodeToString(wire); got != want {
			t.Errorf("Command(%q) = %s, want %s", cmd, got, want)
		}
		dec, err := DecodeCommand(wire)
		if err != nil || dec != cmd {
			t.Errorf("DecodeCommand(%q) = %q, %v", cmd, dec, err)
		}
	}
}

func TestResponseFramesRoundTrip(t *testing.T) {
	payloads := []string{
		"PI30",
		"VERFW:00072.70",
		"000.0 00.0 230.0 49.9 0161 0119 003 460 57.50 012 100 0069 0014 103.8 57.45 00000 00110110 00 00 00856 010",
		"NAK",
		// Bytes that must be escaped so they cannot look like a bracket or CR.
		"weird (data\r\ninside",
	}
	for _, p := range payloads {
		wire := Response(p)
		if wire[0] != '(' || wire[len(wire)-1] != '\r' {
			t.Errorf("Response(%q) has bad delimiters: % x", p, wire)
		}
		for _, b := range wire[1 : len(wire)-1] {
			if b == 0x0D || b == 0x0A || (b == 0x28 && len(wire) > 1) {
				// The payload region must not contain raw delimiters; the CRC
				// bytes are also adjusted, so only '(' at index 0 is allowed.
				if b == 0x28 {
					t.Errorf("Response(%q) leaked '(': % x", p, wire)
				}
			}
		}
		got, err := DecodeResponse(wire)
		if err != nil || got != p {
			t.Errorf("DecodeResponse(Response(%q)) = %q, %v", p, got, err)
		}
	}
}

func TestResponsePI30KnownBytes(t *testing.T) {
	// The '(' is part of the covered data: CRC16("(PI30") = 0x9A0B.
	wire := Response("PI30")
	want := "28" + "50493330" + "9a0b" + "0d"
	if got := hex.EncodeToString(wire); got != want {
		t.Errorf("Response(PI30) = %s, want %s", got, want)
	}
}

func TestDecodeRejectsBrokenFrames(t *testing.T) {
	good := Response("PI30")
	badCRC := append([]byte(nil), good...)
	badCRC[len(badCRC)-2] ^= 0xFF

	if _, err := DecodeResponse(badCRC); !errors.Is(err, ErrCRC) {
		t.Errorf("bad CRC error = %v, want ErrCRC", err)
	}
	if _, err := DecodeResponse(good[:len(good)-1]); !errors.Is(err, ErrTerminator) {
		t.Errorf("missing CR error = %v, want ErrTerminator", err)
	}
	if _, err := DecodeResponse(append([]byte("X"), good[1:]...)); !errors.Is(err, ErrPrefix) {
		t.Errorf("bad prefix error = %v, want ErrPrefix", err)
	}
	if _, err := DecodeResponse([]byte("(")); !errors.Is(err, ErrShort) {
		t.Errorf("short frame error = %v, want ErrShort", err)
	}
	if _, err := DecodeCommand([]byte("QP")); !errors.Is(err, ErrShort) {
		t.Errorf("short command error = %v, want ErrShort", err)
	}
}

func TestReadReturnsOneFramePerCall(t *testing.T) {
	stream := append(Command("QPI"), Command("QMOD")...)
	r := bytes.NewReader(stream)

	first, err := Read(r)
	if err != nil {
		t.Fatal(err)
	}
	if cmd, err := DecodeCommand(first); err != nil || cmd != "QPI" {
		t.Errorf("first = %q, %v", cmd, err)
	}
	second, err := Read(r)
	if err != nil {
		t.Fatal(err)
	}
	if cmd, err := DecodeCommand(second); err != nil || cmd != "QMOD" {
		t.Errorf("second = %q, %v", cmd, err)
	}
}

func TestReservedBytesNeverAppearRaw(t *testing.T) {
	// Try every CRC value range through payloads and make sure a frame never
	// contains CR or LF before its terminator.
	for i := 0; i < 256; i++ {
		wire := Response(string([]byte{byte(i)}))
		for j, b := range wire[:len(wire)-1] {
			if b == '\r' || b == '\n' {
				t.Fatalf("payload %d produced raw delimiter at %d: % x", i, j, wire)
			}
		}
	}
}
