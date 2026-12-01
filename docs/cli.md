# CDT-Pilot CLI Reference (`cdt-pilot ctl`)

`cdt-pilot ctl` exposes full operational parity with the Web UI over the local loopback daemon or any remote HTTPS endpoint, with optional `--json` output for scripting and agent automation.

---

## Global Flags & Authentication

```text
cdt-pilot ctl [--url URL] [--token TOKEN] [--api-key KEY] [--env-file PATH] [--json] <command> [subcommand] [flags]
```

| Flag | Default / Env Fallback | Description |
| --- | --- | --- |
| `--url` | `CDT_API_URL` -> `CDT_LISTEN` -> `http://127.0.0.1:43210` | Target CDT-Pilot API base URL |
| `--token` | `CDT_PLUGIN_TOKEN` (env or `--env-file`) | Loopback `X-Plugin-Token` (admin access without login session) |
| `--api-key` | `CDT_API_KEY` | Bearer API Key (`Authorization: Bearer <key>`) |
| `--env-file` | `/etc/cdt-pilot.env` | Env file for `CDT_LISTEN` and `CDT_PLUGIN_TOKEN` |
| `--json` | `false` | Print raw pretty-formatted JSON output |

### Credential Safety Rules

1. Implicit `CDT_PLUGIN_TOKEN` (from environment or `/etc/cdt-pilot.env`) is **only** loaded when targeting a **loopback URL** (`127.0.0.1`, `::1`, `localhost`) **and** `--api-key` was not explicitly passed.
2. When targeting a remote HTTPS host, use `--api-key` (or explicit `--token`), never relying on local env files.
3. HTTP redirects to a different host are blocked (`ErrUseLastResponse`) so credentials are never forwarded cross-origin.
4. Because `/etc/cdt-pilot.env` is typically `0600 root:root`, run local admin commands with `sudo cdt-pilot ctl ...`.

---

## Commands Overview

| Group | Subcommands | Purpose |
| --- | --- | --- |
| `status` | — | Show account traffic usage, instance state, public IP, and threshold status |
| `setup` (`init`) | `status` / flags | Check initialization state or set initial web admin password |
| `config` | `get`, `set` | Read or update global monitor, fuse, billing, and daily report settings |
| `account` | `list`, `add`, `delete`, `start`, `stop`, `refresh` | Manage Aliyun CDT accounts & trigger ECS actions |
| `pool` | `list`, `create`, `eval`, `switch`, `delete` | Manage multi-account rotation pools (`relay`, `balance`, `shift`) |
| `debug` | `list`, `traffic-override`, `clear` | Simulate traffic exhaustion in memory (`CDT_DEBUG=1` required) |
| `ddns` | `list`, `add`, `sync`, `delete` | Manage Cloudflare DDNS `A`/`AAAA` bindings |
| `komari` | `config`, `nodes`, `bindings`, `bind`, `unbind`, `sync` | Configure Komari connection & node traffic calibration |
| `notify` | `email`, `telegram`, `test` | Configure notification channels and queue test messages |
| `logs` | `list`, `clear` | Read or clear action / audit / heartbeat logs |

---

## Command Reference

### 1. `status`

Lists all monitored accounts, traffic consumed vs quota (decimal GB `bytes / 1e9`), percentage, `[OVER]` badge if above threshold, and public IPv4.

```bash
cdt-pilot ctl status
cdt-pilot ctl --json status
```

If the web admin password has not been initialized yet, non-JSON `status` prints a reminder on `stderr` pointing to `cdt-pilot ctl setup`.

---

### 2. `setup` (alias: `init`)

Initialize the web admin password (`>= 10` characters) safely without overwriting any accounts or settings already added via CLI.

```bash
# Check initialization state
cdt-pilot ctl setup status

# Initialize using a generated 20-character random password
cdt-pilot ctl setup --generate

# Initialize cleanly via stdin (recommended to keep password out of shell history)
printf '%s\n' 'Your-Strong-Password-123!' | cdt-pilot ctl setup --password-stdin

# Initialize with explicit password and optional overrides
cdt-pilot ctl setup --password 'Your-Strong-Password-123!' --api-interval 60 --threshold 95
```

Flags for `setup`:
- `--password`: Administrator password (min 10 chars)
- `--password-stdin`: Read administrator password from stdin
- `--generate`: Generate a cryptographically random 20-character password
- `--threshold`: Optional traffic threshold (`1–100`)
- `--api-interval`: Optional API polling interval in seconds (`>= 30`)
- `--shutdown-mode`: `StopCharging` or `KeepCharging`
- `--timezone`: Timezone (e.g. `Asia/Shanghai`)

