# Telegram guide

VitaWatt can send event notifications and a daily summary to Telegram, and answer a small set of read-only commands. Telegram cannot change any device or instance setting.

## Setup

1. Create a bot with BotFather and copy its token.
2. Put the token in `VITAWATT_TELEGRAM_TOKEN` or point `VITAWATT_TELEGRAM_TOKEN_FILE` at a secret file. Restart VitaWatt. Without a token the Telegram section shows as disabled and the bot does not start.
3. Sign in as admin and open **Settings**. In the Telegram section, create a pairing code. The code is shown once, is valid for 10 minutes by default, and works once.
4. Send the code to your bot in a Telegram chat. The chat is paired and receives a confirmation in the instance default language.

Only paired chat IDs are answered. Messages from unknown chats are ignored without a reply.

## Commands

| Command | Alias | Answer |
| --- | --- | --- |
| `/status` | | Current condition in one message |
| `/summary [date]` | `/ringkasan` | Daily summary for one day |
| `/battery` | `/baterai` | Battery details |
| `/solar` | `/panel` | Current panel production, today, and the last 7 days |
| `/grid` | `/pln` | Grid state and outage history for the last 7 days |
| `/events` | `/kejadian` | The 10 most recent events |
| `/lang en\|id` | | Change the language for this chat |
| `/help` | `/bantuan` | Command list and a short glossary |

Replies use the chat's own language, independent of the web session language. Status sentences and event text come from the same engines as the web dashboard.

## Notifications

Notifications are sent for new events in these categories:

- Grid: outage and restoration
- Battery: low and critical state of charge, full battery
- Battery changes: the battery settles into idle, charging or in use. One short message per change, with no power figure; the values stay on the dashboard and in `/battery`. A change must hold for the stabilization window (30 seconds by default) and the first state after a restart is not announced. When the inverter is connected, the "started charging" message names the source (solar panels or grid), using the same rule as the dashboard status sentence; with a BMS alone the message stays neutral
- Connection: a device's data stopped arriving (after 120 seconds by default) and when it is back
- Inverter: fault and warnings
- BMS: protection alarms
- Temperature: high inverter or battery temperature
- Imbalance: cell voltage spread

Every notification ends with a line that says what to do, or that nothing is needed, and names the command to check next (`/battery` or `/status`). Telegram makes that command tappable.

Each paired chat can enable or disable categories from **Settings**. Missing preferences default to enabled. The bot does not send duplicate messages when a condition flickers; the event engine applies hysteresis and a stabilization window first.

The daily summary is sent once per day at the configured local hour (default 20:00, setting `telegram_daily_hour`). The last sent date is stored per chat so a restart does not send a duplicate. The summary uses the chat language and covers production, consumption, grid outages, events, and current battery state.

## Security and limits

- The bot token is read only from environment variables or `*_FILE` secret files, never stored in the database and never rendered in the UI.
- Outbound requests handle Telegram's 429 responses and respect a minimum interval between messages.
- Error messages redact the bot token.
- Telegram is long polling only; no public webhook endpoint is needed, so it works on a LAN-only instance.
