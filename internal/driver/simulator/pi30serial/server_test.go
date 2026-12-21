package pi30serial

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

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

func readFrame(t *testing.T, f *os.File) []byte {
	t.Helper()
	type result struct {
		frame []byte
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		frame, err := pi30frame.Read(f)
		ch <- result{frame, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read frame: %v", r.err)
		}
		return r.frame
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a PI30 response")
		return nil
	}
}

func TestAnswersAllCommandsWithValidCRC(t *testing.T) {
	s, err := Start(Options{})
	if err != nil {
		t.Skipf("pty not available: %v", err)
	}
	defer func() { _ = s.Close() }()
	client := openClient(t, s)

	for _, cmd := range []string{"QPI", "QID", "QVFW", "QPIGS", "QMOD", "QPIWS", "QPIRI"} {
		if _, err := client.Write(pi30frame.Command(cmd)); err != nil {
			t.Fatalf("write %s: %v", cmd, err)
		}
		wire := readFrame(t, client)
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

	bad := pi30frame.Command("QPI")
	bad[len(bad)-2] ^= 0xFF
	if _, err := client.Write(bad); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write(pi30frame.Command("ZZZZ")); err != nil {
		t.Fatal(err)
	}
	wire := readFrame(t, client)
	payload, err := pi30frame.DecodeResponse(wire)
	if err != nil {
		t.Fatalf("invalid response: %v", err)
	}
	if payload != "NAK" {
		t.Errorf("unknown command payload = %q, want NAK", payload)
	}
}