---

### 3. `config`

Read or update global monitor configuration (performs read-modify-write against `GET/PUT /api/v1/config`).

```bash
cdt-pilot ctl config get

cdt-pilot ctl config set \
  --threshold 95 \
  --shutdown-mode StopCharging \
  --threshold-action stop_and_notify \
  --continuous-fuse true \
  --keep-alive false \
  --api-interval 60 \
  --timezone Asia/Shanghai \
  --enable-billing false \
  --enable-daily-report true \
  --daily-report-time 22:00
```

Flags for `config set`:
- `--threshold` (int, `1–100`)
- `--shutdown-mode` (`StopCharging` | `KeepCharging`)
- `--threshold-action` (`stop_and_notify` | `notify_only`)
- `--continuous-fuse` (`true` | `false`)
- `--keep-alive` (`true` | `false`)
- `--api-interval` (int, `>= 30`, recommended `60`)
- `--timezone` (string, e.g. `Asia/Shanghai`)
- `--enable-billing` (`true` | `false`)
- `--enable-daily-report` (`true` | `false`)
- `--daily-report-time` (`HH:MM`)

---

### 4. `account` (alias: `accounts`)

```bash
# List accounts
cdt-pilot ctl account list

# Add an Aliyun CDT account
cdt-pilot ctl account add \
  --ak LTAIxxxxxxxx \
  --sk xxxxxxxxxxxx \
  --region cn-hongkong \
  --instance i-j6cxxxxxxxx \
  --max-traffic 200 \
  --site china \
  --remark HK-CDT

# Manual power actions / refresh
cdt-pilot ctl account start 1
cdt-pilot ctl account stop 1
cdt-pilot ctl account refresh        # queue refresh for all accounts
cdt-pilot ctl account refresh 1      # queue refresh for account #1

# Delete account #2
cdt-pilot ctl account delete 2
```

Flags for `account add`:
- `--ak` (required): Aliyun AccessKey ID
- `--sk` (required): Aliyun AccessKey Secret
- `--region` (default `cn-hongkong`): ECS/CDT region ID
- `--instance`: ECS instance ID (leave empty for region-wide traffic monitoring only)
- `--max-traffic` (default `200`): Monthly CDT quota in GB (`200` for China site, `20` for International free tier)
- `--site` (default `china`): `china` or `international`
- `--remark`: Display name
- `--shutdown-mode`: Optional per-account override (`StopCharging` | `KeepCharging`)
- `--keep-alive`: Optional per-account override (`true` | `false`)

---

### 5. `pool` (alias: `pools`)

```bash
# List pools
cdt-pilot ctl pool list

# Relay pool: fail over at quota or after 3 consecutive start failures, probe TCP 443 before DNS cutover
cdt-pilot ctl pool create \
  --name HK-Relay \
  --mode relay \
  --members 1,2 \
  --probe-port 443 \
  --max-failures 3 \
  --stop-standby=true

# Balance pool: check every 3 hours, switch if active exceeds lowest member by 10 GB
cdt-pilot ctl pool create \
  --name HK-Balance \
  --mode balance \
  --members 1,2,3 \
  --balance-interval 3 \
  --balance-delta 10 \
  --probe-port 443

# Daily shift pool: rotate account #1 for 12h, account #2 for 12h
cdt-pilot ctl pool create \
  --name HK-Shift \
  --mode shift \
  --shift-period daily \
  --members 1:12,2:12 \
  --probe-port 443

# Manually trigger evaluation / switch / delete
cdt-pilot ctl pool eval 1
cdt-pilot ctl pool switch 1 --to 2 --dry-run
cdt-pilot ctl pool switch 1 --to 2
cdt-pilot ctl pool delete 1
```

### 5b. `debug` (Simulated Cutover Testing)

