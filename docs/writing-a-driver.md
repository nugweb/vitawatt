# Writing a driver

A driver turns one device protocol into normalized metrics. Drivers are small packages under `internal/driver/` and register themselves with a `Registry`; the supervisor handles polling, reconnect backoff, and stale or disconnected states.

## Interfaces

The core contract lives in `internal/driver/driver.go`:

```go
type Driver interface {
    Info() Info
    Capabilities() Capabilities
    Poll(ctx context.Context) (map[metric.ID]float64, error)
    Close() error
}
```

- `Info()` returns the registered driver name, source kind (`metric.Inverter` or `metric.BMS`), model if known, and support status (`verified`, `experimental`, or `community`).
- `Capabilities()` declares the metrics the driver can report and how many cell voltages it reports. A driver must never publish a metric it did not declare, and must never invent a zero for missing data.
- `Poll(ctx)` performs one read and returns values in base units: volts, amperes, watts, watt-hours, degrees Celsius, percent, seconds. Honor the context deadline and return an error instead of blocking forever.
- `Close()` releases the connection, port, or notification subscription.

Optional write support is a separate interface:

```go
type Writer interface {
    Info() Info
    WritableSettings() []Setting
    ReadSetting(ctx context.Context, key string) (string, error)
    WriteSetting(ctx context.Context, key, value string) error
}
```

`WritableSettings()` is the complete whitelist. Reject anything not in it before touching the device. Declare `SupportByModel` per setting; an unlisted model defaults to `experimental`. Writes are only offered when the driver supports the setting, the setting is `verified` for the model, and the admin switch is on.

## Metric identifiers

Use the constants and helpers in `internal/metric/metric.go`. Metrics fall into groups such as:

- Inverter grid, output, PV, battery, condition, and temperature values
- BMS pack, cell, temperature, MOSFET, balancing, and alarm values
- Normalized warning and alarm bits from `metric.Warn*` and `metric.Alarm*`

Add a new metric identifier only when a real device reports that value and other drivers could report it too. Keep derived values (energy integration, status sentences, runtime estimates) outside the driver; the history and status packages derive those from samples.

## Skeleton

```go
package example

import (
    "context"

    "github.com/nugweb/vitawatt/internal/driver"
    "github.com/nugweb/vitawatt/internal/metric"
)

type Driver struct{}

func Register(reg *driver.Registry) {
    reg.Register("example", func(cfg driver.Config) (driver.Driver, error) {
        return &Driver{}, nil
    })
}

func (d *Driver) Info() driver.Info {
    return driver.Info{
        Driver:  "example",
        Kind:    metric.Inverter,
        Support: driver.Experimental,
        Model:   "Example model",
    }
}

func (d *Driver) Capabilities() driver.Capabilities {
    return driver.Capabilities{Metrics: []metric.ID{metric.PVVoltage, metric.PVPower}}
}

func (d *Driver) Poll(ctx context.Context) (map[metric.ID]float64, error) {
    // read the device, honor ctx, return base units
    return map[metric.ID]float64{}, nil
}

func (d *Driver) Close() error { return nil }
```

Match the registration signature used by the existing packages in `internal/driver/pi30` and `internal/driver/antble`.

## Tests

Put protocol tests next to the driver with fixtures in `testdata/`. Captured frames must be redacted: remove MAC addresses, serial numbers, device names, and private paths before committing. Test normal values, malformed frames, short or split reads, timeout behavior, and reconnect through the supervisor where relevant.

Hardware tests use the `hardware` build tag and must skip or fail clearly when the device address or environment is not provided. Normal `go test ./...` runs never require hardware.

When a driver has writable settings, also test that unknown keys, out-of-range values, and write commands outside the whitelist are rejected before any byte is sent.

## Wiring a driver

1. Register the driver in `cmd/vitawatt/collector.go` for real device collection.
2. If the wizard or settings page needs scanning, probing, or test reads, add a service implementation under `internal/device` or `internal/probe` and wire it in `cmd/vitawatt/serve.go`.
3. Add the driver to the support list in `internal/mcp/tools.go` so `get_system_info` reports the same status.
4. Document the device in `docs/devices.md` and update the README device table if it is a built-in driver.
5. Add any new user-facing strings to both `internal/i18n/locales/en.json` and `id.json`, then run `go test ./internal/i18n/...`.

## Data safety rules

- Never write to a BMS. BMS write controls are out of scope for v1.
- Inverter writes stay behind the three gates and a strict whitelist.
- Never log secrets or raw device identities. Use the redaction helpers in `internal/probe/redact.go` for free-form device text.
- Simulator data uses its own origin and database; drivers declare `OriginReal` and the history writer refuses mismatched origins.
