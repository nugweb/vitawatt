[English](README.md) | [Bahasa Indonesia](README.id.md)

# VitaWatt

**Listrik surya rumah Anda, dijelaskan.**

[![CI](https://github.com/nugweb/vitawatt/actions/workflows/ci.yml/badge.svg)](https://github.com/nugweb/vitawatt/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/nugweb/vitawatt)](https://github.com/nugweb/vitawatt/releases)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

VitaWatt adalah monitor surya rumah yang dipasang sendiri. Aplikasi ini berjalan di komputer kecil atau Raspberry Pi dengan Docker, membaca inverter dan baterai Anda secara lokal, lalu menjelaskan kondisi sistem dengan bahasa sehari-hari dalam Inggris atau Indonesia. Tidak ada akun cloud dan tidak ada telemetri.

## Tangkapan layar

Beranda dalam mode demo (perangkat simulasi, tanpa perangkat keras).

| Terang | Gelap |
| --- | --- |
| ![Beranda, tema terang](docs/images/home-light.png) | ![Beranda, tema gelap](docs/images/home-dark.png) |

Lebar ponsel (360 px): [terang](docs/images/home-light-360.png) dan [gelap](docs/images/home-dark-360.png).

## Apa ini?

VitaWatt mengubah angka dari inverter dan baterai surya menjadi satu kalimat status yang mudah dipahami. Anda langsung tahu apakah rumah sedang memakai surya, baterai, atau PLN, dan kira-kira berapa lama baterai akan bertahan. Aplikasi ini menyimpan riwayat, mencatat kejadian penting, dan bisa mengirim kabar ke Telegram. Semuanya bisa dibuka dari HP di rumah atau lewat reverse proxy HTTPS milik Anda sendiri.

## Fitur

- Satu binary Go berisi dashboard web, pengumpul data, riwayat, bot Telegram, dan server MCP
- Kalimat status bahasa awam, diagram aliran energi, dan kartu angka dalam bahasa Inggris dan Indonesia
- Grafik riwayat produksi surya, pemakaian rumah, isi baterai, dan PLN padam
- Log kejadian dengan histeresis, ringkasan harian, dan export CSV
- Notifikasi Telegram untuk kejadian dan untuk perubahan baterai antara diam, mengisi, dan dipakai, masing-masing dengan satu baris saran tindakan, ditambah ringkasan harian dan perintah yang hanya membaca data
- Endpoint MCP read-only untuk asisten AI dengan bearer token
- Driver perangkat lokal untuk BMS ANT lewat Bluetooth dan inverter kompatibel PI30 lewat serial
- Mode demo dengan inverter dan BMS simulasi, tanpa perangkat keras
- Image Docker multi-arch yang diperketat: non-root, root filesystem read-only, tanpa capability Linux

## Perangkat yang didukung

| Perangkat | Driver | Status | Catatan |
| --- | --- | --- | --- |
| Inverter dan BMS simulasi | `simulator`, `simulator-bms` | verified | Dipakai untuk mode demo dan test otomatis; tanpa perangkat keras |
| Inverter kompatibel PI30 lewat serial | `pi30` | experimental | Perangkat referensi adalah Zamdon ZDTID 1.2 kW 24 V. Parser dan probe diuji dengan simulator serial; verifikasi di perangkat asli belum selesai |
| BMS ANT lewat Bluetooth Low Energy | `ant-ble` | experimental | Dekoder mengikuti implementasi komunitas `ant_bms_ble`, diuji dengan bingkai nyata dan tes baca perangkat; verifikasi menyeluruh belum selesai |

Arti status: `verified` berarti maintainer sudah menguji driver di perangkat asli; `experimental` berarti protokol sudah diimplementasikan tetapi belum terverifikasi penuh; `community` berarti pengguna melaporkan berhasil. Detail dan cara probe ada di [docs/devices.md](docs/devices.md).

## Kebutuhan sistem

| Anda ingin | Anda butuh |
| --- | --- |
| Mode demo (simulator) | Komputer apa saja yang menjalankan Docker Engine atau Docker Desktop dengan Compose v2. Tanpa perangkat keras, tanpa Bluetooth, tanpa profil AppArmor. |
| Baterai asli lewat Bluetooth (ANT BMS) | **Host Linux dengan Docker Engine native**, BlueZ dengan layanan `bluetooth` yang berjalan, dan adapter Bluetooth yang mendukung Low Energy dalam jangkauan radio baterai. Di Ubuntu dan Debian, yang memakai AppArmor, juga profil AppArmor yang disertakan (lihat di bawah). |
| Inverter asli lewat serial (PI30) | Adapter USB-ke-serial (RS232) yang dicolokkan ke host, dan perangkatnya diteruskan di `compose.yaml` (opt-in). |
| Telegram | Token bot dari BotFather dan akses internet keluar ke Telegram. Bot memakai long polling, jadi tidak perlu alamat publik atau port masuk yang terbuka. |
| Akses dari luar rumah | Reverse proxy HTTPS milik Anda sendiri. Lihat [Keamanan](#keamanan). |

Hal-hal yang menentukan apakah Bluetooth berfungsi:

- **Jalankan di dekat baterai.** Bluetooth Low Energy hanya menjangkau beberapa meter. VitaWatt membaca baterai secara lokal, jadi tidak bisa berjalan di VPS jauh atau server cloud; pakai komputer kecil atau Raspberry Pi (Raspberry Pi OS 64-bit) di dalam rumah. Image yang dipublikasikan multi-arch untuk `linux/amd64` dan `linux/arm64`.
- **Docker Desktop tidak cukup untuk Bluetooth.** Container berbicara dengan BlueZ lewat `/run/dbus/system_bus_socket` milik host, yang hanya ada di host Linux dengan Docker Engine. Docker Desktop di macOS dan Windows menjalankan container di dalam VM tanpa socket itu. Mode demo tetap berjalan di sana.
- **AppArmor.** Profil bawaan Docker `docker-default` memblokir D-Bus sistem, sehingga pemindaian BLE gagal. Muat profil `deploy/apparmor/vitawatt-docker` yang disertakan dan aktifkan dengan `apparmor=vitawatt-docker` di `compose.yaml`. Distribusi yang tidak memakai AppArmor (misalnya yang memakai SELinux) belum diuji.
- **Izin akses.** User container (UID/GID 65532 secara default) butuh izin memakai socket D-Bus. Isi `VITAWATT_UID` dan `VITAWATT_GID` dengan user Anda sendiri atau akun dalam grup `bluetooth`, dan pastikan `./data` dimiliki ID yang sama.
- **Satu koneksi sekali waktu.** ANT BMS hanya menerima satu koneksi Bluetooth. Tutup aplikasi BMS di HP atau desktop sebelum VitaWatt tersambung.
- **Jalan otomatis saat boot.** Stack contoh memakai `restart: unless-stopped`. Bila memakai profil AppArmor, pasang juga di `/etc/apparmor.d/` (lihat Pemecahan masalah), kalau tidak container menolak start setelah reboot.

## Mulai cepat

Anda perlu komputer dengan Docker dan Docker Compose v2. Untuk perangkat asli, periksa dulu [kebutuhan sistem](#kebutuhan-sistem).

Salin repositori lalu jalankan contoh stack:

```bash
git clone https://github.com/nugweb/vitawatt.git
cd vitawatt
mkdir -p data
sudo chown -R 65532:65532 data
cp .env.example .env
docker compose up -d
```

Container berjalan sebagai UID/GID 65532 secara bawaan (ubah lewat `VITAWATT_UID` dan `VITAWATT_GID` di `.env`), jadi folder data harus bisa ditulis oleh user tersebut. Untuk Bluetooth, user container perlu izin memakai socket D-Bus host; di banyak distro atur `VITAWATT_UID` dan `VITAWATT_GID` ke UID/GID pengguna desktop Anda atau akun anggota grup `bluetooth`, lalu pastikan `./data` dimiliki ID yang sama. Tunggu sampai container sehat, lalu ambil token setup dari log:

```bash
docker compose logs vitawatt
```

Buka `http://localhost:31101` di browser. Pakai token setup sekali pakai yang tercetak di log untuk membuat akun admin, lalu ikuti wizard untuk memilih bahasa dan zona waktu, menambah perangkat (atau melewatinya), mengisi data baterai dan ambang peringatan, serta menghubungkan Telegram bila perlu.

Untuk mencoba mode demo tanpa perangkat keras, jalankan stack yang sama dengan simulator:

```bash
VITAWATT_DEMO=true docker compose up -d
```

Mode demo memakai database terpisah (`vitawatt-sim.db`) dan menampilkan banner Demo. Buka URL yang sama, buat akun admin dengan token setup dari log, lalu beranda terisi data simulasi.

Untuk menghentikan stack:

```bash
docker compose down
```

Pilihan pemasangan lain ada di [docs/install.md](docs/install.md).

## Istilah dasar

| Istilah | Artinya |
| --- | --- |
| Volt (V) | "Tekanan" listrik, seperti tekanan air di pipa. Tegangan baterai naik saat penuh dan turun saat kosong. |
| Ampere (A) | Derasnya aliran listrik, seperti banyaknya air yang mengalir per detik. |
| Watt (W) | Tenaga saat ini: seberapa cepat energi dipakai atau dihasilkan. W = V × A. |
| Wh / kWh | Jumlah energi selama waktu tertentu, seperti liter air yang sudah masuk ember. 1 kWh = 1.000 Wh, satuan yang sama dengan tagihan PLN. |
| SOC | Isi baterai dalam persen, seperti indikator baterai HP. |

Penjelasan lengkapnya ada di halaman **Belajar** di aplikasi.

## Konfigurasi

VitaWatt diatur lewat environment variable di `.env`. Yang paling penting:

| Variabel | Bawaan | Fungsi |
| --- | --- | --- |
| `VITAWATT_LISTEN` | `127.0.0.1:8080` | Alamat server web di dalam container |
| `VITAWATT_DATA_DIR` | `./data` | Folder database dan backup |
| `VITAWATT_TZ` | zona sistem | Zona waktu IANA, misalnya `Asia/Jakarta` |
| `VITAWATT_DEMO` | `false` | Jalankan simulator dengan database demo terpisah |
| `VITAWATT_TRUSTED_PROXIES` | kosong | IP atau CIDR reverse proxy yang header teruskannya dipercaya |
| `VITAWATT_TELEGRAM_TOKEN` | kosong | Token bot Telegram; Telegram mati bila kosong |
| `VITAWATT_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, atau `error` |
| `VITAWATT_LOG_FORMAT` | `text` | `text` atau `json` |
| `VITAWATT_DEV` | `false` | Mode pengembangan; membuka halaman styleguide, biarkan mati di produksi |

Setiap variabel juga punya varian `*_FILE` untuk Docker secrets. Referensi lengkap, nilai bawaan, dan cara rahasia ada di [docs/configuration.md](docs/configuration.md). Detail export CSV, termasuk format kolom dan urutan baris dari yang lama ke yang baru, ada di [docs/export.md](docs/export.md).

## Telegram

1. Buat bot lewat BotFather, isi tokennya di `VITAWATT_TELEGRAM_TOKEN` (atau `VITAWATT_TELEGRAM_TOKEN_FILE`), lalu restart container.
2. Masuk sebagai admin, buka **Pengaturan**, dan buat kode pairing di bagian Telegram.
3. Kirim kode itu ke bot Anda di chat Telegram.

Bot hanya melayani chat yang sudah dipasangkan. Bot mengirim notifikasi PLN padam dan kembali, baterai rendah dan kritis, gangguan inverter dan BMS, suhu tinggi, sel tidak seimbang, data perangkat yang berhenti dan kembali, serta baterai yang berubah antara diam, mengisi, dan dipakai. Perubahan baterai dikirim sebagai satu pesan singkat tanpa angka daya, dan status pertama setelah restart tidak diumumkan. Setiap notifikasi diakhiri satu baris yang menyebut apa yang perlu dilakukan (atau bahwa tidak perlu tindakan) dan perintah untuk cek lanjut. Ringkasan harian dikirim pada jam yang bisa diatur. Perintahnya antara lain `/status`, `/summary` (`/ringkasan`), `/battery` (`/baterai`), `/solar` (`/panel`), `/grid` (`/pln`), `/events` (`/kejadian`), `/lang`, dan `/help` (`/bantuan`). Telegram tidak pernah mengubah setelan perangkat. Detail lengkap ada di [docs/telegram.md](docs/telegram.md).

## AI (MCP)

VitaWatt menyediakan endpoint Model Context Protocol read-only di `/mcp` dengan Streamable HTTP.

1. Masuk sebagai admin, buka **Pengaturan**, lalu buat token API di bagian MCP. Token hanya tampil sekali; salin saat itu juga.
2. Arahkan klien MCP ke `http://localhost:31101/mcp` dengan `Authorization: Bearer <token>`.

Pembuatan token pertama menyalakan endpoint. Admin bisa mematikan MCP kapan saja. Tool yang tersedia: `get_current_status`, `get_history`, `get_daily_summary`, `get_events`, `get_battery_cells`, `get_device_settings`, dan `get_system_info`. Argumen, batas, dan rate limit dijelaskan di [docs/mcp.md](docs/mcp.md).

## Keamanan

VitaWatt menyimpan password dengan Argon2id, memakai sesi server-side dengan perlindungan CSRF dan header keamanan ketat, serta memeriksa otorisasi di server untuk setiap rute. Sesi berakhir setelah 30 menit tidak aktif atau 12 jam; mencentang "Tetap masuk" di halaman login mempertahankan sesi sampai 30 hari tidak aktif dan maksimal 90 hari. Mengubah pengaturan inverter selalu meminta password lagi, selama apa pun Anda sudah masuk. Rahasia hanya ada di environment variable atau Docker secrets dan tidak pernah ditampilkan di UI. Container berjalan sebagai user non-root dengan root filesystem read-only dan tanpa capability Linux.

Jangan membuka VitaWatt langsung ke internet tanpa HTTPS. Port bawaan hanya terikat ke `127.0.0.1`; pasang reverse proxy dengan sertifikat TLS yang valid di depannya dan isi `VITAWATT_TRUSTED_PROXIES` hanya untuk proxy itu. Lihat [docs/install.md](docs/install.md#reverse-proxy) dan [SECURITY.md](SECURITY.md) untuk cara melaporkan kerentanan.

## Backup dan upgrade

Database adalah satu file SQLite di folder data. Buat snapshot yang konsisten dari **Pengaturan** atau lewat binary:

```bash
docker compose exec vitawatt /vitawatt backup
```

Backup ditulis ke `data/backups/` dan backup lama dirotasi. Untuk memulihkan, hentikan container, salin backup yang dipilih menimpa `data/vitawatt.db` (atau `data/vitawatt-sim.db` untuk mode demo), lalu jalankan container lagi.

Untuk memperbarui contoh stack lokal:

```bash
git pull
docker compose build
docker compose up -d
```

Migrasi skema berjalan otomatis saat start setelah menulis backup. Bila memakai image rilis, tarik tag baru lalu jalankan `docker compose up -d`.

## Pemecahan masalah

- **Bluetooth sering putus.** Modul kernel `btusb` bisa menidurkan adapter. Matikan autosuspend dengan menambahkan `options btusb enable_autosuspend=0` ke file di `/etc/modprobe.d/` (misalnya `btusb.conf`), lalu reboot. Jaga jarak dan hindari hub USB bertenaga lemah.
- **Bluetooth tidak ditemukan di Docker.** Pemindai BLE gagal dengan pesan `An AppArmor policy prevents this sender from sending this message to this recipient` dan menyebut `member="Hello" destination="org.freedesktop.DBus"`, atau wizard melaporkan pemindai tidak tersedia. Container berjalan dengan profil AppArmor bawaan Docker `docker-default` yang memblokir D-Bus sistem meski socket sudah di-mount. Muat profil yang disertakan sebelum menjalankan container:

  ```bash
  sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
  ```

  Lalu pasang `security_opt: ["no-new-privileges:true", "apparmor=vitawatt-docker"]` pada service di `compose.yaml` (lihat komentar opt-in di sana). Container gagal start bila profil belum dimuat. Agar dimuat otomatis saat boot, salin `deploy/apparmor/vitawatt-docker` ke `/etc/apparmor.d/vitawatt-docker` lalu muat ulang dengan `sudo apparmor_parser -r -W /etc/apparmor.d/vitawatt-docker`; layanan AppArmor memuat profil dari direktori itu saat boot. Alternatifnya pakai unit systemd oneshot yang menjalankan salinan profil di repo dengan `apparmor_parser -r -W`. Contoh stack bawaan tetap berjalan tanpa BLE dan tidak membutuhkan profil ini. Catatan: satu perangkat ANT BMS hanya menerima satu koneksi BLE aktif, jadi putuskan aplikasi HP atau desktop sebelum pairing.
- **Perangkat Bluetooth terhubung tetapi tidak ada data.** Driver tersambung ke BMS lewat BlueZ tetapi frame status tidak pernah diterima (`no status frame within 4s`), sehingga beranda tetap menampilkan status terhubung tanpa pembacaan. Periksa log kernel untuk penolakan sinyal D-Bus AppArmor:

  ```bash
  journalctl -k | grep -i 'apparmor.*DENIED'
  ```

  Membaca log kernel membutuhkan keanggotaan grup `adm` (atau `sudo`). Penolakan seperti `operation="dbus_signal" ... member="PropertiesChanged" ... label="vitawatt-docker"` berarti profil lama masih dimuat: AppArmor mencocokkan pengirim sinyal dengan nama bus unik (`:1.5`), bukan nama well-known `org.bluez`. Muat ulang profil yang disertakan dan jalankan ulang container bila sebelumnya sudah berjalan:

  ```bash
  sudo apparmor_parser -r -W deploy/apparmor/vitawatt-docker
  ```
- **Port serial tidak muncul.** Periksa `ls -l /dev/serial/by-id/` dan `ls /dev/ttyUSB*` di host, lalu `dmesg | tail` setelah adapter dicolokkan. Akses serial bersifat opt-in: colokkan adapter, lalu buka komentar `devices: ["/dev/ttyUSB0:/dev/ttyUSB0"]` di `compose.yaml` (pakai path yang sebenarnya). Container gagal start bila perangkat yang tercantum tidak ada, jadi aktifkan hanya setelah adapter terpasang.
- **Izin perangkat bermasalah.** Periksa `ls -l` pada perangkat serial dan `/run/dbus/system_bus_socket`. Beri akses lewat aturan udev atau izin host yang dipakai sistem Anda. Container berjalan sebagai UID/GID 65532 secara bawaan (atur `VITAWATT_UID` dan `VITAWATT_GID` di `.env` agar cocok dengan user atau grup host seperti `bluetooth` atau grup serial) dan tidak bisa memakai node perangkat milik root saja.
- **Inverter tidak menjawab.** Pastikan kabel ada di port DB9 berlabel WIFI/GPRS (atau RS485 bila ada), pakai 2400 8N1 untuk PI30, lalu jalankan probe read-only:

  ```bash
  docker compose exec vitawatt /vitawatt probe serial --port /dev/ttyUSB0
  ```

  Lampirkan laporan yang sudah diredaksi ke issue dukungan perangkat. Probe tidak pernah mengirim perintah tulis.
- **Container tidak mau start setelah reboot.** `docker compose up -d` gagal dengan galat AppArmor seperti `apparmor failed to apply profile` dan `no such file or directory`. Profil `vitawatt-docker` hanya dimuat di memori dan hilang saat reboot. Salin ke `/etc/apparmor.d/vitawatt-docker`, jalankan `sudo apparmor_parser -r -W /etc/apparmor.d/vitawatt-docker`, lalu pastikan layanan AppArmor aktif (`systemctl is-enabled apparmor`) dan `sudo aa-status | grep vitawatt-docker` menampilkan profilnya. Setelah itu start container lagi.
- **Bluetooth gagal satu sampai dua menit setelah restart.** Tepat setelah restart atau build ulang, log menampilkan `cannot open device` dengan `le-connection-abort-by-local`, `br-connection-canceled`, atau `device is already connected to another client`. BMS mungkin masih memegang koneksi sebelumnya. VitaWatt mencoba lagi dengan jeda yang makin panjang dan biasanya pulih sendiri dalam sekitar dua menit (`device recovered` di log). Bila tidak pernah pulih, tutup aplikasi BMS di HP. Bila gangguan lebih lama dari batas waktu perangkat (120 detik secara default), Telegram mengirim pesan "data berhenti" disusul "data kembali".
- **Baterai tampil "mengisi 2 W" padahal tidak ada yang terhubung.** BMS melaporkan arus dalam langkah 0,1 A dan sensornya bisa berkedip antara 0 dan 0,1 A saat baterai diam. Dashboard, kalimat status, dan Telegram menganggap baterai mengisi atau dipakai hanya di atas 3 W; riwayat tersimpan tetap memakai pembacaan mentah. Lihat [docs/devices.md](docs/devices.md).
- **Telegram tidak mengirim apa pun.** Pastikan `telegram_configured=true` muncul di log startup, chat sudah dipasangkan, dan kategorinya aktif untuk chat itu di **Pengaturan**. Perubahan status baterai baru diumumkan setelah bertahan selama waktu stabilisasi (30 detik secara default), dan tidak untuk status pertama setelah restart. Bot tidak bisa tahu sumber pengisian kecuali inverter terhubung, jadi "mulai mengisi" menyebut panel surya atau PLN hanya bila ada data inverter.
- **Perangkat BLE sedang terpakai.** Modul ANT BMS hanya menerima satu koneksi BLE. Putuskan aplikasi HP atau desktop, lalu biarkan VitaWatt menyambung ulang.

## Kontribusi dan lisensi

Kontribusi terbuka untuk siapa saja. Baca [CONTRIBUTING.md](CONTRIBUTING.md) untuk setup pengembangan native, simulator, gaya kode, terjemahan, cara menambah driver, dan alur PR. Dengan berpartisipasi Anda menyetujui [Code of Conduct](CODE_OF_CONDUCT.md). Catatan rilis ada di [CHANGELOG.md](CHANGELOG.md).

VitaWatt dilisensikan di bawah Apache License 2.0. Lihat [LICENSE](LICENSE).
