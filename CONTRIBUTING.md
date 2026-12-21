# Contributing to VitaWatt

Thanks for helping. VitaWatt is a small Go application, so the development loop is short and everything runs locally without cloud services.

## Development setup

You need Go 1.27.5 or newer. `make` is optional; every target in the `Makefile` maps to a plain `go` command.

```bash
go test ./...
go vet ./...
golangci-lint run
```

Install `golangci-lint` v2.16.0 if you want the same lint results as CI. To build the binary:

```bash
go build -o vitawatt ./cmd/vitawatt
```

### Run the simulator

Demo mode starts a simulated inverter and BMS, uses a separate database, and needs no hardware:

```bash
VITAWATT_DEMO=true VITAWATT_DATA_DIR=./data go run ./cmd/vitawatt serve
```

The log prints a one-time setup token and the local URL. Open the URL, create the admin account, and finish the wizard in demo mode. A clear Demo banner appears on the dashboard. Stop the server with Ctrl+C when you are done.

The serial PI30 simulator (`internal/driver/simulator/pi30serial`) and the in-memory driver simulator (`internal/driver/simulator`) are used by the automated tests, including the PI30 parser and the driver supervisor reconnect tests.

### Wear the hardware test tag

Hardware tests are opt-in with the `hardware` build tag. For example, the ANT BMS test needs the address of a real device in an environment variable:

```bash
VITAWATT_HARDWARE_BLE_ADDRESS=00:00:5E:00:53:01 go test -tags hardware ./internal/driver/antble -run TestHardwareRead -v
```

Disconnect phone and desktop BMS apps first: the module accepts only one BLE connection.

## Code style

- Write idiomatic Go. Keep packages small with one clear responsibility.
- Wrap errors with context and keep user-facing messages in the translation catalog.
- Comments explain why, not what. Avoid restating the code.
- Never present a metric the driver did not report as zero. Missing data is hidden or shown as unavailable.
- All UI text goes through the i18n catalog, in both English and Indonesian. Do not use em dashes in user-facing copy.
- Styles use the design tokens in `internal/web/assets/css/tokens.css`; do not add literal colors elsewhere.
- Never log secrets, tokens, serial numbers, MAC addresses, or private host paths.
- Do not add browser test suites or a heavy frontend build step. The UI is server-rendered Go templates with small progressive scripts.

Before opening a pull request, run:

```bash
go vet ./...
golangci-lint run
go test ./...
bash scripts/check-no-private-data.sh
bash scripts/check-docs-links.sh
```

## Changing the Go module path

The repository uses the module path `github.com/nugweb/vitawatt`. If you fork it under your own GitHub account, replace the module path in one command from the repository root:

```bash
export GH_ACCOUNT=your-github-name
go mod edit -module "github.com/${GH_ACCOUNT}/vitawatt" && \
  grep -rIl 'github.com/nugweb/vitawatt' --exclude-dir=.git --exclude-dir=tmp --exclude-dir=data . | \
  xargs sed -i "s#github.com/nugweb/vitawatt#github.com/${GH_ACCOUNT}/vitawatt#g"
```

Set `GH_ACCOUNT` to your GitHub account before running the command. Also update the `ARG MODULE` default in `Dockerfile`, the image names in `compose.rpi.example.yaml` and the README badges to your account. The build does not depend on the module path at runtime.

## Adding translations

English (`en`) is the fallback language; Indonesian (`id`) is the second language. Catalogs live in `internal/i18n/locales/en.json` and `internal/i18n/locales/id.json`.

1. Add the same key to both files with a natural wording in each language. Do not translate literally.
2. Keep placeholder names identical in both files, for example `{value}` or `{count}`.
3. Use the key as a quoted literal in Go code or a template (`"home.title"` or `{{ .L.T "home.title" }}`). Do not assemble keys unless the prefix is listed in `internal/i18n/dynamic_prefixes.txt`.
4. If the key is pluralized, include the plural categories the language needs (`en`: one/other, `id`: other).
5. Run the catalog tests:

   ```bash
   go test ./internal/i18n/...
   ```

The i18n tests fail when a key is missing in either language, a key is never used, placeholders differ between languages, or a plural form is incomplete. That is what catches translation mistakes in CI.

To add a new language, copy the structure of an existing catalog file, add its locale name and plural rules in `internal/i18n`, and make sure numbers, dates, and time formats are set in its `meta` block.

## Adding a driver

A driver turns one device protocol into normalized metrics. The interface is in `internal/driver/driver.go`.

1. Create a package under `internal/driver/<name>`.
2. Implement `driver.Driver`:
   - `Info()` returns driver name, source kind (`metric.Inverter` or `metric.BMS`), model, and an honest support status (`verified`, `experimental`, or `community`).
   - `Capabilities()` lists only the metrics the device really reports. Use IDs from `internal/metric` and report cells through `Cells`.
   - `Poll(ctx)` reads the device once and returns values in base units (V, A, W, Wh, °C, %, seconds). Honor `ctx` and never block forever.
   - `Close()` releases the port, BLE connection, or other transport.
3. Register the driver in a `Register(reg *driver.Registry)` function so tests can build their own registry.
4. If the device can also write settings, implement `driver.Writer` separately. Declare the complete whitelist in `WritableSettings()` and keep writes behind per-model support; anything not listed must be rejected before touching the device. See `internal/driver/pi30/write.go` and `internal/settings/service.go`.
5. Add tests with protocol fixtures and error paths. Put real captured frames in `testdata/` with device identities, serial numbers, and addresses redacted. Tests must pass without hardware; hardware checks use the `hardware` build tag.
6. Wire the driver into `cmd/vitawatt/collector.go` for real collection and into the wizard/settings services in `cmd/vitawatt/serve.go` if it needs scanning, probing, or test reads.
7. Update the driver list in `internal/mcp/tools.go` so `get_system_info` reports the support status, and document the device in `docs/devices.md`.
8. Run the driver tests and the shared web/doc checks:

   ```bash
   go test ./internal/driver/...
   go test ./internal/mcp/... ./internal/web/... ./cmd/vitawatt/...
   ```

Keep telemetry neutral: store and publish metric IDs and base values, never localized sentences, so every reader gets text in their own language.

## Pull request flow

1. Open an issue first for larger changes or new drivers, so the approach can be discussed before a lot of code is written.
2. Create a branch from `main` with a short descriptive name.
3. Keep one logical change per commit and make every commit build and pass tests.
4. Run `go vet ./...`, `golangci-lint run`, `go test ./...`, `bash scripts/check-no-private-data.sh`, and `bash scripts/check-docs-links.sh`. If you change workflows, also run `bash scripts/check-pinned-actions.sh`; third-party actions must stay pinned to full commit SHAs.
5. Fill in the pull request template: what changed, how it was tested, i18n keys added in both languages, and confirmation that no secrets or private device data are included.
6. Attach a redacted probe report for hardware support changes using the hardware support issue template.

For security issues, do not open a public issue. Follow [SECURITY.md](SECURITY.md) instead.
