# MCP reference

VitaWatt exposes a read-only Model Context Protocol server over Streamable HTTP at `/mcp`. AI assistants can read current status, history, events, battery cells, and device settings. No MCP tool writes data or changes settings.

## Endpoint and authentication

- URL: `http://localhost:31101/mcp` (the path is always `/mcp`; use your own host when behind a proxy)
- Methods: Streamable HTTP (`POST`, `GET`, `DELETE`) handled by the official Go MCP SDK
- Authentication: `Authorization: Bearer <token>`
- No web session cookie or CSRF token is used for `/mcp`

Tokens are created by an admin in **Settings** under the MCP section. A token:

- has a name, an optional expiration date, and can be revoked
- is shown once at creation; only its SHA-256 hash is stored
- is recorded in the usage log on each tool call (time, token, tool)
- has its own rate limit: 60 requests per minute by default, returning HTTP 429 with `Retry-After` when exceeded

MCP is off by default. Creating the first token turns it on. Admin can turn it off with the MCP switch; while off, `/mcp` answers 404 even for a valid token. A revoked or expired token answers 401.

Example client header:

```http
Authorization: Bearer vw_...
```

## Tools

All tools return structured, language-neutral values in base units plus an optional localized summary when `lang` is `en` or `id`.

| Tool | Arguments | What it returns |
| --- | --- | --- |
| `get_current_status` | `lang` optional | Current status code and level, localized summary sentence, latest values, stale or disconnected flags, demo flag, and battery state of charge when available |
| `get_history` | `metric` required; `from`, `to`, `resolution`, `lang` optional | One metric over a time range. `from` and `to` accept RFC3339 or `YYYY-MM-DD`; defaults are the last 24 hours. `resolution` is `auto`, `detail`, `hourly`, or `daily` |
| `get_daily_summary` | `from`, `to`, `lang` optional | Stored daily summary rows for one day or an inclusive date range (`YYYY-MM-DD`), up to 366 days |
| `get_events` | `from`, `to`, `level`, `limit`, `lang` optional | Recorded events, optionally filtered by `info`, `warning`, or `danger`. `limit` defaults to 50 and is capped at 500 |
| `get_battery_cells` | `lang` optional | Per-cell voltages, cell spread, pack temperature, health, MOSFET state, balancing, and alarms |
| `get_device_settings` | `lang` optional | Configured device records and non-secret connection parameters |
| `get_system_info` | `lang` optional | VitaWatt version, configured devices, driver support statuses, demo mode, and time of the last data |

Metric IDs follow the names in `internal/metric`, for example `pv.power`, `bms.soc`, or `inverter.output.power`. History queries keep the same range and resolution limits as the web history page (maximum 5000 result points and three years range).

## Error responses

| Status | Meaning |
| --- | --- |
| 404 | MCP is turned off |
| 401 | Missing, invalid, expired, or revoked bearer token |
| 429 | Per-token rate limit exceeded; wait for `Retry-After` seconds and retry |

The endpoint runs behind the same security headers, body limit, and trusted proxy handling as the web application.