Requires `CDT_DEBUG=1` on the `cdt-pilot serve` process (returns `404 debug_disabled` when unset). Overrides exist **only in memory** with an auto-expiring TTL and never pollute SQLite traffic history. See the full end-to-end drill walkthrough in [`usage-guide.md`](usage-guide.md#8-cutover-dry-run--debug-simulation-drill-cdt_debug1).

```bash
# Override account #1 observed traffic in memory to 195 GB (triggers relay/balance threshold)
cdt-pilot ctl debug traffic-override 1 --gb 195 --ttl 600

# Verify pool switch dry-run or run pool evaluation
cdt-pilot ctl pool switch 1 --to 2 --dry-run
cdt-pilot ctl pool eval 1

# List or clear overrides
cdt-pilot ctl debug list
cdt-pilot ctl debug clear 1
cdt-pilot ctl debug clear all
```

Flags for `pool create`:
- `--name` (required): Pool name
- `--mode` (default `relay`): `relay` | `balance` | `shift`
- `--members` (required): Ordered comma-separated `account_id` or `account_id:shift_value` (hours for `daily`, days for `monthly`)
- `--balance-interval` (default `3`): Evaluation interval in hours (`1`, `3`, `6`, `12`, `24`)
- `--balance-delta` (default `10`): Usage difference threshold in GB
- `--shift-period` (default `daily`): `daily` | `monthly`
- `--probe-port` (default `0`): Optional TCP port readiness check before Cloudflare DDNS switch (`0` disables)
- `--max-failures` (default `3`): Consecutive start failures before failover
- `--stop-standby` (default `true`): Stop standby nodes after cutover
- `--enabled` (default `true`): Enable scheduling

---

### 6. `ddns`

```bash
# List DDNS records
cdt-pilot ctl ddns list

# Bind A record to Pool #1 with TCP 443 probe before switching
cdt-pilot ctl ddns add \
  --name hk.example.com \
  --zone <cloudflare_zone_id> \
  --token <cloudflare_api_token> \
  --target pool:1 \
  --type A \
  --ttl 60 \
  --proxied=false \
  --probe-port 443

# Bind AAAA record to Account #1 directly
cdt-pilot ctl ddns add \
  --name hk6.example.com \
  --zone <cloudflare_zone_id> \
  --token <cloudflare_api_token> \
  --target account:1 \
  --type AAAA \
  --ttl 60

# Trigger immediate DNS sync / delete
cdt-pilot ctl ddns sync 1
cdt-pilot ctl ddns delete 1
```

Flags for `ddns add`:
- `--name` (required): FQDN (e.g. `hk.example.com`)
- `--zone` (required): Cloudflare Zone ID
- `--token` (required): Cloudflare API Token (`Zone:DNS:Edit`)
- `--target` (required): `pool:<id>` or `account:<id>`
- `--type` (default `A`): `A` or `AAAA`
- `--ttl` (default `60`): DNS TTL (`1` = Auto, or `>= 60`)
- `--proxied` (default `false`): Cloudflare proxy ("orange cloud")
- `--probe-port` (default `0`): Optional TCP probe port for standalone targets
- `--enabled` (default `true`): Enable sync

---

### 7. `komari`

```bash
# View / update Komari panel connection
cdt-pilot ctl komari config
cdt-pilot ctl komari config --url http://127.0.0.1:25774 --api-key <komari_api_key> --enabled true

# Discover nodes from Komari
cdt-pilot ctl komari nodes

# Manage account <-> Komari node bindings
cdt-pilot ctl komari bind --account 1 --node <node_uuid> --name HK-CDT --sync-limit=true
cdt-pilot ctl komari bindings
cdt-pilot ctl komari sync
cdt-pilot ctl komari unbind 1
```

---

### 8. `notify` & `logs`

```bash
# Configure SMTP Email
cdt-pilot ctl notify email \
  --enabled true --host smtp.163.com --port 465 \
  --to admin@example.com --user bot@163.com --pass <smtp_pass> --security ssl

# Configure Telegram Bot
cdt-pilot ctl notify telegram \
  --enabled true --token <bot_token> --chat-id <chat_id>

# Send test notification (email | telegram | webhook)
cdt-pilot ctl notify test telegram

# View / clear logs (tab: action | heartbeat)
cdt-pilot ctl logs list --tab action --limit 50
cdt-pilot ctl logs clear
```

---

## End-to-End Headless Bootstrap Example

```bash
# 1. Initialize web admin password without touching existing accounts
sudo cdt-pilot ctl setup --generate

# 2. Harden polling interval to 60s and ensure continuous fuse + StopCharging
sudo cdt-pilot ctl config set --api-interval 60 --threshold 95 --shutdown-mode StopCharging --continuous-fuse true

# 3. Add two CDT accounts and refresh
sudo cdt-pilot ctl account add --ak LTAI_A --sk SECRET_A --region cn-hongkong --instance i-aaa --remark HK-1
sudo cdt-pilot ctl account add --ak LTAI_B --sk SECRET_B --region cn-hongkong --instance i-bbb --remark HK-2
sudo cdt-pilot ctl account refresh all

# 4. Create a relay pool and attach Cloudflare DDNS
sudo cdt-pilot ctl pool create --name HK-Relay --mode relay --members 1,2 --probe-port 443
sudo cdt-pilot ctl ddns add --name hk.example.com --zone <zone_id> --token <cf_token> --target pool:1
```
