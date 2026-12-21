// Package pi30serial exposes a PI30 inverter simulator on a pseudo terminal
// (pty). It lets the pi30 driver and probe be tested as if a real serial
// inverter were attached to /dev/ttyUSB0.
package pi30serial

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/nugweb/vitawatt/internal/driver/simulator"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

// Options configures the serial simulator. Zero values are usable.
type Options struct {
	// World supplies the inverter readings. When nil a default world is used.
	World *simulator.World
	// Responder overrides the world's PI30 answers. Return ok=false (or an
	// empty payload) to answer NAK.
	Responder func(cmd string) (payload string, ok bool)
}

// Server is a running pty-backed PI30 responder.
type Server struct {
	path      string
	master    int
	slave     int
	world     *simulator.World
	responder func(string) (string, bool)
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// Start opens a pty pair and begins answering PI30 frames on its slave path.
func Start(opt Options) (*Server, error) {
	master, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	cleanup := func() { _ = unix.Close(master) }

	if err := unix.IoctlSetPointerInt(master, unix.TIOCSPTLCK, 0); err != nil {
		cleanup()
		return nil, fmt.Errorf("unlock pty: %w", err)
	}
	number, err := unix.IoctlGetInt(master, unix.TIOCGPTN)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("read pty number: %w", err)
	}
	path := fmt.Sprintf("/dev/pts/%d", number)

	slave, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if err := makeRaw(slave); err != nil {
		_ = unix.Close(slave)
		cleanup()
		return nil, fmt.Errorf("configure %s: %w", path, err)
	}
	if err := unix.SetNonblock(master, true); err != nil {
		_ = unix.Close(slave)
		cleanup()
		return nil, fmt.Errorf("set master non-blocking: %w", err)
	}

	world := opt.World
	if world == nil {
		world = simulator.NewWorld(simulator.Options{})
	}
	s := &Server{
		path:      path,
		master:    master,
		slave:     slave,
		world:     world,
		responder: opt.Responder,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
	}
	go s.serve()
	return s, nil
}

// Path is the slave device path clients open, for example /dev/pts/3.
func (s *Server) Path() string { return s.path }

// Close stops the responder and releases the pty. It is safe to call twice.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		close(s.stop)
		<-s.done
		_ = unix.Close(s.master)
		_ = unix.Close(s.slave)
	})
	return nil
}

func makeRaw(fd int) error {
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return err
	}
	t.Iflag = 0
	t.Oflag = 0
	t.Lflag = 0
	t.Cflag = unix.CS8 | unix.CREAD | unix.CLOCAL
	t.Ispeed = unix.B2400
	t.Ospeed = unix.B2400
	t.Cc[unix.VMIN] = 1
	t.Cc[unix.VTIME] = 0
	return unix.IoctlSetTermios(fd, unix.TCSETS, t)
}

func (s *Server) serve() {
	defer close(s.done)
	buf := make([]byte, 512)
	pollfds := []unix.PollFd{{Fd: int32(s.master), Events: unix.POLLIN}} //nolint:gosec // a Linux file descriptor fits in int32
	var pending []byte

	for {
		select {
		case <-s.stop:
			return
		default:
		}
		n, err := unix.Poll(pollfds, 100)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if n == 0 {
			continue
		}
		if pollfds[0].Revents&unix.POLLIN == 0 {
			if pollfds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
				return
			}
			continue
		}
		// Drain everything currently queued so a command is never left
		// sitting in the pty input buffer behind an earlier reply.
		for {
			nr, err := unix.Read(s.master, buf)
			if err != nil {
				if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
					break
				}
				return
			}
			if nr <= 0 {
				break
			}
			pending = append(pending, buf[:nr]...)
			pending = s.process(pending)
			// A line without a terminator must not grow without bound.
			if len(pending) > pi30frame.MaxFrameLen*2 {
				pending = nil
			}
		}
	}
}

func (s *Server) process(pending []byte) []byte {
	for {
		idx := -1
		for i, b := range pending {
			if b == '\r' {
				idx = i
				break
			}
		}
		if idx < 0 {
			return pending
		}
		frame := pending[:idx+1]
		pending = pending[idx+1:]
		cmd, err := pi30frame.DecodeCommand(frame)
		if err != nil {
			continue // ignore malformed noise, like a real inverter would
		}
		s.respond(cmd)
	}
}

func (s *Server) respond(cmd string) {
	payload := "NAK"
	if s.responder != nil {
		if p, _ := s.responder(cmd); p != "" {
			payload = p
		}
	} else if p, ok := s.world.PI30Response(cmd); ok && p != "" {
		payload = p
	}
	s.writeAll(pi30frame.Response(payload))
}

func (s *Server) writeAll(data []byte) {
	for len(data) > 0 {
		n, err := unix.Write(s.master, data)
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
				select {
				case <-s.stop:
					return
				default:
				}
				// Wait briefly for room, then retry.
				_, _ = unix.Poll([]unix.PollFd{{Fd: int32(s.master), Events: unix.POLLOUT}}, 50) //nolint:gosec // fd fits in int32
				continue
			}
			return
		}
		if n <= 0 {
			return
		}
		data = data[n:]
	}
}
