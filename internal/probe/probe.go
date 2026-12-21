// Package probe implements the read-only serial hardware probe and its
// redacted compatibility report.
package probe

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nugweb/vitawatt/internal/driver/pi30"
	"github.com/nugweb/vitawatt/internal/pi30frame"
)

// ErrPortOpen means the port could not be opened at all.
var ErrPortOpen = errors.New("probe: cannot open serial port")

// Options configures one probe run.
type Options struct {
	Port         string
	LogPath      string
	Timeout      time.Duration
	ModbusBauds  []int
	ModbusSlaves []int
}

func (o Options) fill() Options {
	if o.Timeout <= 0 {
		o.Timeout = 100 * time.Millisecond
	}
	if len(o.ModbusBauds) == 0 {
		o.ModbusBauds = []int{2400, 4800, 9600, 19200, 115200}
	}
	if len(o.ModbusSlaves) == 0 {
		o.ModbusSlaves = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	}
	return o
}

// Report is the attachable hardware compatibility report. It never holds the
// serial device path or unredacted device identity.
type Report struct {
	Protocol     string            `json:"protocol"`
	Baud         int               `json:"baud,omitempty"`
	Compatible   bool              `json:"compatible"`
	Summary      string            `json:"summary"`
	Answers      map[string]string `json:"answers,omitempty"`
	MappedFields []string          `json:"mapped_fields,omitempty"`
	Redacted     bool              `json:"redacted"`
	LogPath      string            `json:"-"`
}

type rawLogger struct {
	path string
	f    *os.File
	mu   sync.Mutex
}

func newRawLogger(path string) (*rawLogger, error) {
	if path == "" {
		path = DefaultLogPath(time.Now())
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("probe: create log directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the operator chooses the raw probe log path
	if err != nil {
		return nil, fmt.Errorf("probe: open raw log: %w", err)
	}
	return &rawLogger{path: path, f: f}, nil
}

func (l *rawLogger) write(dir string, data []byte) {
	if l == nil || l.f == nil || len(data) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = fmt.Fprintf(l.f, "%s %s\n", dir, hex.EncodeToString(data))
}

func (l *rawLogger) close() {
	if l != nil && l.f != nil {
		_ = l.f.Close()
	}
}

// DefaultLogPath chooses tmp/scratchpad/once/ in the development repository,
// or a temporary file when no repository root can be found.
func DefaultLogPath(now time.Time) string {
	root := findRepoRoot()
	name := fmt.Sprintf("%s-probe-serial.log", now.Format("060102-150405"))
	if root != "" {
		return filepath.Join(root, "tmp", "scratchpad", "once", now.Format("060102-150405")+"-probe", name)
	}
	return filepath.Join(os.TempDir(), name)
}

func findRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// Probe tries PI30 at 2400 8N1 first, then read-only Modbus RTU queries.
func Probe(ctx context.Context, opt Options) (Report, error) {
	opt = opt.fill()
	if strings.TrimSpace(opt.Port) == "" {
		return Report{Protocol: "unknown", Summary: "No serial port was given."}, fmt.Errorf("%w: empty port", ErrPortOpen)
	}
	logger, err := newRawLogger(opt.LogPath)
	if err != nil {
		return Report{}, err
	}
	defer logger.close()
	logPath := logger.path

	if rep, ok, err := probePI30(ctx, opt, logger); err != nil {
		if errors.Is(err, ErrPortOpen) {
			return Report{}, err
		}
	} else if ok {
		rep.LogPath = logPath
		return rep, nil
	}

	if rep, ok := probeModbus(ctx, opt, logger); ok {
		rep.LogPath = logPath
		return rep, nil
	}
	return Report{
		Protocol:   "unknown",
		Compatible: false,
		Summary:    "No PI30 or read-only Modbus RTU device answered within the timeout.",
		Redacted:   true,
		LogPath:    logPath,
	}, nil
}

func probePI30(ctx context.Context, opt Options, logger *rawLogger) (Report, bool, error) {
	p, err := pi30.OpenSerial(opt.Port, 2400, opt.Timeout)
	if err != nil {
		return Report{}, false, fmt.Errorf("%w: %w", ErrPortOpen, err)
	}
	setReadTimeout(p, opt.Timeout)
	ex := &exchange{port: p, log: logger, timeout: opt.Timeout}
	defer func() { _ = ex.close() }()

	first, err := ex.pi30Query(ctx, "QPI")
	if err != nil {
		return Report{}, false, nil
	}
	if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(first)), "PI30") {
		return Report{}, false, nil
	}
	answers := map[string]string{}
	for _, cmd := range pi30.ReadCommands {
		if cmd == "QPI" {
			answers[cmd] = RedactValue(cmd, first)
			continue
		}
		payload, qerr := ex.pi30Query(ctx, cmd)
		if qerr != nil {
			answers[cmd] = "[no response]"
			continue
		}
		answers[cmd] = RedactValue(cmd, payload)
	}
	mapped := mapFieldsFromAnswers(answers, first, opt.timeoutForParse())
	summary := fmt.Sprintf("PI30 answered at 2400 baud; %d fields mapped.", len(mapped))
	if len(mapped) == 0 {
		summary = "PI30 answered QPI at 2400 baud, but no telemetry query could be parsed."
	}
	return Report{
		Protocol:     "PI30",
		Baud:         2400,
		Compatible:   true,
		Summary:      Redact(summary),
		Answers:      answers,
		MappedFields: mapped,
		Redacted:     true,
	}, true, nil
}

