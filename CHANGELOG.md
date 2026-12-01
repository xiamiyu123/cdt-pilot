# Changelog

All notable changes to **CDT-Pilot** are documented in this file.

CDT-Pilot is an enhanced fork based on [`wang4386/CDT-Monitor`](https://github.com/wang4386/CDT-Monitor) (`v2.0.11`). See [`NOTICE.md`](NOTICE.md) for upstream credits and licenses.

---

## [v2.1.0] - 2026-12-01

First official **CDT-Pilot** release, uniting CDT monitoring, multi-account traffic pool orchestration, Cloudflare DDNS cutover, Komari native plugin integration, and a full CLI control plane in a single Go + SQLite binary.

### Added

- **Multi-Account Traffic Pool Orchestration (`internal/pool/`, `internal/pilot/`)**
  - **`relay` (接力耗尽)**: Keeps a single active node online and fails over automatically when CDT usage crosses threshold, consecutive start failures hit limit (default 3), or the active instance disappears (`StatusAbsent`).
  - **`balance` (流量均衡)**: Evaluates lowest-used pool members every `1 / 3 / 6 / 12 / 24h` and switches when usage delta exceeds the configured threshold (GB).
  - **`shift` (联合换班)**: Supports `daily` (hour-based) and `monthly` (day-based) shift rotation across China and International Aliyun accounts.
  - **Atomic Cutover & Global Fuse**: Executes `StartInstance(next)` -> verify `Running` + public IP -> optional TCP probe -> update Cloudflare DDNS -> `StopInstance(previous)`; triggers global pool fuse when all members exceed quota and recovers automatically when monthly quota resets.
- **Cloudflare DDNS Auto-Cutover (`internal/ddns/`)**
  - Supports `A` (IPv4) and `AAAA` (IPv6) records targeting either a standalone account or a traffic pool.
  - Supports configurable TTL, Cloudflare proxy toggle (`proxied`), optional pre-cutover TCP readiness probing (`probe_port`), and AES-256-GCM encryption at rest for Cloudflare API Tokens.
- **Komari v1.6+ Native Plugin (`komari-plugin/`, `internal/komari/`)**
  - Seamless Admin sidebar integration via `type: "redirect"` (`/api/plugin/cdt-pilot/`) with loopback `X-Plugin-Token` SSO and relative `./assets/` loading.
  - Syncs official Aliyun CDT traffic usage (and optional monthly outbound limit) into Komari nodes via `POST /api/admin/client/:uuid/traffic/calibrate` and `/traffic/config` (with explicit version error hints on Komari `1.6.2`, where calibration requires Komari Snapshot/v1.7+).
- **Full CLI Control Plane (`cdt-pilot ctl`, `internal/ctl/`)**
  - Manage `status`, `setup`/`init`, `config`, `account`, `pool`, `ddns`, `komari`, `notify`, and `logs` directly from the terminal with `--json` support.
  - Headless first-time initialization via `cdt-pilot ctl setup` (`--password`, `--password-stdin`, or `--generate`) and uninitialized hint on `ctl status`.
- **Interactive Pool / DDNS / Komari Console (`web/src/PilotModal.tsx`)**
  - Native modal drawers aligned with the CDT-Monitor dashboard theme, including automatic daily shift hour distribution and validation.

### Security & Hardening

- **Anti-Overrun & Billing Safety**:
  - Default API poll interval shortened from `600s` to **`60s`** to prevent high-bandwidth overruns between polling cycles.
  - Default shutdown mode set to **`StopCharging`** with conservative decimal GB accounting (`bytes / 1e9`).
  - Enabled **`continuous_fuse` (`true`)** by default so throttled/over-quota instances accidentally started again are stopped on the next check.
  - Never calls Aliyun `RunInstances` automatically.
- **Non-Destructive Initial Setup (`internal/store/config.go`)**:
  - Submitting web `Setup` (`POST /api/v1/setup`) now preserves pre-existing CLI accounts (`preserveExisting`) and inserts default settings only when absent (`ON CONFLICT DO NOTHING`).
- **Failover & Pool State Machine Hardening (`internal/pool/engine.go`, `internal/pilot/service.go`)**:
  - Forces `hard_stop` on an exhausted active instance when no healthy failover candidate is available.
  - Introduces `PartialDNSError` so a healthy replacement VM is kept running (instead of shut down) if at least one DNS record has already switched before a later record fails.
  - Validates all required `IPv4`/`IPv6` addresses before writing any DNS record, and skips unpolled accounts (`TrafficKnown == false`) as failover candidates.
  - Enforces per-candidate timeout budget (`90s`) and uses a fresh cleanup context so stopped candidates never leak due to deadline expiration.
  - Reconciles lingering running standbys on healthy ticks when `stop_standby=true`, cancels in-flight pool evaluations on pool disable/delete, and preserves scheduler runtime fields on pool edits.
- **Auth & Proxy Hardening**:
  - CLI auto-loads `CDT_PLUGIN_TOKEN` only for loopback URLs when `--api-key` is not explicitly specified, and refuses cross-origin credential forwarding on HTTP redirects.
  - Komari plugin gateway returns HTTP `503` guidance when `pluginToken` is unconfigured and preserves multi-cookie headers.
  - Proxy header trust restricted to loopback and explicit `CDT_TRUSTED_PROXIES`.

### CI / Packaging

- Upgraded GitHub Actions for `xiamiyu123/cdt-pilot`:
  - Multi-OS/arch release archives (`linux/amd64`, `linux/arm64`, `linux/armv7`, `windows/amd64`, `windows/arm64`, `darwin/amd64`, `darwin/arm64`), `cdt-pilot-komari-plugin_v2.1.0.zip`, and `SHA256SUMS`.
  - Multi-arch GHCR container image `ghcr.io/xiamiyu123/cdt-pilot` (`linux/amd64`, `linux/arm64`).
