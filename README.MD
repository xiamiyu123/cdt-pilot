# CDT-Pilot

> **基于 [`wang4386/CDT-Monitor`](https://github.com/wang4386/CDT-Monitor) 的开源增强分支（MIT License）**  
> 在完整保留独立 Go 单二进制面板的基础上，新增 **多账号流量池自动轮替（接力耗尽 / 流量均衡 / 联合换班）**、**Cloudflare DDNS 自动切流（含可选 TCP 探活）**、**防超额安全加固** 以及 **Komari v1.6+ 原生融合插件**。
>
> 开源版权与上游致谢详见 [`NOTICE.md`](NOTICE.md)（融合借鉴了 `CDT-Monitor`、`BeacherZ/cdt-management` 与 `komari-monitor/komari`）。  
> **文档导航**：[`使用与部署指南`](docs/usage-guide.md) · [`CLI 控制面文档`](docs/cli.md) · [`更新日志 (CHANGELOG)`](CHANGELOG.md) · [`架构分析`](docs/architecture-analysis.md)

## CDT-Pilot 新增核心特性

1. **多账号流量池编排（接力 / 均衡 / 换班）**
   - **接力耗尽（`relay`）**：同一时刻仅保留 1 台在线，平时不频繁切 IP，当班机触达流量阈值或抢占式连续拉起失败（默认 3 次）时自动无缝切换至下一位成员。
   - **流量均衡（`balance`）**：按整点周期（`1 / 3 / 6 / 12 / 24h`）比对全组累计流量，当班比最低用量成员超出差值阈值时自动切流，让多账号 200GB 免费额度同步消耗。
   - **联合换班（`shift`）**：支持「一天一轮（按工时）」与「一月一轮（按天数）」排班自动交接；支持中国站与国际站账号混编。
   - **统一原子交接 & 全局熔断**：严格按 `StartInstance(接替机) → 确认 Running + 公网 IP → 可选 TCP 端口探活 → 更新 Cloudflare DDNS → StopInstance(旧机)` 顺序执行；全组超限时自动全局停机熔断，月初流量重置后自动恢复。
2. **Cloudflare DDNS 自动切流**
   - 支持 `A`（IPv4）与 `AAAA`（IPv6），支持将多条域名记录绑定到单个实例或流量池。
   - 支持自定义 TTL、`proxied` 开关与**切流前 TCP 端口就绪探活**；Cloudflare API Token 使用 AES-256-GCM 加密落盘，绝不回传明文。
3. **防超额与接口安全加固**
   - 流量计量采用保守的**十进制 GB（`bytes / 1e9`）**，默认停机模式为 **`StopCharging`（节省停机）**。
   - 新增可开关的**持续熔断保护（`continuous_fuse`，默认开启）**：超限后若误操作开机，巡检会自动再次停机，杜绝意外扣费。
   - 抢占式实例仅做 `StartInstance` 拉起与池内故障转移，**绝不自动调用 `RunInstances` 购买或重建实例**。
   - 严格要求 Argon2id 密码哈希（移除明文回退）；仅信任回环地址或 `CDT_TRUSTED_PROXIES` 显式配置的代理转发头。
4. **Komari v1.6+ 原生融合插件（`komari-plugin/`）**
   - **独立面板优先 + Komari 无缝联动**：既可作为独立 HTTPS 控制台（如 `https://cdt.example.com`）运行，也可通过原生插件挂载到 Komari Admin 侧边栏（`X-Plugin-Token` 回环免二次登录）。
   - **公开状态页 100% 原生视觉**：不向 Komari 公开页面注入外来 HTML，而是调用 Komari 原生 `admin:calibrateClientTraffic`（及可选月限额同步），用阿里云 CDT 官方精确流量校准绑定节点的原生流量进度条。
5. **完整命令行控制面（`cdt-pilot ctl`）**
   - 自动读取本机 `/etc/cdt-pilot.env`（或通过 `--url` / `--token` / `--api-key` 远程连接），支持 `--json` 输出与无头首次初始化；完整命令手册见 [`docs/cli.md`](docs/cli.md)：
     ```bash
     cdt-pilot ctl setup status && cdt-pilot ctl setup --generate
     cdt-pilot ctl status
     cdt-pilot ctl config set --api-interval 60 --threshold 95 --continuous-fuse true --shutdown-mode StopCharging
     cdt-pilot ctl account add --ak LTAIxxx --sk xxx --region cn-hongkong --instance i-xxx --remark HK-1
     cdt-pilot ctl account start 1 && cdt-pilot ctl account refresh all
     cdt-pilot ctl pool create --name HK-Pool --mode relay --members 1,2 --probe-port 443
     cdt-pilot ctl ddns add --name hk.example.com --zone <zone_id> --token <cf_token> --target pool:1
     cdt-pilot ctl komari config --url http://127.0.0.1:25774 --api-key <key> --enabled true
     cdt-pilot ctl komari bind --account 1 --node <uuid> && cdt-pilot ctl komari sync
     cdt-pilot ctl notify email --enabled true --host smtp.163.com --port 465 --to a@b.com --user u --pass p --security ssl
     cdt-pilot ctl logs list --tab action --limit 30
     ```

### 快速构建与测试

```bash
# 运行四层完整测试（Go -race 单测 + Komari 插件契约/运行测试 + 前端构建 + arm64/amd64 交叉编译）
./scripts/test-all.sh
```

构建产物位于 `dist/`：
- `dist/cdt-pilot-linux-arm64` / `dist/cdt-pilot-linux-amd64`：自包含单二进制（内嵌前端与纯 Go SQLite）
- `dist/cdt-pilot-komari-plugin.zip`：Komari 原生插件包（解压至 `/opt/komari/data/plugin/cdt-pilot/` 或在 Komari 后台上传安装）

### 借鉴与致谢（Acknowledgements）

本项目采用 **MIT License** 开源，以下游 Fork 形态站在以下优秀开源项目（均为 MIT 协议）的肩膀上构建，完整版权声明见 [`NOTICE.md`](NOTICE.md)：

- [**wang4386/CDT-Monitor**](https://github.com/wang4386/CDT-Monitor)：本项目直接基于其 Go + SQLite + React 单二进制底座与完整提交历史演进，复用其阿里云无 SDK OpenAPI 签名、AES-256-GCM 凭据加密、历史流量图表、账单缓存与异步通知队列。
- [**BeacherZ/cdt-management**](https://github.com/BeacherZ/cdt-management)：多账号流量池调度设计（接力耗尽、整点差值流量均衡、按时/按天联合换班、先起后停原子交接、连续失败故障转移、全局熔断与 Cloudflare DDNS 联动）深度参考自其 `v1.8.6` 实战规则。
- [**komari-monitor/komari**](https://github.com/komari-monitor/komari)：原生插件规范（`komari-plugin.json`、`server.route`、`pages`）与官方流量条校准接口（`admin:calibrateClientTraffic`）对接目标。

### 跟进上游 `CDT-Monitor` 更新

本仓库保留完整上游 Git 历史并将新增逻辑隔离在 `internal/pool/`、`internal/ddns/`、`internal/komari/`、`internal/pilot/`、`komari-plugin/` 与 `web/src/PilotModal.tsx` 中，可直接拉取上游更新：

```bash
git remote add upstream https://github.com/wang4386/CDT-Monitor.git
git fetch upstream && git merge upstream/main
```

---

## 原版 CDT Monitor 基础能力与部署说明

CDT Monitor 是一个用于阿里云 CDT 流量监控、ECS 实例自动化控制和费用观察的轻量级单机控制台。HTTP 服务、定时调度器、并发 Worker、SQLite、API 和前端静态资源全部集成在一个 Go 进程中，适合通过 Docker 或独立二进制快速部署。

> 目标平台：Linux / Windows / macOS，amd64 / arm64
> 数据库：SQLite WAL，不需要 MySQL 或 Redis

## 功能

- 多阿里云账号、地域和 ECS 实例集中管理。
- CDT 国内/海外流量分类聚合与用量历史图表。
- 可配置流量阈值，支持“停机并通知”和“仅通知”。
- 普通停机 `KeepCharging` 和节省停机 `StopCharging`。
- 每日定时开关机，任务延迟或进程重启后提供短窗口补偿。
- 抢占式实例保活，阈值熔断优先于保活。
- Web 控制台手动开机、关机和刷新。
- SMTP、Telegram Bot、自定义 Webhook 通知；Telegram 支持自定义反代和 SOCKS5。
- 中国站和国际站 BSS 端点、CNY/USD 账单与余额缓存。
- 首次安装向导、管理员 Session、登录限速、CSRF 防护。
- AES-GCM 加密 AccessKey Secret 与通知凭据，管理员密码使用 Argon2id。
- 带 scope、可撤销的 API Key，供 Android、iOS 和桌面小组件使用。
- 自动清理日志/统计，健康检查和 JSON 容器日志。
- 原 PHP SQLite 数据库可原地升级；启动前请先备份 `data/data.sqlite`。
- 日报推送，精准掌握每台实例流量消耗情况
## 截图
| ![https://assets.qninq.cn/qning/Mj50xXuE.webp](https://assets.qninq.cn/qning/Mj50xXuE.webp) | ![https://assets.qninq.cn/qning/049BVuDm.webp](https://assets.qninq.cn/qning/049BVuDm.webp) | ![https://assets.qninq.cn/qning/vPQwvG0F.webp](https://assets.qninq.cn/qning/vPQwvG0F.webp) |
|---|---|---|
| ![https://assets.qninq.cn/qning/RPDnZGFl.webp](https://assets.qninq.cn/qning/RPDnZGFl.webp) | ![https://assets.qninq.cn/qning/kWxAPeC8.webp](https://assets.qninq.cn/qning/kWxAPeC8.webp) | ![https://assets.qninq.cn/qning/H6o7uCzG.webp](https://assets.qninq.cn/qning/H6o7uCzG.webp) |

## 架构

```text
浏览器 / 小组件
       │
       ▼
Go HTTP API ──► SQLite WAL 状态快照
       │
       ├──► 内置调度器 ──► 持久化 Job ──► Worker Pool ──► 阿里云 RPC
       │                                      │
       └──► 管理操作                           └──► Notification Outbox
                                                        │
                                             SMTP / Telegram / Webhook
```

状态查询只读取 SQLite 快照，不在页面请求内等待阿里云 API。刷新和控制返回 `202 + job_id`，由后台 Worker 执行。调度租约和动作事件键用于防止任务重叠、重复开关机和重复阈值通知。

更完整的现状与技术决策见 [架构分析](docs/architecture-analysis.md)。

## Docker 安装

### Docker Compose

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
    volumes:
      - cdt-data:/data

volumes:
  cdt-data:
```

启动：

```bash
docker compose up -d
docker compose logs -f cdt-pilot
```

浏览器访问 `http://服务器地址:43210`，首次访问会进入安全安装向导（详情见 [`docs/usage-guide.md`](docs/usage-guide.md)）。

### Docker CLI

```bash
docker run -d \
  --name cdt-pilot \
  --restart unless-stopped \
  -p 43210:8080 \
  -v cdt-data:/data \
  ghcr.io/xiamiyu123/cdt-pilot:latest
```

运行镜像使用非 root 用户和 `scratch` 基础层，不包含 Nginx、PHP-FPM、Cron、shell 或包管理器。HTTPS 请求所需的 CA 证书会单独复制进镜像。

## 二进制安装

从 [GitHub Releases](https://github.com/xiamiyu123/cdt-pilot/releases) 下载对应平台压缩包，解压后运行：

```bash
./cdt-pilot serve --data ./data --listen :8080
```

Windows：

```powershell
.\cdt-pilot.exe serve --data .\data --listen :8080
```

支持的命令：

| 命令 | 用途 |
| --- | --- |
| `serve` | 启动 Web、调度器和 Worker，默认命令 |
| `ctl` | 命令行控制面（账号/号池/DDNS/Komari/初始化等，详见 [`docs/cli.md`](docs/cli.md)） |
| `run-once` | 创建一轮监控任务并等待执行结束 |
| `migrate` | 执行数据库迁移并退出 |
| `version` | 输出版本、Commit 和平台 |
| `healthcheck` | 请求本机 `/healthz`，供容器健康检查使用 |

环境变量：

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CDT_DATA_DIR` | `./data` | SQLite 和 `master.key` 所在目录 |
| `CDT_LISTEN` | `:8080` | HTTP 监听地址 |
| `CDT_WORKERS` | `4` | 后台任务并发数 |
| `CDT_PLUGIN_TOKEN` | 空 | 回环免登录密钥（供 Komari 插件与本机 `ctl` 使用） |
| `CDT_TRUSTED_PROXIES` | 空（仅信任回环） | 显式信任的反向代理 IP/CIDR 列表（用于解析转发头） |
| `TZ` | 系统时区 | 容器环境时区；业务时区以控制台设置为准 |

## 从 PHP 版本升级

1. 停止旧容器或 PHP Cron，避免两个版本同时执行自动化任务。
2. 完整备份旧 `data/`，尤其是 `data/data.sqlite`。
3. 将同一数据目录挂载到新版 `/data`。
4. 启动新版。程序会补齐 schema，并自动把旧明文 AccessKey Secret、SMTP 密码、Telegram Token 和 Webhook Headers 加密。
5. 使用原管理员密码登录；首次成功登录会把旧明文管理员密码升级为 Argon2id。
6. 检查实例、历史流量、账单、定时计划和通知配置。
7. 创建具有 `cron:run` scope 的专用 API Key，再替换旧的 URL Cron。

新版不会重排账号或日志自增 ID。账号主键保持稳定，历史统计不会因为保存配置而重新绑定。

> `data/master.key` 是解密凭据的必要文件，必须与 SQLite 一起备份。丢失该文件后无法恢复已加密 Secret。

## API Key 与小组件 API

在“设置 → API Key”中创建 Key。Token 只显示一次，数据库只保存 SHA-256 哈希。

权限：

| Scope | 能力 |
| --- | --- |
| `widget:read` | 读取小组件摘要、状态与历史 |
| `instance:control` | 手动刷新、开机和关机 |
| `cron:run` | 调用兼容 URL Cron |

请求示例：

```bash
curl -H "Authorization: Bearer cdt_xxx" \
  http://127.0.0.1:8080/api/v1/widget/summary
```

```bash
curl -X POST \
  -H "Authorization: Bearer cdt_xxx" \
  http://127.0.0.1:8080/api/v1/accounts/1/actions/start
```

主要接口：

```text
GET  /api/v1/widget/summary
GET  /api/v1/status
GET  /api/v1/accounts/{id}/history
POST /api/v1/accounts/{id}/refresh
POST /api/v1/accounts/{id}/actions/start
POST /api/v1/accounts/{id}/actions/stop
GET  /api/v1/jobs/{job_id}
GET  /healthz
GET  /readyz
```

兼容 URL Cron：

```text
GET /monitor.php?key=<具有 cron:run scope 的 API Key>
```

不再支持把管理员密码放在 URL 中。

### Android 桌面小组件

仓库中的 [`android-widget`](android-widget/README.md) 是基于 `/api/v1/widget/summary` 的 Android 小组件原型，源码暂时随主项目保存，供后续研究和完善。当前不作为正式稳定客户端发布。

## 相关链接

- 项目主页：[GitHub](https://github.com/wang4386/CDT-Monitor)
- 作者博客：[qninq.cn](https://qninq.cn)
- 技术社区：[NodeSeek](https://www.nodeseek.com/) · [Linux.do](https://linux.do/)

## 本地开发

要求 Go 1.24 和 Node.js 22：

```bash
cd web
npm ci
npm run build
cd ..
go test ./...
go run ./cmd/cdt-monitor serve --data ./tmp-data
```

开发前端时可以使用 `npm run dev`，API 请求需要由 Vite 代理或使用同源构建产物测试。

生产构建：

```bash
cd web && npm ci && npm run build && cd ..
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o cdt-monitor ./cmd/cdt-monitor
```

## GitHub Actions

| Workflow | 触发条件 | 输出 |
| --- | --- | --- |
| `CI` | `dev`/`main` push、PR、手动 | 前端构建、Komari 插件契约测试、Go race test、vet、Linux 双架构编译 |
| `Automatic Release` | 手动 `workflow_dispatch` | 计算版本号或指定 Tag、创建注释 Tag 并联动发布二进制与容器镜像 |
| `Release Binaries` | `v*.*.*` tag、自动发布或手动 | 7 平台二进制归档、`cdt-pilot-komari-plugin` 压缩包、`SHA256SUMS` 与 GitHub Release |
| `Container Images` | `dev`/tag 或手动 | 发布 GHCR 多架构镜像（`linux/amd64`、`linux/arm64`） |
| `Android Widget` | `android-widget/` 变更或手动 | Android 原型 APK/AAB workflow artifact |

镜像标签：

- `dev` 分支：`ghcr.io/xiamiyu123/cdt-pilot:dev`
- Release：`ghcr.io/xiamiyu123/cdt-pilot:latest`、`v2.x.x`、`2.x.x` 与 `2.x` 标签

## 安全建议

- 公网部署必须在反向代理或网关层启用 HTTPS。
- 阿里云 RAM 用户只授予 CDT 查询、ECS 查询/启停和可选 BSS 查询所需的最小权限。
- IPv6 采集会先请求 `DescribeInstances` 的主网卡扩展字段；未返回地址时，按实例 ID 调用 `DescribeNetworkInterfaces` 查询主、副网卡。旧 RAM 策略需补充 `ecs:DescribeNetworkInterfaces` 读取权限，并授权对应 ENI 资源（[官方授权说明](https://help.aliyun.com/zh/ecs/developer-reference/api-ecs-2014-05-26-describenetworkinterfaces)）。补查及分页最多等待 3 秒；权限不足或超时会记录警告，保留上次 IPv6，仍正常更新实例状态和 IPv4。成功查询确认无地址时才清除旧 IPv6。
- 小组件只使用 `widget:read` Key；不要把 `instance:control` Key 放入公开脚本。
- 定期撤销不再使用的 Key，并备份整个数据目录。
- 不要把 `data/`、日志或 API Token 提交到 Git。

## License

[MIT](LICENSE)
