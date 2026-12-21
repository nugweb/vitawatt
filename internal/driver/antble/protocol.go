// Package antble reads ANT BMS battery monitors over Bluetooth Low Energy
// through BlueZ's D-Bus API. The protocol decoder follows the community
// esphome-ant-bms / ant_bms_ble implementation and is verified against frames
// captured from the reference ANT@BLE16ZNUB-PD78 device.
package antble

import "fmt"

const (
	frameStart1 = 0x7e
	frameStart2 = 0xa1
	frameEnd1   = 0xaa
	frameEnd2   = 0x55
)

// Function codes.
const (
	funcStatus     = 0x11
	funcDeviceInfo = 0x12
	funcSystemLog  = 0x13
	funcChipID     = 0x14
	funcSystemInfo = 0x15
	funcGPSData    = 0x16
	funcAuth       = 0x43
	funcWriteAck   = 0x61
)

const (
	maxFrameSize = 526
	minFrameSize = 10
)

// Read-only requests. The driver only ever sends these frames; no write
// register command exists in this package (PRD D16).
var (
	StatusRequest     = BuildCommand(0x01, 0x0000, 0xbe)
	DeviceInfoRequest = BuildCommand(0x02, 0x026c, 0x20)

	readCommands = [][]byte{StatusRequest, DeviceInfoRequest}
)

// BuildCommand builds a request frame:
// 0x7E 0xA1 function address_lo address_hi value crc_lo crc_hi 0xAA 0x55.
func BuildCommand(function byte, address uint16, value byte) []byte {
	frame := make([]byte, 10)
	frame[0] = frameStart1
	frame[1] = frameStart2
	frame[2] = function
	frame[3] = byte(address) //nolint:gosec // little-endian low byte
	frame[4] = byte(address >> 8)
	frame[5] = value
	crc := CRC16(frame[1:6])
	frame[6] = byte(crc) //nolint:gosec // little-endian low byte
	frame[7] = byte(crc >> 8)
	frame[8] = frameEnd1
	frame[9] = frameEnd2
	return frame
}

// IsReadCommand reports whether b is one of the whitelisted read-only requests.
func IsReadCommand(b []byte) bool {
	for _, cmd := range readCommands {
		if len(cmd) != len(b) {
			continue
		}
		match := true
		for i := range cmd {
			if cmd[i] != b[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// CRC16 is the Modbus/ANT CRC (poly 0xA001, init 0xFFFF).
func CRC16(data []byte) uint16 {
	crc := uint16(0xffff)
	for _, b := range data {
		crc ^= uint16(b)
		for i := 0; i < 8; i++ {
			if crc&1 != 0 {
				crc = (crc >> 1) ^ 0xa001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

// Frame is one reassembled, CRC-checked frame with any extra section removed.
type Frame struct {
	Function byte
	Address  uint16
	Data     []byte
	// Raw is the plain frame layout: 7e a1 func addr_lo addr_hi data_len data... crc_lo crc_hi aa 55.
	Raw []byte
}

// Parser reassembles frames from BLE notification chunks. A frame can arrive
// split across notifications or with several frames back to back.
type Parser struct {
	buf []byte
}

// Feed adds a notification chunk and returns every complete valid frame.
// Corrupted frames are dropped and reset the buffer so a bad packet never
// poisons the next one.
func (p *Parser) Feed(chunk []byte) []Frame {
	if len(chunk) == 0 {
		return nil
	}
	if len(p.buf) > maxFrameSize {
		p.buf = nil
	}
	if len(chunk) >= 2 && chunk[0] == frameStart1 && chunk[1] == frameStart2 {
		p.buf = p.buf[:0]
	}
	p.buf = append(p.buf, chunk...)

	var out []Frame
	for {
		if len(p.buf) == 0 {
			return out
		}
		if len(p.buf) < 2 {
			return out
		}
		if p.buf[0] != frameStart1 || p.buf[1] != frameStart2 {
			p.buf = p.buf[:0]
			return out
		}
		if len(p.buf) < minFrameSize {
			return out
		}
		dataLen := int(p.buf[5])
		frameLen := 6 + dataLen + 4
		if len(p.buf) < frameLen {
			return out
		}
		hasExtra := p.buf[8+dataLen] == 0xff
		if hasExtra {
			if len(p.buf) < 12+dataLen {
				return out
			}
			frameLen = 6 + dataLen + 2 + 4 + int(p.buf[11+dataLen]) + 4
			if len(p.buf) < frameLen {
				return out
			}
		}
		if len(p.buf) < frameLen {
			return out
		}
		raw := p.buf[:frameLen]
		if raw[frameLen-2] != frameEnd1 || raw[frameLen-1] != frameEnd2 {
			p.buf = p.buf[:0]
			return out
		}
		remoteCRC := uint16(raw[6+dataLen]) | uint16(raw[7+dataLen])<<8
		if CRC16(raw[1:6+dataLen]) != remoteCRC {
			p.buf = p.buf[:0]
			return out
		}
		plain := raw
		if hasExtra {
			extraCRC := uint16(raw[frameLen-4]) | uint16(raw[frameLen-3])<<8
			if CRC16(raw[8+dataLen:frameLen-4]) != extraCRC {
				p.buf = p.buf[:0]
				return out
			}
			plain = make([]byte, 0, 10+dataLen)
			plain = append(plain, raw[:8+dataLen]...)
			plain = append(plain, raw[frameLen-2], raw[frameLen-1])
		} else {
			plain = append([]byte(nil), raw...)
		}
		payload := append([]byte(nil), plain[6:6+dataLen]...)
		out = append(out, Frame{
			Function: plain[2],
			Address:  uint16(plain[3]) | uint16(plain[4])<<8,
			Data:     payload,
			Raw:      plain,
		})
		p.buf = p.buf[len(raw):]
	}
}

// FrameToHex is a small helper for diagnostics and tests.
func FrameToHex(frame []byte) string {
	return fmt.Sprintf("%x", frame)
}
