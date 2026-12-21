// Package pi30 implements the read-only PI30 (Voltronic) inverter driver and
// its response parsers.
package pi30

import (
	"fmt"
	"time"

	bugserial "go.bug.st/serial"

	"github.com/nugweb/vitawatt/internal/pi30frame"
)

// ReadCommands is the complete whitelist of commands this driver and the
// probe may send. Anything else is rejected before touching a serial port.
var ReadCommands = []string{"QPI", "QID", "QVFW", "QPIGS", "QMOD", "QPIWS", "QPIRI"}

var readOnlyCommands = func() map[string]bool {
	m := make(map[string]bool, len(ReadCommands))
	for _, c := range ReadCommands {
		m[c] = true
	}
	return m
}()

// IsReadCommand reports whether cmd is on the read-only whitelist.
func IsReadCommand(cmd string) bool { return readOnlyCommands[cmd] }

// ValidateReadCommand rejects write or unknown commands.
func ValidateReadCommand(cmd string) error {
	if !IsReadCommand(cmd) {
		return fmt.Errorf("%w: %q", ErrNotReadOnly, cmd)
	}
	return nil
}

// EncodeCommand returns the wire frame for a whitelisted command.
func EncodeCommand(cmd string) ([]byte, error) {
	if err := ValidateReadCommand(cmd); err != nil {
		return nil, err
	}
	return pi30frame.Command(cmd), nil
}

// Port is the small part of a serial port the driver needs.
type Port interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Close() error
	ResetInputBuffer() error
	SetReadTimeout(time.Duration) error
}

// OpenSerial opens path as 2400 8N1, the PI30 default, with a read timeout.
func OpenSerial(path string, baud int, timeout time.Duration) (Port, error) {
	if baud <= 0 {
		baud = 2400
	}
	mode := &bugserial.Mode{BaudRate: baud, DataBits: 8, Parity: bugserial.NoParity, StopBits: bugserial.OneStopBit}
	p, err := bugserial.Open(path, mode)
	if err != nil {
		return nil, fmt.Errorf("open serial port: %w", err)
	}
	readTimeout := 100 * time.Millisecond
	if timeout > 0 && timeout < readTimeout {
		readTimeout = timeout
	}
	if err := p.SetReadTimeout(readTimeout); err != nil {
		_ = p.Close()
		return nil, fmt.Errorf("set serial read timeout: %w", err)
	}
	return p, nil
}