func (o Options) timeoutForParse() time.Duration { return o.Timeout }

func setReadTimeout(p pi30.Port, timeout time.Duration) {
	if timeout > 0 && timeout < 100*time.Millisecond {
		_ = p.SetReadTimeout(timeout)
	}
}

func mapFieldsFromAnswers(answers map[string]string, rawQPI string, _ time.Duration) []string {
	// mapFields is given the already-redacted answers; QPIGS/QMOD/QPIWS/QPIRI
	// are not redacted because they hold only numbers and flags.
	seen := map[string]bool{}
	var fields []string
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			fields = append(fields, id)
		}
	}
	if s := rawAnswer(answers, "QPIGS"); s != "" {
		if _, err := pi30.ParseQPIGS(s); err == nil {
			for _, id := range pi30.MappedFields() {
				switch id {
				case "inverter.mode", "inverter.warnings", "inverter.fault_code":
					continue
				}
				add(id)
			}
		}
	}
	if s := rawAnswer(answers, "QMOD"); s != "" {
		if _, err := pi30.ParseQMOD(s); err == nil {
			add("inverter.mode")
		}
	}
	if s := rawAnswer(answers, "QPIWS"); s != "" {
		if _, err := pi30.ParseQPIWS(s); err == nil {
			add("inverter.warnings")
			add("inverter.fault_code")
		}
	}
	if s := rawAnswer(answers, "QPIRI"); s != "" {
		if _, err := pi30.ParseQPIRI(s); err == nil {
			for _, name := range []string{
				"ac_input_voltage", "ac_output_voltage", "ac_output_power",
				"battery_nominal_voltage", "battery_bulk_voltage",
				"battery_float_voltage", "max_ac_charge_current",
				"max_charge_current", "output_source_priority",
				"charge_source_priority",
			} {
				add("settings." + name)
			}
		}
	}
	_ = rawQPI
	return fields
}

func rawAnswer(answers map[string]string, key string) string {
	v := answers[key]
	if v == "" || strings.HasPrefix(v, "[") {
		return ""
	}
	return v
}

type exchange struct {
	port    pi30.Port
	log     *rawLogger
	timeout time.Duration
}

func (e *exchange) close() error {
	if e.port == nil {
		return nil
	}
	return e.port.Close()
}

func (e *exchange) pi30Query(ctx context.Context, cmd string) (string, error) {
	frame, err := pi30.EncodeCommand(cmd)
	if err != nil {
		return "", err
	}
	if err := e.port.ResetInputBuffer(); err != nil {
		return "", err
	}
	return e.roundTripText(ctx, frame, e.timeout)
}

func (e *exchange) roundTripText(ctx context.Context, frame []byte, timeout time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	e.log.write("TX", frame)
	if err := writeFull(e.port, frame); err != nil {
		return "", err
	}
	wire, err := readUntilCR(ctx, e.port, timeout, e.log)
	if err != nil {
		return "", err
	}
	payload, err := pi30frame.DecodeResponse(wire)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(payload) == "NAK" {
		return "", pi30.ErrNAK
	}
	return payload, nil
}

func writeFull(p interface{ Write([]byte) (int, error) }, data []byte) error {
	for len(data) > 0 {
		n, err := p.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("probe: zero-byte serial write")
		}
		data = data[n:]
	}
	return nil
}

func readUntilCR(ctx context.Context, p interface{ Read([]byte) (int, error) }, timeout time.Duration, log *rawLogger) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 0, 128)
	one := make([]byte, 1)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("probe: response timeout")
		}
		n, err := p.Read(one)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		buf = append(buf, one[0])
		log.write("RX", one[:1])
		if one[0] == '\r' {
			return buf, nil
		}
		if len(buf) > 2048 {
			return nil, errors.New("probe: frame too long")
		}
	}
}
