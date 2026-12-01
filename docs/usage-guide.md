# CDT-Pilot Deployment & Usage Guide

This guide covers deploying **CDT-Pilot** via standalone binary + `systemd` or Docker, integrating the **Komari v1.6+ native plugin**, configuring **multi-account pools**, and setting up **Cloudflare DDNS**.

---

## 1. Deployment Option A: Standalone Binary + `systemd` (Recommended)

Download the matching archive from [GitHub Releases](https://github.com/xiamiyu123/cdt-pilot/releases) (e.g. `linux_amd64` or `linux_arm64`):

```bash
tar -xzf cdt-pilot_v2.1.0_linux_arm64.tar.gz
sudo install -m 755 cdt-pilot /usr/local/bin/cdt-pilot
sudo mkdir -p /opt/cdt-pilot/data
```

Create `/etc/cdt-pilot.env` (`0600`, `root:root`):

```dotenv
CDT_DATA_DIR=/opt/cdt-pilot/data
CDT_LISTEN=127.0.0.1:43210
CDT_WORKERS=4
TZ=Asia/Shanghai

# Required if mounting inside Komari Plugin OR using passwordless local `cdt-pilot ctl`
CDT_PLUGIN_TOKEN=replace-with-a-random-32-byte-hex-token

# Optional: trust reverse proxy headers (X-Forwarded-For / X-Forwarded-Proto)
# Loopback (127.0.0.1 / ::1) is already trusted by default.
# CDT_TRUSTED_PROXIES=127.0.0.1,10.0.0.0/8
```

Generate a strong `CDT_PLUGIN_TOKEN`:

```bash
openssl rand -hex 32
```

Create `/etc/systemd/system/cdt-pilot.service`:

```ini
[Unit]
Description=CDT-Pilot (Aliyun CDT Monitor, Pool Rotation & DDNS)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=/etc/cdt-pilot.env
ExecStart=/usr/local/bin/cdt-pilot serve
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
```

Enable and verify:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now cdt-pilot.service
curl -s http://127.0.0.1:43210/healthz
```

> Put a reverse proxy (Caddy, Nginx, or Cloudflare Tunnel) in front of `127.0.0.1:43210` with HTTPS if exposing externally. Do **not** bind `:43210` directly on `0.0.0.0` without TLS.

---

## 2. Deployment Option B: Docker Compose

See [`docker-compose.yml`](../docker-compose.yml):

```yaml
services:
  cdt-pilot:
    image: ghcr.io/xiamiyu123/cdt-pilot:latest
    container_name: cdt-pilot
    restart: unless-stopped
    init: true
    ports:
      - "43210:8080"
    environment:
      CDT_DATA_DIR: /data
      CDT_LISTEN: :8080
      CDT_WORKERS: 4
      TZ: Asia/Shanghai
      # CDT_PLUGIN_TOKEN: "replace-with-random-token"
      # CDT_TRUSTED_PROXIES: "172.16.0.0/12"
    volumes:
      - cdt-data:/data

volumes:
  cdt-data:
```

> If putting Nginx / Caddy / Traefik in front of Docker on a bridge network, configure `CDT_TRUSTED_PROXIES` with the proxy subnet so rate limiting and audit logs see real client IPs.

---

## 3. Initial Setup (Web or CLI)

- **Web UI**: Visit your panel URL on first launch to set the administrator password (`>= 10` characters).
- **CLI (Headless)**:
  ```bash
  sudo cdt-pilot ctl setup --generate
  ```
- **Safe order**: Initial `Setup` in `v2.1.0+` is **non-destructive** — even if you add accounts and tune settings via CLI before setting the web admin password, completing web setup afterwards preserves all pre-existing CLI accounts and settings.

---

## 4. Recommended Safety Settings for Aliyun CDT

To prevent burst downloads from blowing past the `200 GB/month` free CDT tier between checks:

1. **API Poll Interval (`api_interval`)**: Default is **`60` seconds** (aligned with the 45s client cache and 15s internal scheduler tick).
2. **Threshold & Fuse**: `traffic_threshold = 95%` (or `90%` for ultra-conservative links), `threshold_action = stop_and_notify`, `shutdown_mode = StopCharging`, `continuous_fuse = true`.
3. **Aliyun RAM Minimal Permissions**:
   - `cdt:ListCdtInternetTraffic`
   - `ecs:DescribeInstances`, `ecs:DescribeInstanceStatus`, `ecs:StartInstance`, `ecs:StopInstance`
   - Optional IPv6 secondary ENI lookup: `ecs:DescribeNetworkInterfaces`
   - Optional billing display: `bssapi:QueryAccountBalance`, `bssapi:QueryInstanceBill`
   - **Never** grant `ecs:RunInstances` unless you explicitly need it outside CDT-Pilot; CDT-Pilot itself never calls `RunInstances`.

---

## 5. Multi-Account Pool Modes

Open **“号池 / DDNS / Komari 调度”** (`Pilot` modal) in the panel or use `cdt-pilot ctl pool`:

| Mode | Best For | How It Works |
| --- | --- | --- |
| **`relay` (接力耗尽)** | Minimizing IP changes | Keeps member #1 running until CDT quota threshold triggers (or it fails to stay running `max_start_failures` times in a row, or is deleted/`StatusAbsent`), then cuts over to member #2, #3... |
| **`balance` (流量均衡)** | Syncing free quota across accounts | Evaluates every `1/3/6/12/24h`; if the active node has used `>= balance_delta_gb` more than the lowest-usage eligible member, atomically switches to the lowest-usage member. |
| **`shift` (联合换班)** | Fixed time-sharing across accounts | `daily` rotates based on hour slices within a 24h day (e.g. `12h + 12h`); `monthly` rotates based on day ranges within the month (e.g. `15d + 16d`). |

### Cutover Sequence & Safety Guarantees

Every switch executes:
1. Validate all target DDNS IP families (`A` -> IPv4, `AAAA` -> IPv6) will be satisfied before cutting DNS.
2. Start replacement ECS (`StartInstance`), wait up to `90s` for `Running` + public IP(s), and run optional TCP port probe (`probe_port`).
3. Update bound Cloudflare DDNS records. (If >= 1 record updated and a later record fails, the new node is kept running so traffic isn't blackholed.)
4. Stop the previous node (`StopCharging`) if `stop_standby = true`.
5. If **no** eligible candidate remains and the active node has exceeded quota, CDT-Pilot enforces a **hard stop** (`hard_stop`) to prevent overage charges.

---

## 6. Cloudflare DDNS Setup

1. Create a Cloudflare API Token with **`Zone : DNS : Edit`** scoped to your domain zone.
2. Copy the **Zone ID** from your domain's Overview page in the Cloudflare dashboard.
3. In CDT-Pilot (**Pilot -> Cloudflare DDNS** or `cdt-pilot ctl ddns add`):
   - Set record FQDN (e.g. `hk.example.com`), `A` or `AAAA`, TTL (`60` or `1` Auto), Proxied (`false` for raw proxy/SSH nodes), and Target (`pool:<id>` or `account:<id>`).
   - Set **TCP Probe Port** (e.g. `443`) so DNS never points at a booting VM before your service port is listening.

---

## 7. Komari v1.6+ Native Plugin Installation

1. Download **`cdt-pilot-komari-plugin_v2.1.0.zip`** from GitHub Releases.
2. Install into Komari (`themes/plugins` upload or extract to `/opt/komari/data/plugin/cdt-pilot/`):
   ```bash
   sudo mkdir -p /opt/komari/data/plugin/cdt-pilot
   sudo unzip -o cdt-pilot-komari-plugin_v2.1.0.zip -d /opt/komari/data/plugin/cdt-pilot
   sudo systemctl restart komari
   ```
3. In **Komari Admin -> Plugins -> CDT-Pilot**:
   - `backendUrl`: `http://127.0.0.1:43210`
   - `pluginToken`: exact value of `CDT_PLUGIN_TOKEN` from `/etc/cdt-pilot.env`
4. Open **CDT 调度面板** (`CDT Pilot`) in the Komari Admin sidebar — Komari validates your admin session cookie and proxies `/api/plugin/cdt-pilot/` to `cdt-pilot` with `X-Plugin-Token`, logging you in without an extra password prompt.
5. **Note on Traffic Bar Calibration**:
   - **Komari Snapshot / v1.7+**: Enables native `admin:calibrateClientTraffic` endpoints (`/api/admin/client/:uuid/traffic/calibrate` & `/traffic/config`) so bound Komari node progress bars stay calibrated with Aliyun CDT billing bytes.
   - **Komari `1.6.x` (e.g. `v1.6.2`)**: The admin sidebar entry and zero-login gateway work out-of-the-box; calling traffic calibration returns a clear version requirement error because `1.6.x` does not include the calibration API yet.

---

## 8. Cutover Dry-Run & Debug Simulation Drill (`CDT_DEBUG=1`)

Before turning on multi-account automation in production, or when validating Cloudflare DDNS, TCP port probes, and quota-exhaustion failover without burning 200 GB of real traffic, use the built-in `--dry-run` preview and gated `CDT_DEBUG=1` drill flow.

### 8.1 Safe Pre-Flight Preview (`--dry-run`)

`pool switch --dry-run` works even with `CDT_DEBUG` off. It inspects live member status, required IPv4/IPv6 families, TCP probe port, bound DDNS records, and threshold warnings **without** starting/stopping instances or writing DNS:

```bash
sudo cdt-pilot ctl pool switch 1 --to 2 --dry-run
```

### 8.2 Simulating Quota Exhaustion & Global Fuse Recovery

1. **Temporarily enable `CDT_DEBUG=1`** in `/etc/cdt-pilot.env` and restart the service:
   ```bash
   echo 'CDT_DEBUG=1' | sudo tee -a /etc/cdt-pilot.env >/dev/null
   sudo systemctl restart cdt-pilot.service
   ```
   > If testing stop / global-fuse on a single non-EIP ECS whose public IP must be preserved across reboot, temporarily set that account's `shutdown_mode` to `KeepCharging` during the drill.

2. **Inject an in-memory traffic override** (auto-expires after `--ttl`, max `3600s`; SQLite statistics and charts remain untouched):
   ```bash
   # Simulate account #1 reaching 195 / 200 GB (>= 95% threshold)
   sudo cdt-pilot ctl debug traffic-override 1 --gb 195 --ttl 600
   sudo cdt-pilot ctl debug list

   # Verify --dry-run detects threshold breach while ctl status still shows real SQLite usage
   sudo cdt-pilot ctl pool switch 1 --to 1 --dry-run
   sudo cdt-pilot ctl status
   ```

3. **Trigger pool evaluation** to verify real `relay` failover (or single-member Global Fuse -> `Stopped`), and check logs:
   ```bash
   sudo cdt-pilot ctl pool eval 1
   sudo cdt-pilot ctl pool list
   sudo cdt-pilot ctl logs list --limit 15
   ```

4. **Verify auto-recovery** by clearing the override and re-evaluating (simulates monthly quota reset -> `StartInstance` -> TCP probe -> Cloudflare DDNS sync):
   ```bash
   sudo cdt-pilot ctl debug clear 1
   sudo cdt-pilot ctl pool eval 1
   sudo cdt-pilot ctl ddns list
   ```

5. **Disable `CDT_DEBUG=1` immediately after the drill** and verify production gating:
   ```bash
   sudo sed -i '/^CDT_DEBUG=/d' /etc/cdt-pilot.env
   sudo systemctl restart cdt-pilot.service
   sudo cdt-pilot ctl debug list   # Expected: HTTP 404 (debug_disabled)
   ```

---

## 9. Backup & Upgrade

- Back up **both** `<data_dir>/data.sqlite` and `<data_dir>/master.key` together. Losing `master.key` makes encrypted Aliyun/Cloudflare/SMTP credentials unrecoverable.
- Upgrading from `CDT-Monitor` (`v2.x`) to `CDT-Pilot` (`v2.1.0+`): stop the service, back up `data/`, replace the binary (or container image), and start — schema migrations for pools, DDNS, and Komari bindings run automatically on startup.
