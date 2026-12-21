package probe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/nugweb/vitawatt/internal/driver/pi30"
)

// Modbus read-only function codes. Nothing else may be put on the wire.
const (
	modbusReadHolding byte = 0x03
	modbusReadInput   byte = 0x04
)

// ErrModbusWriteForbidden is returned before any byte is sent for a function
// code outside the read-only whitelist.
var ErrModbusWriteForbidden = errors.New("probe: modbus function is not read-only")

func validateModbusFunction(fn byte) error {
	if fn != modbusReadHolding && fn != modbusReadInput {
		return fmt.Errorf("%w: 0x%02x", ErrModbusWriteForbidden, fn)
	}
	return nil
}

func crc16Modbus(data []byte) uint16 {
	var crc uint16 = 0xFFFF
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}

func buildModbusReadRequest(slave int, fn byte, address, quantity uint16) ([]byte, error) {
	if err := validateModbusFunction(fn); err != nil {
		return nil, err
	}
	if slave < 1 || slave > 247 {
		return nil, fmt.Errorf("probe: invalid modbus slave %d", slave)
	}
	out := []byte{byte(slave), fn, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(out[2:4], address)
	binary.BigEndian.PutUint16(out[4:6], quantity)
	crc := crc16Modbus(out)
	out = append(out, byte(crc), byte(crc>>8)) //nolint:gosec // low byte of a uint16
	return out, nil
}

func probeModbus(ctx context.Context, opt Options, logger *rawLogger) (Report, bool) {
	report := Report{Protocol: "Modbus RTU", Compatible: true, Redacted: true}
	for _, baud := range opt.ModbusBauds {
		if ctx.Err() != nil {
			return Report{}, false
		}
		p, err := pi30.OpenSerial(opt.Port, baud, opt.Timeout)
		if err != nil {
			return Report{}, false
		}
		setReadTimeout(p, opt.Timeout)
		ex := &exchange{port: p, log: logger, timeout: opt.Timeout}
		for _, slave := range opt.ModbusSlaves {
			if ctx.Err() != nil {
				_ = ex.close()
				return Report{}, false
			}
			ok, data, _ := ex.modbusRead(ctx, slave, modbusReadHolding, 0, 2)
			if !ok {
				ok, data, _ = ex.modbusRead(ctx, slave, modbusReadInput, 0, 2)
			}
			if ok {
				_ = ex.close()
				report.Baud = baud
				report.Summary = fmt.Sprintf("Read-only Modbus RTU responded at %d baud (slave %d, %d bytes).", baud, slave, len(data))
				report.Answers = map[string]string{
					"function":  fmt.Sprintf("0x%02x", modbusReadHolding),
					"slave":     fmt.Sprintf("%d", slave),
					"registers": fmt.Sprintf("%d", len(data)/2),
				}
				return report, true
			}
		}
		_ = ex.close()
	}
	return Report{}, false
}

// modbusRead sends a read-only request. It validates the function before it
// touches the port, so injected write functions (06/16) write zero bytes.
func (e *exchange) modbusRead(ctx context.Context, slave int, fn byte, address, quantity uint16) (bool, []byte, error) {
	req, err := buildModbusReadRequest(slave, fn, address, quantity)
	if err != nil {
		return false, nil, err
	}
	if err := e.port.ResetInputBuffer(); err != nil {
		return false, nil, err
	}
	e.log.write("TX", req)
	if err := writeFull(e.port, req); err != nil {
		return false, nil, err
	}
	resp, err := readModbusResponse(ctx, e.port, e.timeout, e.log)
	if err != nil {
		return false, nil, err
	}
	if len(resp) < 5 {
		return false, nil, fmt.Errorf("probe: short modbus response")
	}
	if int(resp[0]) != slave {
		return false, nil, fmt.Errorf("probe: modbus slave mismatch")
	}
	if resp[1] != fn && resp[1] != fn|0x80 {
		return false, nil, fmt.Errorf("probe: modbus function mismatch")
	}
	gotCRC := binary.LittleEndian.Uint16(resp[len(resp)-2:])
	if crc16Modbus(resp[:len(resp)-2]) != gotCRC {
		return false, nil, fmt.Errorf("probe: modbus CRC mismatch")
	}
	if resp[1]&0x80 != 0 {
		return true, nil, nil
	}
	count := int(resp[2])
	if count == 0 || len(resp) != 3+count+2 {
		return false, nil, fmt.Errorf("probe: modbus byte count mismatch")
	}
	return true, resp[3 : 3+count], nil
}

func readModbusResponse(ctx context.Context, p interface{ Read([]byte) (int, error) }, timeout time.Duration, log *rawLogger) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	head := make([]byte, 3)
	got := 0
	for got < len(head) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("probe: modbus timeout")
		}
		n, err := p.Read(head[got:])
		if err != nil {
			return nil, err
		}
		if n > 0 {
			log.write("RX", head[got:got+n])
			got += n
		}
	}
	// Exception responses carry only function|0x80 and one exception byte.
	if head[1]&0x80 != 0 {
		rest := make([]byte, 2)
		if err := readExact(ctx, p, rest, deadline, log); err != nil {
			return nil, err
		}
		return append(head, rest...), nil
	}
	need := int(head[2]) + 2
	tail := make([]byte, need)
	if err := readExact(ctx, p, tail, deadline, log); err != nil {
		return nil, err
	}
	return append(head, tail...), nil
}

func readExact(ctx context.Context, p interface{ Read([]byte) (int, error) }, dst []byte, deadline time.Time, log *rawLogger) error {
	got := 0
	for got < len(dst) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("probe: modbus timeout")
		}
		n, err := p.Read(dst[got:])
		if err != nil {
			return err
		}
		if n > 0 {
			log.write("RX", dst[got:got+n])
			got += n
		}
	}
	return nil
}
