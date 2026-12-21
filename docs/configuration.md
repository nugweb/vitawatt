# Configuration reference

VitaWatt reads its runtime configuration from environment variables. The table in `internal/config/config.go` is the single source of truth; a test checks that this document and `.env.example` mention every variable.

Every variable accepts a `*_FILE` variant. Set either `NAME` or `NAME_FILE`, never both. The `*_FILE` variant names a file whose contents are trimmed and used as the value, which works with Docker secrets.

## Environment variables

| Variable | Default | Secret | Description |
| --- | --- | --- | --- |
| `VITAWATT_LISTEN` | `127.0.0.1:8080` | no | Address the web server listens on, as `host:port`. The Docker image sets `0.0.0.0:8080` inside the container. |
| `VITAWATT_DATA_DIR` | `./data` | no | Directory for the database and backups. Must not be empty. |
| `VITAWATT_LOG_LEVEL` | `info` | no | Log level: `debug`, `info`, `warn`, or `error`. |
| `VITAWATT_LOG_FORMAT` | `text` | no | Log format: `text` or `json`. |
| `VITAWATT_TZ` | empty (system zone) | no | IANA time zone for the instance, for example `Asia/Jakarta`. Empty uses the system zone. |
| `VITAWATT_TRUSTED_PROXIES` | empty | no | Comma-separated IPs or CIDRs of reverse proxies whose `X-Forwarded-*` headers are trusted. Leave empty unless a trusted proxy is in front of VitaWatt. |
| `VITAWATT_DEMO` | `false` | no | Run with simulated devices and a separate demo database (`vitawatt-sim.db`). |
| `VITAWATT_DEV` | `false` | no | Development mode: enables the `/_styleguide` page. Leave off in production. |
| `VITAWATT_TELEGRAM_TOKEN` | empty | yes | Telegram bot token. Telegram support is off when empty. |

For each variable the matching secret-file form is:

- `VITAWATT_LISTEN_FILE`
- `VITAWATT_DATA_DIR_FILE`
- `VITAWATT_LOG_LEVEL_FILE`
- `VITAWATT_LOG_FORMAT_FILE`
- `VITAWATT_TZ_FILE`
- `VITAWATT_TRUSTED_PROXIES_FILE`
- `VITAWATT_DEMO_FILE`
- `VITAWATT_DEV_FILE`
- `VITAWATT_TELEGRAM_TOKEN_FILE`

Example using a Docker secret for the Telegram token:

```yaml
services:
  vitawatt:
    environment:
      VITAWATT_TELEGRAM_TOKEN_FILE: /run/secrets/telegram_token
    secrets:
      - telegram_token

secrets:
  telegram_token:
    file: ./secrets/telegram_token
```

Secrets are never logged and never returned to the browser. If both `NAME` and `NAME_FILE` are set, startup fails with a clear error instead of guessing.

### Compose-only variables

The example Compose files also use variables that are substituted by Docker Compose, not read by VitaWatt itself:

| Variable | Default | Purpose |
| --- | --- | --- |
| `VITAWATT_PORT` | `31101` | Host port published on `127.0.0.1` |
| `VITAWATT_UID` | `65532` | UID the container runs as; BLE access through D-Bus depends on this user's host permissions |
| `VITAWATT_GID` | `65532` | GID the container runs as; the data directory must be owned by the same IDs |
| `VITAWATT_VERSION` | `dev` | Build argument recorded in the binary version |
| `VITAWATT_COMMIT` | `unknown` | Build argument recorded in the binary version |

## Runtime settings

These settings live in the SQLite `settings` table and are changed from the admin UI, not with environment variables.

| Area | Settings | Where to change |
| --- | --- | --- |
| Instance | `default_language`, `demo_mode`, `retention_days` (default 30), `backup_keep` (default 7) | Settings page |
| Event thresholds | `events.soc_low` (20), `events.soc_recover` (25), `events.cell_delta_mv` (100), `events.stabilize_seconds` (30), `events.inverter_temp_c` (65), `events.bms_temp_c` (55), `events.battery_critical_v` (23.6), `events.battery_full_soc` (98), `events.disconnected_seconds` (120) | Settings page or wizard |
| Battery profile | `battery.chemistry`, `battery.nominal_voltage`, `battery.capacity_ah` | Settings page or wizard |
| Telegram | paired chats, per-chat language and notification categories, `telegram_daily_hour` (default 20) | Settings page |
| MCP | `mcp_enabled`, API tokens and usage records | Settings page |
| Inverter changes | `inverter_changes_enabled` (default off) | Settings page |

Thresholds are re-read on every evaluation, so changes apply without a restart. Most other settings expect a restart of the collector or server where noted in the UI.

## Data directories

- `data/vitawatt.db`: real device history
- `data/vitawatt-sim.db`: demo mode history
- `data/backups/`: automatic migration backups and manual or scheduled snapshots

Demo data never mixes with real data: the history writer refuses readings whose origin does not match the database path.
