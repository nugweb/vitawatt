# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Single Go binary with web dashboard, data collector, SQLite history, Telegram bot, and MCP server
- English and Indonesian UI with locale-aware numbers, dates, and times
- Plain-language status sentence, energy flow diagram, metric cards, and live updates over SSE
- History charts for solar production, home consumption, battery state of charge, and grid outages
- Battery page with per-cell voltages, temperature, health, MOSFET state, and balancing
- Event log with hysteresis and configurable thresholds
- CSV export for detail samples and hourly or daily summaries
- Admin and viewer accounts, Argon2id passwords, server-side sessions, TOTP two-factor authentication, login rate limiting, and audit log
- CSRF protection, strict content security policy, security headers, and explicit trusted proxy configuration
- Device wizard for language, devices, battery profile, thresholds, and optional Telegram
- ANT BMS driver over Bluetooth Low Energy through BlueZ D-Bus (`ant-ble`)
- Voltronic-compatible PI30 serial driver (`pi30`) and read-only serial probe with redacted compatibility report
- Inverter setting control for a small whitelist, behind driver, verification, and admin gates with re-authentication and audit
- Telegram pairing, event notifications, daily summary, and bilingual read-only commands
- Telegram notifications when the battery changes between idle, charging and in use (with the charging source when inverter data allows), and when a device's data stops and returns
- A what-to-do line and a check command at the end of every Telegram notification
- "Stay signed in" option on the login page (30 idle days, 90 days in total); inverter setting changes still ask for the password
- Read-only MCP endpoint with bearer tokens, per-token rate limiting, and seven read tools
- Demo mode with simulated inverter and BMS on a separate database
- Hardened multi-arch Docker image, example Compose files, and `.env.example`
- CI with vet, lint, tests, vulnerability scan, image scan, and accessibility checks
- Signed multi-arch releases with SBOM, Dependabot, issue and pull request templates
- English and Indonesian READMEs, installation, device, driver, configuration, MCP, and Telegram guides

### Security

- Secrets are read only from environment variables or `*_FILE` secret files and are redacted from errors and reports
- MCP tokens and recovery codes are stored as hashes; API tokens are shown only once
- Containers run as non-root with a read-only root filesystem, all capabilities dropped, and no-new-privileges

## [0.1.0] - 2026-12-21

- Initial pre-1.0 release of the VitaWatt project
