[English](README.md) | [Bahasa Indonesia](README.id.md)

# VitaWatt

**Your home solar, explained.**

[![CI](https://github.com/nugweb/vitawatt/actions/workflows/ci.yml/badge.svg)](https://github.com/nugweb/vitawatt/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nugweb/vitawatt)](https://github.com/nugweb/vitawatt/releases)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

VitaWatt is a self-hosted solar monitor for your home. It runs on a small computer or Raspberry Pi with Docker, reads your inverter and battery locally, and explains the system in plain language in English or Indonesian. There is no cloud account and no telemetry.

## Screenshots

Home screen in demo mode (simulated devices, no hardware needed).

| Light | Dark |
| --- | --- |
| ![Home screen, light theme](docs/images/home-light.png) | ![Home screen, dark theme](docs/images/home-dark.png) |

Phone width (360 px): [light](docs/images/home-light-360.png) and [dark](docs/images/home-dark-360.png).

## What is this?

VitaWatt turns the numbers from your solar inverter and battery into a short, clear status. It shows whether the house is running on solar, battery, or grid power, and how long the battery is likely to last. It keeps a history, logs important events, and can send alerts to Telegram. You can read it from a phone in the same house or behind your own HTTPS reverse proxy.

## Features

- One Go binary with the web dashboard, collector, history, Telegram bot, and MCP server
- Plain-language status sentence, energy flow diagram, and metric cards in English and Indonesian
- History charts for solar production, home use, battery state of charge, and grid outages
- Event log with hysteresis, daily summaries, and CSV export
- Telegram notifications for events and for battery changes between idle, charging and in use, each with a short what-to-do line, plus a daily summary and read-only commands
- Read-only MCP endpoint for AI assistants with bearer tokens
- Local device drivers for ANT BMS over Bluetooth and PI30-compatible inverters over serial
- Demo mode with simulated inverter and BMS, no hardware required
- Hardened multi-arch Docker image: non-root, read-only root filesystem, no Linux capabilities

## Supported devices

| Device | Driver | Status | Notes |
| --- | --- | --- | --- |
| Simulated inverter and BMS | `simulator`, `simulator-bms` | verified | Used for demo mode and automated tests; no hardware needed |
| PI30-compatible inverter over serial | `pi30` | experimental | Reference device is a Zamdon ZDTID 1.2 kW 24 V. Parser and probe are tested with a serial simulator; hardware verification is still pending |
| ANT BMS over Bluetooth Low Energy | `ant-ble` | experimental | Protocol decoder follows the community `ant_bms_ble` implementation and was tested against captured frames and a hardware read test; broader verification is still pending |

Status meanings: `verified` means maintainers tested the driver on a real device; `experimental` means the protocol is implemented but not yet fully verified; `community` means users reported it working. See [docs/devices.md](docs/devices.md) for details and probe instructions.

## System requirements

| You want | You need |
| --- | --- |
| Demo mode (simulator) | Any computer that runs Docker Engine or Docker Desktop with Compose v2. No hardware, no Bluetooth, no AppArmor profile. |
| Real battery over Bluetooth (ANT BMS) | A **Linux host running Docker Engine natively**, BlueZ with its `bluetooth` service running, and a Bluetooth adapter with Low Energy support within radio range of the battery. On Ubuntu and Debian, which use AppArmor, also the bundled AppArmor profile (see below). |
| Real inverter over serial (PI30) | A USB-to-serial (RS232) adapter plugged into the host, and the device passed through in `compose.yaml` (opt-in). |
| Telegram | A bot token from BotFather and outbound internet access to Telegram. The bot uses long polling, so no public address or open inbound port is needed. |
| Access from outside the house | Your own reverse proxy with HTTPS. See [Security](#security). |

Details that decide whether Bluetooth works:

- **Run it next to the battery.** Bluetooth Low Energy only reaches a few metres. VitaWatt reads the battery locally, so it cannot run on a remote VPS or other cloud server; use a small computer or Raspberry Pi (64-bit Raspberry Pi OS) in the house. The published image is multi-arch for `linux/amd64` and `linux/arm64`.
- **Docker Desktop is not enough for Bluetooth.** The container talks to BlueZ through the host's `/run/dbus/system_bus_socket`, which only exists on a Linux host running Docker Engine. Docker Desktop on macOS and Windows runs containers in a VM without that socket. Demo mode works there.
- **AppArmor.** Docker's default `docker-default` profile blocks system D-Bus, so BLE scanning fails. Load the bundled `deploy/apparmor/vitawatt-docker` profile and opt in with `apparmor=vitawatt-docker` in `compose.yaml`. Distributions that do not use AppArmor (for example those with SELinux) have not been tested.
- **Permissions.** The container user (UID/GID 65532 by default) needs permission to use the D-Bus socket. Set `VITAWATT_UID` and `VITAWATT_GID` to your own user or an account in the `bluetooth` group, and keep `./data` owned by the same IDs.
- **One connection at a time.** An ANT BMS accepts a single Bluetooth connection. Close the phone or desktop BMS app before VitaWatt connects.
- **Start at boot.** The example stack uses `restart: unless-stopped`. With the AppArmor profile, also install it under `/etc/apparmor.d/` (see Troubleshooting), otherwise the container refuses to start after a reboot.

## Quick start

You need a computer with Docker and Docker Compose v2. For real devices, check the [system requirements](#system-requirements) first.

Clone the repository and start the example stack:

```bash
git clone https://github.com/nugweb/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose up -d
```

The container runs as UID/GID 65532 by default (override with `VITAWATT_UID` and `VITAWATT_GID` in `.env`), so the data directory must be writable by that user. For Bluetooth, the container user needs permission to use the host D-Bus socket; on many distributions set `VITAWATT_UID` and `VITAWATT_GID` to your desktop user's UID/GID or an account in the `bluetooth` group, and keep `./data` owned by the same IDs. Wait for the container to become healthy, then read the setup token from the log:

```bash
docker compose logs vitawatt
```

Open `http://localhost:31101` in a browser. Use the one-time setup token printed in the log to create the admin account, then follow the wizard to choose your language and time zone, add devices (or skip them), set battery values and warning thresholds, and optionally connect Telegram.

To try demo mode without any hardware, start the same stack with the simulator:

```bash
VITAWATT_DEMO=true docker compose up -d
```

Demo mode uses a separate database (`vitawatt-sim.db`) and shows a clear Demo banner. Open the same URL, create the admin account with the setup token from the log, and the home screen fills with simulated data.

To stop the stack:

```bash
docker compose down
```

More installation options are in [docs/install.md](docs/install.md).

## Basic terms

| Term | What it means |
| --- | --- |
| Volt (V) | Electrical "pressure", like water pressure in a pipe. Battery voltage rises when full and falls when empty. |
| Ampere (A) | How fast electricity flows, like litres of water per second. |
| Watt (W) | Power right now: how fast energy is used or produced. W = V × A. |
| Wh / kWh | Amount of energy over time, like litres collected in a bucket. 1 kWh = 1,000 Wh, the unit on your electricity bill. |
| SOC | State of charge: how full the battery is in percent, like the battery indicator on a phone. |

The full glossary is on the **Learn** page in the app.

## Configuration

VitaWatt is configured with environment variables in `.env`. The most important ones:

| Variable | Default | Purpose |
| --- | --- | --- |
| `VITAWATT_LISTEN` | `127.0.0.1:8080` | Address the web server listens on inside the container |
| `VITAWATT_DATA_DIR` | `./data` | Directory for the database and backups |
| `VITAWATT_TZ` | system zone | IANA time zone, for example `Asia/Jakarta` |
| `VITAWATT_DEMO` | `false` | Run the simulator with a separate demo database |
| `VITAWATT_TRUSTED_PROXIES` | empty | IPs or CIDRs of reverse proxies whose forwarded headers are trusted |
| `VITAWATT_TELEGRAM_TOKEN` | empty | Telegram bot token; Telegram is off when empty |
| `VITAWATT_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error` |
| `VITAWATT_LOG_FORMAT` | `text` | `text` or `json` |
| `VITAWATT_DEV` | `false` | Development mode; enables the styleguide page, leave off in production |

Every variable also accepts a `*_FILE` variant for Docker secrets. See [docs/configuration.md](docs/configuration.md) for the full reference, defaults, and secret handling. CSV export details, including column formats and the oldest-first row order, are in [docs/export.md](docs/export.md).

## Telegram

1. Create a bot with BotFather and put its token in `VITAWATT_TELEGRAM_TOKEN` (or `VITAWATT_TELEGRAM_TOKEN_FILE`), then restart the container.
2. Sign in as admin, open **Settings**, and create a pairing code in the Telegram section.
3. Send the code to your bot in a Telegram chat.

The bot only answers paired chats. It sends notifications for grid outages and returns, low and critical battery, inverter and BMS faults, high temperature, cell imbalance, a device's data stopping and coming back, and the battery changing between idle, charging and in use. Battery changes are one short message each, without power figures, and the first state after a restart is not announced. Every notification ends with a line saying what to do (or that nothing is needed) and the command to check next. A daily summary arrives at a configurable hour. Commands include `/status`, `/summary`, `/battery`, `/solar`, `/grid`, `/events`, `/lang`, and `/help`. Telegram never changes device settings. Full details are in [docs/telegram.md](docs/telegram.md).

## AI (MCP)

VitaWatt exposes a read-only Model Context Protocol endpoint at `/mcp` using Streamable HTTP.

1. Sign in as admin, open **Settings**, and create an API token in the MCP section. The token is shown once; copy it then.
2. Point your MCP client at `http://localhost:31101/mcp` with `Authorization: Bearer <token>`.

Creating the first token turns the endpoint on. Admin can switch MCP off at any time. Available tools are `get_current_status`, `get_history`, `get_daily_summary`, `get_events`, `get_battery_cells`, `get_device_settings`, and `get_system_info`. See [docs/mcp.md](docs/mcp.md) for arguments, limits, and rate limiting.

## Security

VitaWatt stores passwords with Argon2id, uses server-side sessions with CSRF protection and strict security headers, and checks authorization on the server for every route. Sessions end after 30 minutes idle or 12 hours; ticking "Stay signed in" on the login page keeps a session for up to 30 idle days and 90 days in total. Changing inverter settings always asks for your password again, however long you have been signed in. Secrets live in environment variables or Docker secrets and are never shown in the UI. The container runs as a non-root user with a read-only root filesystem and no Linux capabilities.

Do not expose VitaWatt directly to the internet without HTTPS. The default port binds to `127.0.0.1`; put a reverse proxy with a valid TLS certificate in front of it and configure `VITAWATT_TRUSTED_PROXIES` only for that proxy. See [docs/install.md](docs/install.md#reverse-proxy) and [SECURITY.md](SECURITY.md) for vulnerability reporting.

## Backup and upgrade

The database is a single SQLite file in the data directory. Create a consistent snapshot from **Settings** or with the binary:

```bash
docker compose exec vitawatt /vitawatt backup
```

Backups are written to `data/backups/` and old ones are rotated. To restore, stop the container, copy the chosen backup over `data/vitawatt.db` (or `data/vitawatt-sim.db` for demo mode), then start the container again.

To upgrade the local example stack:

```bash
git pull
docker compose build
docker compose up -d
```

Schema migrations run automatically at startup after a backup is written. If you deploy the published image instead, pull the new tag and run `docker compose up -d`.

## Troubleshooting

- **Bluetooth keeps disconnecting.** The `btusb` kernel module can suspend the adapter. Disable autosuspend by adding `options btusb enable_autosuspend=0` to a file under `/etc/modprobe.d/` (for example `btusb.conf`), then reboot. Keep the host within range and avoid USB hubs with weak power.
- **Bluetooth is not found in Docker.** The BLE scanner fails with `An AppArmor policy prevents this sender from sending this message to this recipient` and mentions `member="Hello" destination="org.freedesktop.DBus"`, or the wizard reports that the scanner is unavailable. The container runs under Docker's `docker-default` AppArmor profile, which blocks system D-Bus even when the socket is mounted. Load the bundled profile before starting the container:

  ```bash
  sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
  ```

  Then set `security_opt: ["no-new-privileges:true", "apparmor=vitawatt-docker"]` for the service in `compose.yaml` (see the opt-in comment there). The container fails to start if the profile is not loaded. To load it automatically at boot, copy `deploy/apparmor/vitawatt-docker` to `/etc/apparmor.d/vitawatt-docker` and reload with `sudo apparmor_parser -r -W /etc/apparmor.d/vitawatt-docker`; the AppArmor service loads profiles from that directory on boot. Alternatively use a systemd oneshot unit that runs the repository copy with `apparmor_parser -r -W`. The default example stack runs without BLE and does not need this profile. Note that an ANT BMS accepts only one active BLE connection per device, so disconnect phone or desktop apps before pairing.
- **Bluetooth device is connected but no data arrives.** The driver reaches the BMS over BlueZ but no status frames reach it (`no status frame within 4s`), so the home page stays connected without readings. Check the kernel log for AppArmor D-Bus signal denials:

  ```bash
  journalctl -k | grep -i 'apparmor.*DENIED'
  ```

  Reading the kernel log requires membership in the `adm` group (or `sudo`). Denials such as `operation="dbus_signal" ... member="PropertiesChanged" ... label="vitawatt-docker"` mean an older profile is loaded: AppArmor matches signal senders by their unique bus name (`:1.5`) rather than the well-known name `org.bluez`. Reload the bundled profile and restart the container if it was already running:

  ```bash
  sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
  ```
- **Serial port is missing.** Check `ls -l /dev/serial/by-id/` and `ls /dev/ttyUSB*` on the host, and `dmesg | tail` after plugging the adapter in. Serial access is opt-in: plug in the adapter, then uncomment `devices: ["/dev/ttyUSB0:/dev/ttyUSB0"]` in `compose.yaml` (use the actual path). The container fails to start if the listed device is absent, so enable it only after the adapter is connected.
- **Device permission errors.** Check `ls -l` on the serial device and on `/run/dbus/system_bus_socket`. Grant access with a udev rule or the host permissions your system uses. The container runs as UID/GID 65532 by default (set `VITAWATT_UID` and `VITAWATT_GID` in `.env` to match a host user or group such as `bluetooth` or a serial group) and cannot use root-only device nodes.
- **Inverter does not answer.** Confirm the cable is in the DB9 port labelled WIFI/GPRS (or RS485 where applicable), use 2400 8N1 for PI30, and run the read-only probe:

  ```bash
  docker compose exec vitawatt /vitawatt probe serial --port /dev/ttyUSB0
  ```

  Attach the redacted report to a hardware support issue. The probe never sends write commands.
- **The container does not start after a reboot.** `docker compose up -d` fails with an AppArmor error such as `apparmor failed to apply profile` and `no such file or directory`. The profile `vitawatt-docker` is only loaded in memory and was lost at reboot. Copy it to `/etc/apparmor.d/vitawatt-docker`, run `sudo apparmor_parser -r -W /etc/apparmor.d/vitawatt-docker`, and check that the AppArmor service is enabled (`systemctl is-enabled apparmor`) and that `sudo aa-status | grep vitawatt-docker` lists the profile. Then start the container again.
- **Bluetooth fails for a minute or two after a restart.** Right after a restart or rebuild the log shows `cannot open device` with `le-connection-abort-by-local`, `br-connection-canceled`, or `device is already connected to another client`. The BMS may still hold the previous connection. VitaWatt retries with growing delays and normally recovers by itself within about two minutes (`device recovered` in the log). If it never recovers, close the BMS app on your phone. When the outage is longer than the device timeout (120 seconds by default), Telegram sends a "data stopped" message followed by a "data is back" message.
- **The battery shows "charging 2 W" while nothing is connected.** The BMS reports current in 0.1 A steps and its sensor can flicker between 0 and 0.1 A at rest. The dashboard, status sentence and Telegram treat the battery as charging or discharging only above 3 W; stored history keeps the raw readings. See [docs/devices.md](docs/devices.md).
- **Telegram sends nothing.** Check that `telegram_configured=true` appears in the startup log, that the chat is paired, and that the category is enabled for that chat in **Settings**. A battery state change is announced only after it holds for the stabilization time (30 seconds by default), and not for the first state after a restart. The bot cannot tell where charging comes from unless the inverter is connected, so "started charging" names solar or grid only with inverter data.
- **BLE device is in use.** ANT BMS modules accept only one BLE connection at a time. Disconnect the phone or desktop app, then let VitaWatt reconnect.

## Contributing and license

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) for the native development setup, simulator, code style, translations, adding a driver, and the pull request flow. By participating you agree to the [Code of Conduct](CODE_OF_CONDUCT.md). Release notes live in [CHANGELOG.md](CHANGELOG.md).

VitaWatt is licensed under the Apache License 2.0. See [LICENSE](LICENSE).
