# Supported devices

VitaWatt talks to devices through drivers. A driver declares the metrics it can report, so the dashboard hides cards for values a device does not measure instead of showing a fake zero.

## Support status

| Status | Meaning |
| --- | --- |
| `verified` | Tested on a real device by the maintainers |
| `experimental` | Protocol implemented and covered by tests, but not yet fully verified on hardware |
| `community` | Reported working by users; see the linked issue or contribution notes when available |

## Driver matrix

| Device | Driver | Kind | Status | Notes |
| --- | --- | --- | --- | --- |
| Simulated inverter | `simulator` | inverter | verified | Demo mode and automated tests; realistic daily solar and load profile |
| Simulated BMS | `simulator-bms` | BMS | verified | Paired with the simulated inverter in the same simulated world |
| PI30-compatible inverter over serial | `pi30` | inverter | experimental | Reference device: Zamdon ZDTID 1.2 kW 24 V. Serial protocol 2400 8N1, read queries QPI, QID, QVFV, QPIGS, QMOD, QPIWS, QPIRI |
| ANT BMS over Bluetooth Low Energy | `ant-ble` | BMS | experimental | BlueZ D-Bus, service `0xFFE0`, characteristic `0xFFE1`; decoder follows the community `ant_bms_ble` implementation and was tested with frames captured from a reference device |

The `pi30` driver stays `experimental` until it is verified on the reference inverter with a real USB-RS232 cable. Its write controls are additionally disabled by default and require per-model verification.

The `ant-ble` protocol decoder is covered by captured frames and a hardware read test, but its status remains `experimental` until broader verification is complete. Only read commands are whitelisted; the driver has no path to write to the BMS.

The Modbus probe covers read-only Modbus RTU (functions 03 and 04) for discovering devices. It is a probe tool, not a registered driver.

## Probe a serial inverter

The probe helps identify an unknown inverter without writing anything. It tries PI30 at 2400 8N1 first, then read-only Modbus RTU queries across common baud rates and slave addresses.

```bash
vitawatt probe serial --port /dev/ttyUSB0
```

Options:

- `--port <path>`: serial device to probe (required)
- `--log <file>`: write raw TX/RX bytes to this file; default is under `tmp/scratchpad/once/` in a development checkout, or a temporary file
- `--json`: print the compatibility report as JSON instead of Markdown
- `--timeout 100ms`: per-query timeout

Inside the container:

```bash
docker compose exec vitawatt /vitawatt probe serial --port /dev/ttyUSB0
```

The report is safe to attach to a GitHub issue: device paths, MAC addresses, serial numbers, and QID values are redacted. The raw byte log is not included in the report and stays local. Write commands (PI30 `POP`/`PCP` and Modbus functions 06/16) are rejected before any byte is sent.

## PI30 inverter notes

- Cable: DB9 port labelled WIFI/GPRS (or RS485 where the model uses it)
- Serial settings: 2400 baud, 8 data bits, no parity, 1 stop bit
- Writable settings are limited to two entries and only after all gates are open: driver support, per-model `verified` status, and the admin switch `inverter_changes_enabled` (default off). All models are `experimental` today, so writes remain disabled.

## ANT BMS notes

- Bluetooth adapter access goes through the host BlueZ D-Bus socket; the container never runs privileged.
- The BMS accepts one BLE connection at a time. Disconnect phone or desktop apps before VitaWatt connects.
- If another client holds the connection, the dashboard shows a specific "device in use" message with a hint to disconnect it, and the supervisor retries with backoff.
- The BMS reports pack current in 0.1 A steps, and its sensor can flicker between 0 and one step (about 2 W) while the battery is at rest. The dashboard, status sentence and Telegram treat a battery as charging or discharging only above 3 W (0.1 A). Stored samples, charts and energy totals keep the raw readings.

## Reporting a new device

Open a hardware support issue with the redacted probe report for serial inverters, or the device model and firmware details for BLE devices. See the issue templates under `.github/ISSUE_TEMPLATE/`. Do not include MAC addresses, serial numbers, hostnames, or private paths; clean them before posting.
