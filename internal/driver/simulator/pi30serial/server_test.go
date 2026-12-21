package pi30serial

import (
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nugweb/vitawatt/internal/pi30frame"
)

func openClient(t *testing.T, s *Server) *os.File {
	t.Helper()
	f, err := os.OpenFile(s.Path(), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// flushInput discards any stale bytes that might still be queued from an
// earlier exchange, so each command starts from a clean frame boundary.
func flushInput(t *testing.T, f *os.File) {
	t.Helper()
	if err := unix.IoctlSetInt(int(f.Fd()), unix.TCFLSH, unix.TCIFLUSH); err != nil {
		t.Fatalf("flush pty input: %v", err)
	}
}

func writeAll(t *testing.T, f *os.File, data []byte) {
	t.Helper()
	for len(data) > 0 {
		n, err := f.Write(data)
		if err != nil {
			t.Fatalf("write pty: %v", err)
		}
		if n <= 0 {
			t.Fatal("zero-byte pty write")
		}
		data = data[n:]
	}
}

// readFrame reads exactly one CR-terminated frame with a generous deadline.
// It does not spawn a goroutine that could outlive a short select timeout.
func readFrame(t *testing.T, f *os.File) []byte {
	t.Helper()
	fd := int(f.Fd())
	deadline := time.Now().Add(10 * time.Second)
	frame := make([]byte, 0, 128)
	one := make([]byte, 1)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}} //nolint:gosec // Linux fd fits in int32
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatal("timed out waiting for a PI30 response")
			return nil
		}
		ms := int(remaining / time.Millisecond)
		pfd[0].Revents = 0
		n, err := unix.Poll(pfd, ms)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			t.Fatalf("poll pty: %v", err)
		}
		if n == 0 {
			continue
		}
		if pfd[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			t.Fatal("pty hung up while waiting for a response")
		}
		if pfd[0].Revents&unix.POLLIN == 0 {
			continue
		}
		nr, err := unix.Read(fd, one)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				continue
			}
			t.Fatalf("read pty: %v", err)
		}
		if nr == 0 {
			continue
		}
		frame = append(frame, one[0])
		if one[0] == '\r' {
			return frame
		}
		if len(frame) > pi30frame.MaxFrameLen {
			t.Fatalf("PI30 frame exceeded %d bytes", pi30frame.MaxFrameLen)
		}
	}
}

func exchange(t *testing.T, f *os.File, cmd string) []byte {
	t.Helper()
	flushInput(t, f)
	writeAll(t, f, pi30frame.Command(cmd))
	return readFrame(t, f)
}

func TestAnswersAllCommandsWithValidCRC(t *testing.T) {
	s, err := Start(Options{})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	defer func() { _ = s.Close() }()
	client := openClient(t, s)

	for _, cmd := range []string{"QPI", "QID", "QVFW", "QPIGS", "QMOD", "QPIWS", "QPIRI"} {
		wire := exchange(t, client, cmd)
		payload, err := pi30frame.DecodeResponse(wire)
		if err != nil {
			t.Fatalf("%s: invalid response frame % x: %v", cmd, wire, err)
		}
		if payload == "NAK" {
			t.Errorf("%s was answered with NAK", cmd)
		}
		switch cmd {
		case "QPI":
			if payload != "PI30" {
				t.Errorf("QPI = %q, want PI30", payload)
			}
		case "QPIWS":
			if len(payload) < 32 || strings.Trim(payload, "01") != "" {
				t.Errorf("QPIWS = %q, want 32 flag characters", payload)
			}
		case "QMOD":
			if len(payload) != 1 {
				t.Errorf("QMOD = %q, want a single mode letter", payload)
			}
		case "QPIGS":
			if len(strings.Fields(payload)) < 20 {
				t.Errorf("QPIGS = %q, want the full status field list", payload)
			}
		}
	}
}

func TestUnknownCommandIsNAKAndMalformedIsIgnored(t *testing.T) {
	s, err := Start(Options{})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	defer func() { _ = s.Close() }()
	client := openClient(t, s)

	flushInput(t, client)
	bad := pi30frame.Command("QPI")
	bad[len(bad)-2] ^= 0xFF
	writeAll(t, client, bad)
	writeAll(t, client, pi30frame.Command("ZZZZ"))
	wire := readFrame(t, client)
	payload, err := pi30frame.DecodeResponse(wire)
	if err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if payload != "NAK" {
		t.Errorf("unknown command payload = %q, want NAK", payload)
	}
}
