# Installation guide

VitaWatt is one static binary. Docker is the main way to run it; a native binary works too for development.

## Docker

The repository ships an example `compose.yaml` and `.env.example`.

```bash
git clone https://github.com/nugweb/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose up -d
```

The container runs as UID/GID 65532 by default (override with `VITAWATT_UID` and `VITAWATT_GID` in `.env`), with a read-only root filesystem, all Linux capabilities dropped, and no-new-privileges. Only `./data` is writable, and the published port binds to `127.0.0.1:31101` by default. Keep `./data` owned by the same UID/GID as the container user.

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

### Bluetooth and the AppArmor profile

The example `compose.yaml` and `compose.rpi.example.yaml` mount the host system D-Bus socket for Bluetooth BMS access, but they do not change the container AppArmor profile by default. Docker's built-in `docker-default` profile blocks system D-Bus, so the BLE scanner fails with a message such as `An AppArmor policy prevents this sender from sending this message to this recipient` mentioning `member="Hello" destination="org.freedesktop.DBus"`.

VitaWatt ships `deploy/apparmor/vitawatt-docker`, a copy of the official Moby `docker-default` profile with only minimal system D-Bus rules added for `org.freedesktop.DBus` and `org.bluez` (Apache-2.0, source noted in the file). Load it on the host first:

```bash
sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
```

Then opt in for the service in `compose.yaml` (or `compose.rpi.example.yaml`) as shown in the comment there:

```yaml
security_opt: ["no-new-privileges:true", "apparmor=vitawatt-docker"]
```

The container fails to start if the profile is not loaded. The default example keeps running without BLE and needs neither the profile nor that `security_opt` line. To load the profile automatically at boot, copy it to `/etc/apparmor.d/vitawatt-docker` and run `sudo apparmor_parser -r -W /etc/apparmor.d/vitawatt-docker`; the system AppArmor service loads profiles from `/etc/apparmor.d/` on boot. If you prefer to keep the repository copy in place, use a systemd oneshot unit that runs `apparmor_parser -r -W /path/to/vitawatt/deploy/apparmor/vitawatt-docker` before Docker starts. Check with `sudo aa-status | grep vitawatt-docker` that the profile is loaded.

The bundled profile also allows BlueZ notification signals (`PropertiesChanged`, `InterfacesAdded`, `InterfacesRemoved`) by peer label `label=unconfined` on BlueZ paths, because AppArmor matches signal senders by their unique bus name (such as `:1.5`) rather than the well-known name `org.bluez`. If the container connects to the BMS but receives no status frames (`no status frame within 4s`), check the kernel log for denials:

```bash
journalctl -k | grep -i 'apparmor.*DENIED'
```

Reading kernel logs requires membership in the `adm` group, or `sudo`. Denials with `operation="dbus_signal"` and `member="PropertiesChanged"` mean an older copy of the profile is loaded. Reload it from the repository:

```bash
sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
```

Restart the container if it was already running before reloading.

An ANT BMS accepts only one active BLE connection per device. Disconnect phone or desktop apps before pairing; VitaWatt retries in the background after the other client disconnects.

## Raspberry Pi

Use a 64-bit Raspberry Pi OS (arm64). The published image is multi-arch for `linux/amd64` and `linux/arm64`.

```bash
git clone https://github.com/nugweb/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose -f compose.rpi.example.yaml up -d
```

`compose.rpi.example.yaml` pins `platform: linux/arm64`, uses `ghcr.io/nugweb/vitawatt:latest`, and sets the default time zone to `Asia/Jakarta` with JSON logs. The example mounts the host D-Bus socket for Bluetooth BMS access. Serial access is opt-in through `devices:` in the compose file, so the container starts without an adapter and reports that no data is arriving.

For Bluetooth, make sure the BlueZ service is running on the host and the service socket exists at `/run/dbus/system_bus_socket`. The container needs read and write access to that socket; on many systems the socket is world-accessible, otherwise adjust permissions or group access on the host. BLE access through D-Bus depends on the permissions of the container user on the host: on many distributions use your desktop user's UID or an account in the `bluetooth` group by setting `VITAWATT_UID` and `VITAWATT_GID` in `.env`, and keep `./data` owned by that UID/GID.

For serial, connect the USB-to-RS232 adapter and check that it appears under `/dev/ttyUSB*` or `/dev/serial/by-id/`. Serial access is opt-in: uncomment the `devices:` line in `compose.yaml` (or `compose.rpi.example.yaml`) with the actual path, for example `/dev/ttyUSB0:/dev/ttyUSB0`. The container fails to start if the listed device is not present, so enable it only after the adapter is plugged in. The container user also needs permission to read and write the device node on the host.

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
