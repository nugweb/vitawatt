# Installation guide

VitaWatt is one static binary. Docker is the main way to run it; a native binary works too for development.

## Docker

The repository ships an example `compose.yaml` and `.env.example`.

```bash
git clone https://github.com/OWNER/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose up -d
```

The container runs as UID/GID 65532 with a read-only root filesystem, all Linux capabilities dropped, and no-new-privileges. Only `./data` is writable, and the published port binds to `127.0.0.1:31101` by default.

Check the container and read the one-time setup token:

```bash
docker compose ps
docker compose logs vitawatt
```

Open `http://localhost:31101`, create the admin account with the token from the log, and follow the wizard.

The image contains no shell or package manager (distroless). Use `docker compose exec vitawatt /vitawatt <command>` to run subcommands such as `backup`, `probe`, `healthcheck`, or `admin reset-token`.

### Demo mode

Set `VITAWATT_DEMO=true` in `.env` (or pass it on the command line) to run the simulator with a separate database:

```bash
VITAWATT_DEMO=true docker compose up -d
```

Build the image yourself with `docker build -t vitawatt:local .`, or change the image tag in `compose.yaml` to a published GHCR image.

## Raspberry Pi

Use a 64-bit Raspberry Pi OS (arm64). The published image is multi-arch for `linux/amd64` and `linux/arm64`.

```bash
git clone https://github.com/OWNER/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose -f compose.rpi.example.yaml up -d
```

`compose.rpi.example.yaml` pins `platform: linux/arm64`, uses `ghcr.io/OWNER/vitawatt:latest` (replace the owner with the published image owner), and sets the default time zone to `Asia/Jakarta` with JSON logs. The example mounts the host D-Bus socket for Bluetooth BMS access and `/dev` with a device cgroup rule for ttyUSB serial adapters. Without those devices the container still starts and reports that no data is arriving.

For Bluetooth, make sure the BlueZ service is running on the host and the service socket exists at `/run/dbus/system_bus_socket`. The container needs read and write access to that socket; on many systems the socket is world-accessible, otherwise adjust permissions or group access on the host.

For serial, connect the USB-to-RS232 adapter and check that it appears under `/dev/ttyUSB*` or `/dev/serial/by-id/`. If your adapter uses a different major number, extend `device_cgroup_rules` accordingly.

## Reverse proxy

VitaWatt serves plain HTTP on `127.0.0.1:31101` by default. Do not expose that port directly to the internet. Put a reverse proxy with a valid TLS certificate in front of it and set `VITAWATT_TRUSTED_PROXIES` to the proxy's IP or CIDR so client addresses and HTTPS detection work. Keep the proxy on the same machine or a private network.

### Caddy

```caddyfile
solar.example.com {
    reverse_proxy 127.0.0.1:31101
}
```

Caddy obtains and renews certificates automatically. Set `VITAWATT_TRUSTED_PROXIES=127.0.0.1/32` when Caddy connects from localhost.

### Traefik

Example labels for the `vitawatt` service, with Traefik on the same Docker network:

```yaml
services:
  vitawatt:
    labels:
      - "traefik.enable=true"
      - "traefik.http.routers.vitawatt.rule=Host(`solar.example.com`)"
      - "traefik.http.routers.vitawatt.tls=true"
      - "traefik.http.routers.vitawatt.tls.certresolver=le"
      - "traefik.http.services.vitawatt.loadbalancer.server.port=8080"
```

Set `VITAWATT_TRUSTED_PROXIES` to the proxy's container IP or Docker network CIDR. Put the service on the proxy network and remove the public host port binding when the proxy reaches it directly.

### nginx

```nginx
server {
    listen 443 ssl http2;
    server_name solar.example.com;

    ssl_certificate     /etc/letsencrypt/live/solar.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/solar.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:31101;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
    }
}
```

`proxy_buffering off` keeps the live updates on the home page streaming. Set `VITAWATT_TRUSTED_PROXIES=127.0.0.1/32` when nginx connects from localhost.

With HTTPS enabled through a trusted proxy, session cookies use the `__Host-` prefix and `Secure`, and HSTS is sent. In plain HTTP on a LAN, VitaWatt shows a banner warning that the connection is not encrypted.

## Cloudflare Tunnel

You can publish VitaWatt without opening an inbound port by running `cloudflared` on the same host:

```bash
cloudflared tunnel --url http://127.0.0.1:31101
```

For a stable hostname, configure a named tunnel in the Cloudflare dashboard and point its public hostname at `http://127.0.0.1:31101`. Terminate access control with Cloudflare Access if the instance is reachable by others. Set `VITAWATT_TRUSTED_PROXIES=127.0.0.1/32` when the tunnel connects from localhost so forwarded headers are trusted only from that local proxy.

## Native binary

Development builds can run without Docker:

```bash
go build -o vitawatt ./cmd/vitawatt
VITAWATT_DATA_DIR=./data ./vitawatt serve
```

See [CONTRIBUTING.md](../CONTRIBUTING.md) for the full development workflow, simulator, and test commands.
