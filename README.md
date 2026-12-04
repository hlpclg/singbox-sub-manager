# singbox-sub-manager

一键部署 sing-box Hysteria2 与独立 VLESS Reality 节点，并生成统一的 FlClash 与 Shadowrocket 订阅。

> Deploy sing-box Hysteria2 & VLESS Reality nodes and generate unified FlClash & Shadowrocket subscriptions.

## 功能

- 一键部署纯订阅中心（Caddy + 域名证书 + 随机订阅路径 + `proxyctl` + `proxyctl-monitor.timer`）
- 通过 `proxyctl node service` 独立部署 VLESS Reality 与 Hysteria2 节点（均支持与订阅中心同机共存；Reality 需非 TCP 80/443，Hysteria2 使用 UDP）
- 自动生成 FlClash/Mihomo 配置与 Shadowrocket 订阅，支持多节点合并
- 自动保留已有订阅 token 与 `nodes.conf`
- 安装时自动修复旧版 Caddy APT source 与签名 key
- 自动启用 BBR
- 自动配置适合 macOS FlClash TUN 的规则
- 优先代理 Google Play、Google、OpenAI、Claude、GitHub、YouTube 等服务
- 国内域名、私有网络和 Apple 中国服务默认直连
- 组件化健康检查（`proxyctl health`）与按组件动态自愈（`proxyctl monitor`）
- 一条命令备份纯订阅中心状态，恢复失败时按恢复前映像自动回滚
- 升级 `proxyctl` 失败时自动回滚二进制、校验文件和配置

## 当前支持的系统

正式支持：

| 系统 | 版本 | 状态 |
|---|---:|---|
| Ubuntu | 22.04 LTS | 支持 |
| Ubuntu | 24.04 LTS | 支持 |
| Ubuntu | 26.04 LTS（含 26.04.1） | 支持 |
| Debian | 12 | 支持 |

当前版本使用 `apt` 安装依赖，因此暂不支持直接运行在以下系统：

- CentOS
- Rocky Linux
- AlmaLinux
- Fedora
- Amazon Linux
- Arch Linux

后续版本计划增加 Rocky Linux 9、AlmaLinux 9 和 Amazon Linux 2023。

## 适用客户端

- FlClash
- Mihomo Party
- Clash Verge Rev
- Shadowrocket
- 其他兼容 Mihomo Hysteria2 配置或 Hysteria2 URI 的客户端

## 架构

订阅中心只负责订阅下发（纯订阅中心，不捆绑旧版 `sing-box.service`）：

```text
Caddy
├── HTTPS / TCP 443 (/.well-known/proxyctl-health)
├── clash.yaml
└── sr.txt
```

所有代理节点（独立 VLESS Reality / Hysteria2 节点）由 `proxyctl node service` 独立管理，可部署在独立节点机或与订阅中心同机共存（Reality 须用非 TCP 80/443，Hysteria2 使用 UDP），再统一合并到同一个订阅：

```text
Node-1 ─┐
Node-2 ─┼──> 统一 clash.yaml / sr.txt
Node-3 ─┘
```

## 部署前准备

需要准备：

1. 一台 Ubuntu 22.04、24.04、26.04 或 Debian 12 服务器
2. 一个已经解析到服务器公网 IP 的域名
3. root 权限或可使用 `sudo` 的用户
4. AWS、Oracle Cloud 或其他云平台安全组已放行相应端口

### 必须开放的端口

| 协议 | 端口 | 用途 |
|---|---:|---|
| TCP | 80 | Let's Encrypt 验证 |
| TCP | 443 | 订阅中心 HTTPS 与 `/.well-known/proxyctl-health` 探测 |
| TCP（可选） | 非 80/443（推荐 `8443`） | 同机部署独立 VLESS Reality 节点（由 `proxyctl node service` 管理） |
| UDP（可选） | 任意（默认 `443` 或自定义如 `8443`） | 部署独立 Hysteria2 节点（`proxyctl node service install --type hysteria2`） |

> **纯订阅中心说明**：`install-proxy.sh` 默认且仅安装纯订阅中心（Caddy + 域名证书 + 订阅目录 + token + `proxyctl` + `proxyctl-monitor.timer`，不再捆绑安装旧版 `sing-box.service` 与自签 Hysteria2）。新装空中心后使用 `sudo proxyctl node add --publish ...` 添加并发布首个节点即可完成闭环；首次发布前 `proxyctl health` 对未生成的订阅文件返回 `WARN`（`code: "uninitialized_subscription"`），`install-proxy.sh update` 允许该状态正常更新。
>
> **旧订阅中心一次性迁移**：若主机仍残留旧版 `/etc/sing-box/config.json` 或 `sing-box.service`，`install-proxy.sh install/update` 会拒绝执行；先运行：
> ```bash
> sudo systemctl disable --now sing-box && sudo rm -f /etc/systemd/system/sing-box.service /etc/sing-box/config.json && sudo systemctl daemon-reload
> ```
> 再重新运行 `sudo ./install-proxy.sh <domain> [email]` 刷新 Caddyfile（补齐 `/.well-known/proxyctl-health`）与 `install.json`（写入 `"mode": "center"`），原有 token 与 `nodes.conf` 自动保留。

AWS EC2 用户需要同时检查：

- EC2 Security Group
- 系统防火墙
- 域名 DNS 解析
- Elastic IP 或公网 IP 是否正确

## 四步部署主流程

### 第一步：安装订阅中心并完成迁移

在作为订阅中心的服务器上执行：

```bash
curl -fsSL https://raw.githubusercontent.com/hlpclg/singbox-sub-manager/main/install-proxy.sh \
  -o install-proxy.sh

chmod +x install-proxy.sh

sudo ./install-proxy.sh sub.example.com admin@example.com
```

新装的纯订阅中心会自动初始化分节格式空文件 `/etc/singbox-sub-manager/nodes.conf`（`# schema-version: 2`），无需手动迁移；安装完成后直接使用 `sudo proxyctl node add --publish ...` 添加并发布首个节点即可（老版本遗留的 legacy `nodes.conf` 仍可用 `sudo proxyctl node migrate` 转换）。

### 第二步：在独立节点机安装 VLESS Reality 服务

在独立的节点机（Debian 12、Ubuntu 22.04/24.04/26.04）上执行两步首次安装：

```bash
curl -fsSLO https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.11.0/bootstrap-node.sh
sudo bash bootstrap-node.sh
```

脚本安装校验 `proxyctl` 后会自动进入菜单；也可直接执行带参命令：

```bash
# VLESS Reality 节点（默认）
sudo proxyctl node service install --name 'My-Reality' --server '节点公网IP' --port 443 --sni 'www.microsoft.com'

# 独立 Hysteria2 节点（UDP + 自签 TLS 证书）
sudo proxyctl node service install --type hysteria2 --name 'My-Hy2' --server '节点公网IP' --port 443 --sni 'hy2.example.com'
```

安装成功后，终端 stdout 会输出一条可直接粘贴的推荐注册命令。

> 同机部署提示：若服务器数量有限，也可以在订阅中心本机部署非 80/443 端口的 VLESS Reality 服务（TCP 80/443 由订阅中心 Caddy 独占）：通过 `sudo proxyctl node` 交互菜单安装时默认端口为 `8443`；通过 CLI 执行 `sudo proxyctl node service install` 时默认 `--port` 仍为 `443`，同机部署须显式指定非 80/443 端口（例如 `--port 8443`）。若本机存在历史 80/443 Reality 实例，订阅中心上禁止直接 `reinstall`，须先 `uninstall --purge` 后改用非 80/443 端口重新安装。安装后可直接在订阅中心本机执行输出的注册命令。

### 第三步：在订阅中心粘贴推荐命令

复制节点机安装成功时输出的命令，在订阅中心粘贴执行：

```bash
sudo proxyctl node add --publish --min-version v0.10.0 --type vless-reality --server '<server>' --port '443' --uuid '<uuid>' --public-key '<pubkey>' --short-id '<short_id>' --sni 'www.microsoft.com' --name 'My-Reality'
```

订阅中心将在单一事务中原子更新节点并自动完成本地 Caddy HTTPS 验证与发布。

### 第四步：在客户端导入并使用订阅

订阅地址格式为：

```text
FlClash:      https://sub.example.com/<token>/clash.yaml
Shadowrocket: https://sub.example.com/<token>/sr.txt
```

在客户端（FlClash、Shadowrocket 等）添加上述链接并更新订阅，选择对应节点即可使用。订阅 token 保存在订阅中心的 `/var/lib/singbox-sub-manager/token`，重复运行安装脚本不会改变。FlClash/Shadowrocket 的使用要点、旧版节点管理与 `merge-nodes.sh` 见 [docs/cli-reference.md](docs/cli-reference.md)。

## 日常管理入口（交互菜单）

无论在订阅中心还是独立节点机，日常管理统一只需运行：

```bash
sudo proxyctl node
```

终端会自动感知当前主机角色（订阅中心 / 节点机），提供对应的增删改查、服务重装、卸载及订阅重新发布选项。

高级 CLI 参数及自动化调用详见 [docs/cli-reference.md](docs/cli-reference.md)；独立节点生命周期详见 [docs/reality-node.md](docs/reality-node.md)；升级与回滚详见 [docs/upgrade.md](docs/upgrade.md)；故障处理详见 [docs/troubleshooting.md](docs/troubleshooting.md)。

## 节点机升级（bootstrap-node.sh --upgrade，v0.10 起）

节点机升级 `proxyctl` 只有这一个入口，**不要**在节点机上运行 `install-proxy.sh update`。先下载目标版本 Release 里的 `bootstrap-node.sh`（脚本内置的版本就是目标版本），再升级：

```bash
curl -fsSLO https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.11.0/bootstrap-node.sh
```

```bash
sudo bash bootstrap-node.sh --upgrade
```

`--upgrade` 必须是唯一参数，只在“订阅中心=否”的主机上运行。本版本没有回滚命令；完整的顺序、兼容检查、旧副本、退出码和人工回退步骤见 [docs/reality-node.md](docs/reality-node.md) 的“升级”一节，与订阅中心升级的区别见 [docs/upgrade.md](docs/upgrade.md)。

## 健康检查（proxyctl health）

v0.4 起提供订阅中心本机健康检查（只读），帮助及时发现服务、配置、文件或网络层面的故障。

### 检查命令

```bash
# 默认文本输出
proxyctl health

# 查看耗时等详细诊断信息
proxyctl health --verbose

# 机器可读 JSON 输出（适合监控/告警接入）
proxyctl health --json

# 显式指定域名进行检查
proxyctl health --domain sub.example.com
```

### 检查项（按本机组件动态编排）

- **订阅中心组件（`role != StatusNo`）**：
  1. **role.center**（仅在 `StatusUncertain` 时输出 `FAIL`，逐项列出缺失/损坏项）
  2. **caddy service**（`service.caddy`）：systemd 服务 active 状态
  3. **TCP 443**（`port.tcp443`）：本地 Loopback 建连验证
  4. **TCP 80**（`port.tcp80`）：本地 Loopback 建连验证
  5. **caddy config**（`config.caddy`）：Caddyfile 合法性校验
  6. **subscription token**（`subscription.token`）：验证 token 文件与格式
  7. **caddy HTTPS health**（`https.caddy`）：通过本机 `127.0.0.1:443` 探测 `/.well-known/proxyctl-health`，要求 HTTP 200 且正文为 `ok`
  8. **clash.yaml**（`subscription.clash`）：验证生成订阅文件可读且非空（空中心首发前返回 `WARN` + `code: "uninitialized_subscription"`）
  9. **sr.txt**（`subscription.sr`）：验证生成订阅文件可读且非空（空中心首发前返回 `WARN` + `code: "uninitialized_subscription"`）
  10. **clash subscription**（`http.subscription`）：通过本机 Loopback HTTPS 访问订阅，要求 HTTP 200（空中心首发前 404 返回 `WARN` + `code: "uninitialized_subscription"`）
  11. **TLS certificate**（`tls.certificate`）：验证 SNI/主机名匹配及证书有效性
  12. **TLS expiry**（`tls.expiry`）：证书过期预警（少于 14 天则 WARN）
  13. **DNS**（`dns.resolve`）：解析当前配置域名，要求至少返回一个 IP
  14. **disk space**（`disk.space`）：检查订阅根目录所在分区空间（少于 500 MB 则 WARN）
- **独立 Reality 实例（非 `NotInstalled` 时追加）**：
  - `Installed`：`service.reality`、`port.reality`、`config.reality`；
  - `Inconsistent` / `UnfinishedTxn`：`instance.reality`（`FAIL`）；
  - 纯节点机（`role == StatusNo`）跳过订阅中心检查并保留 `disk.space`。

### 状态与退出码

- **HEALTHY (0)**: 全部检查 PASS
- **DEGRADED (2)**: 至少一个 WARN，无 FAIL
- **UNHEALTHY (1)**: 至少一个 FAIL
- **Error (3)**: 传参错误或内部运行异常

### 配置与只读声明

健康检查仅读取系统状态、发起本机连接并生成报告，**绝不会修改系统状态**，亦不会泄露敏感 Token 与密码信息。

检查运行所需的配置（如域名、订阅路径）按以下优先级推断：
1. 命令行传入的 `--domain`
2. `/etc/singbox-sub-manager/install.json` 状态文件
3. 从 `/etc/caddy/Caddyfile` 回退推导（兼容旧版安装）

### 远程节点探测说明

`proxyctl monitor` 每轮执行本机健康检查；首次运行及距离上次远程检查达到 30 分钟时，按优先级解析 `sing-box` 运行时（先本机有效 Reality manifest 私有 `sing-box`，再 `PATH` 中的 `sing-box`）对启用节点执行有界远程探测。纯订阅中心本机无可用 `sing-box` 时，`monitor` 跳过远程探测并记录 `remote_probe_skipped: "no_singbox_runtime"`（不影响退出码），`proxyctl health --remote` 输出 `WARN`（`code: "remote_probe_runtime_missing"`）。

`monitor` 不接受 `--remote` 或节点路径参数；远程检查由安装配置中的 `nodes.conf` 自动加载并按 30 分钟节流。需要临时指定节点文件或只运行远程检查时，使用 `proxyctl health --remote --nodes <path>`。

### 自动监控与恢复

安装脚本会启用 `proxyctl-monitor.timer`，按 5 分钟周期执行一次 `proxyctl monitor`。按本机实际组件动态编排受管服务（订阅中心监控 `caddy`，已安装独立 Reality 监控 `proxyctl-reality`）：只有触发检查连续失败达到阈值、持锁复查状态有效、配置校验通过且端口归属明确时才会重启对应服务；每次尝试进入 30 分钟冷却。`proxyctl-reality` 拿不到 `L3`、状态变更或端口归属预检失败时跳过本轮重启，不写恢复标记、冷却或递增失败计数。

管理员控制命令：

```bash
proxyctl monitor pause
proxyctl monitor resume
proxyctl monitor status
```

状态文件位于 `/var/lib/singbox-sub-manager/monitor-state.json`，暂停标记位于 `/var/lib/singbox-sub-manager/monitor-paused`。`monitor` 输出机器可读 JSON；退出码 0 表示最终健康，1 表示恢复失败，2 表示降级但未发生失败恢复，3 表示无法可靠决策。

`monitor` 与 `backup`、`restore` 共用同一把恢复锁：如果某一轮 `monitor` 恰好与 `proxyctl backup`（自 v0.10.0 起）或 `restore` 同时运行，那一轮会因为拿不到锁直接返回退出码 3，不会重试或等待；下一个 5 分钟周期会照常恢复正常。这不代表监控失效，只代表那一轮跳过了。

## 备份与恢复（proxyctl backup / restore）

`proxyctl backup` 把纯订阅中心持久化状态打包成一个可校验的 `.tar.gz` 归档：`/etc/singbox-sub-manager/` 整棵配置树、`/etc/caddy/Caddyfile`、订阅 token、monitor 状态与暂停标记（不再归档旧版 `/etc/sing-box/config.json`，也不触碰独立 Reality 实例资产）。不存在的路径记入归档清单的“跳过”而不是报错。

自 v0.10.0 起，`backup` 创建归档前会先获取与 `restore`、`monitor` 相同的恢复锁（v0.9 及更早版本不加锁）；这样打包时读到的状态与 `restore`/`monitor` 不会互相踩踏，但也意味着 `monitor` 一轮运行超过 30 秒时，`backup` 会等到锁释放或报错退出，不会静默用不一致的状态打包。

```bash
# 创建备份（默认写入 /var/lib/singbox-sub-manager/backups/，保留最近 10 份）
sudo proxyctl backup

# 保留份数改为 3；--keep 0 表示不清理
sudo proxyctl backup --keep 3

# 备份到指定路径（不参与自动命名和保留策略）
sudo proxyctl backup --out /root/before-upgrade.tar.gz

# 列出可用归档（时间倒序，含 proxyctl 版本和大小）
sudo proxyctl backup list
```

**归档包含私钥、订阅 token 和 Hysteria2 密码。** 归档文件权限为 `0600`、备份目录为 `0700`，但一旦复制到别处，保管责任就在你自己：按与服务器同等的安全级别存放，不要放进对象存储公开桶、聊天工具或代码仓库。

保留策略只删除本工具按 `backup-YYYYMMDDTHHMMSSZ[-N].tar.gz` 命名生成的归档，你自己放进备份目录的其他文件不受影响。

### 恢复

```bash
# 先看会改动什么：不加锁、不写盘、不重启
sudo proxyctl restore /var/lib/singbox-sub-manager/backups/backup-20260909T100000Z.tar.gz --dry-run

# 实际恢复：恢复文件 → 重启受影响服务 → 健康复检
sudo proxyctl restore /var/lib/singbox-sub-manager/backups/backup-20260909T100000Z.tar.gz

# 只恢复文件，不重启任何服务（需要你自行重启才会生效）
sudo proxyctl restore /path/backup.tar.gz --no-restart
```

恢复流程是一个事务：先获取与 monitor 相同的恢复锁，再校验归档（校验和、路径安全、清单与内容一致，以及纯订阅中心三项规则：不得含旧版 `etc/sing-box/config.json`、必须含 `"mode": "center"` 的 `install.json`、必须含 `/.well-known/proxyctl-health` 的 `Caddyfile`，不满足任一项即返回退出码 3 且零写入），创建“恢复前映像”（逐字节记录每个目标文件的内容、权限和属主），然后写入。归档中命中 `caddy` 配置的路径会触发 `caddy` 服务重启并复用 monitor 的健康复检口径。

复检失败时会自动回滚：按恢复前映像逐字节还原原文件的内容、权限和属主，并删除本次新建的文件，然后再次重启复检。回滚成功退出码为 4；回滚本身失败退出码为 5，此时命令会列出处于不确定状态的路径并保留映像目录供人工恢复。

monitor 正在运行并持有恢复锁时，`restore` 会在有界等待后明确报错，提示稍后重试或先执行 `proxyctl monitor pause`，不会无限等待，也不会绕过锁。

`restore` 持锁遵循 `L1 -> L2 -> L3`（`--dry-run` 保持只读不取锁），并在持锁后无条件执行发布事务保护（若存在 `/var/lib/singbox-sub-manager/publish` 或墓碑即拒绝并返回 1，提示先运行 `proxyctl node publish --recover`，即使本机无 Reality 实例），再按本机 Reality 实例状态判定：若存在未完成 Reality 事务/墓碑、不一致残缺资产，或监听端口为 `80`/`443`（或不可读）的实例，一律拒绝不做修改；合法的非 80/443 Reality 实例允许共存。`install-proxy.sh install` 执行同样的发布事务保护与按状态/端口反向守卫；`install-proxy.sh update` 与 `rollback` 则要求订阅中心角色为有效（纯节点机或不确定角色拒绝）且无遗留发布事务。

### 恢复对 monitor 的影响

`monitor-state.json` 和 `monitor-paused` 属于备份范围，恢复时按归档中的存在性精确还原：

- 归档在 monitor 暂停期间创建，恢复后 monitor 仍然是暂停的，需要执行 `proxyctl monitor resume` 才会重新生效。
- 归档中没有暂停标记，则恢复会删除当前的暂停标记。
- 状态文件按归档还原，失败计数会一并回退到备份时刻。

`restore` 不会自行启动或恢复 monitor，命令输出会明确说明本次恢复对 monitor 的影响。

### 锁顺序与并发保护

所有写路径统一遵循 `L1`（安装/共享 `proxyctl` 与默认 `nodes.conf`）→ `L2`（恢复/监控/订阅输出）→ `L3`（Reality 实例）的固定锁序：

- `install-proxy.sh install`、`merge-nodes.sh`、写入正式订阅根（`/var/www/proxy-sub`）的 `proxyctl merge` / `subscription build`、`proxyctl node publish` 及带 `--publish` 的变更均持 `L1 -> L2`（父子脚本通过内核级继承 fd 交接锁，调用确认旧版时自动关闭子进程锁 fd）；写入非正式临时目录的 `merge` / `subscription build` 保持不加锁以便离线使用。
- 独立执行的 `proxyctl restore` 持 `L1 -> L2 -> L3`，与 `install-proxy.sh`、默认 `nodes.conf` CRUD、`backup`、`monitor`、发布与 Reality 服务操作串行。
- 写默认 `nodes.conf` 的兼容模式 CRUD 持 `L1`，与 `install-proxy.sh`、`restore`、发布操作串行，并在订阅中心上允许与非 80/443 Reality 共存。

### 退出码

- `0` 成功
- `1` I/O 或服务失败（系统处于已知状态）
- `2` 参数错误
- `3` 归档校验或安全预检失败（未写入任何文件）
- `4` 文件已恢复但重启/复检失败，配置已成功回滚
- `5` 回滚失败，需要人工介入

这张表只适用于 `backup` 和 `restore`。`health` 和 `monitor` 有各自的退出码含义（其中 1/2 表示健康状态，3 表示参数或内部错误），不要跨命令套用。

## 升级与回滚（install-proxy.sh update / rollback）

安装语法不变：`sudo ./install-proxy.sh <domain> [email]` 与 `sudo ./install-proxy.sh install --domain ...` 行为完全一致。`update` 和 `rollback` 是新增的子命令，不需要域名参数。

```bash
# 升级 proxyctl 到最新 Release
sudo ./install-proxy.sh update

# 回滚到最近一次升级会话（二进制 + 配置）
sudo ./install-proxy.sh rollback

# 回滚到指定的升级会话，或指定的配置归档
sudo ./install-proxy.sh rollback --to 20260910T101112Z
sudo ./install-proxy.sh rollback --to backup-20260909T100000Z.tar.gz
```

`update` 的顺序是固定的，每一步失败都不会让系统停在半生效状态：

1. 校验本机已迁移为纯订阅中心（`install.json` 含 `"mode": "center"`、Caddyfile 含有效 `/.well-known/proxyctl-health` 路由，且无旧版 `sing-box` 配置/unit），查询最新 Release tag 并校验目标版本 `>= v0.11.0`，探测当前 `proxyctl` 是否支持 `backup`/`restore`。
2. 支持时用**当前**二进制创建本次升级专用的配置快照，并在覆盖线上二进制前分别用当前二进制和候选二进制执行 `restore --dry-run <snapshot>` 校验快照可恢复（任一校验失败立即中止，线上不动）；不支持（v0.6 及更早）时明确提示这是「仅二进制升级」。
3. 把当前二进制和 `.sha256` 复制（不是移动）到升级会话目录，并记录各自的 SHA-256。线上文件全程保持可用。
4. 下载对应架构的二进制，用 Release 的 `checksums.txt` 校验并验证候选二进制实际版本 `>= v0.11.0`。校验或下载失败时线上二进制和校验文件原样不动。
5. 若本机存在 Reality 或独立 Hysteria2 实例资产，按 `L3 -> L4` 采集基线指纹、反序释放后，在 15 秒硬超时隔离进程组中用候选二进制分别执行只读 `node service show`（Reality）与 `node service show --type hysteria2`（Hysteria2）兼容检查，重取 `L3 -> L4` 复核角色、事务状态与资产指纹未变化；任一失败即中止且不覆盖线上二进制。
6. 会话元数据落盘且兼容检查通过之后，才在持 `L3` 下用同目录临时文件原子替换线上的二进制（`0755`）和校验文件（`0644`），随后释放 `L3`。
7. 用**新**二进制执行 `proxyctl health --json`：退出码 `0` 直接通过；退出码 `2` 仅当 `checks` 非空且全部非 `pass` 项均为 `status == "warn"` 且 `code == "uninitialized_subscription"`（空中心首发前状态）时放行；其他任何告警、失败、空/非法 JSON 或超时一律触发自动回滚。

健康检查失败时自动回滚：确保未持 `L3`（仅持 `L1`），先用仍在位的新二进制把配置恢复到升级前快照（支持 `--l1-fd=9` 继承锁交接）；**若 `restore` 返回非 0（拒绝、失败、超时或中断），立即以退出码 5 中止并保留会话，严禁回退二进制**；仅当配置恢复成功后，才校验暂存副本与 Reality 资产基线指纹并原子恢复旧二进制和旧校验文件。暂存副本校验不通过或资产变化时同样拒绝回滚并以退出码 5 要求人工介入。

升级会话保存在 `/var/lib/singbox-sub-manager/updates/<时间戳>/`，目录权限 `0700`，内部文件 `0600`。成功升级后保留最近一个成功会话，供之后手动 `rollback`；只有下一次成功升级才会清理更旧的成功会话。失败的会话一律保留，不自动删除。

自 v0.10.0 起，第 2 步创建配置快照时调用的 `proxyctl backup` 会先取恢复锁（有界等待 30 秒）。如果 `monitor` 恰好在那一轮运行超过 30 秒并一直持有这把锁，快照创建会因为锁超时失败；`update` 按上面第 2 步的既有规则中止，提示「未能创建升级前配置快照，线上二进制未被触碰」，可以直接重试，不会留下半成品会话。

收到 `SIGINT`/`SIGTERM` 时的行为分三种：会话元数据尚未落盘（还在建快照或暂存旧二进制）时，删除这个不完整的会话并清理下载临时文件，线上文件未被触碰；元数据已落盘后中断，保留整个会话并清理临时文件，之后可以用 `rollback` 回到升级前状态；如果中断发生在健康检查期间，新二进制已经在位、会话状态停在 `in_progress`，不会自动回滚，需要你自己执行 `sudo ./install-proxy.sh rollback`。三种情况都以退出码 130 结束并打印说明。

不完整的会话（没有 `session.meta`）不会被 `rollback` 选中，不带参数的 `rollback` 只会回到最近一个完整会话。

重跑安装脚本会把 proxyctl 拉回安装脚本内置的 `PROXYCTL_VERSION`：`update` 之后如果再执行 `sudo ./install-proxy.sh <domain>`，二进制会被重置为安装脚本固定的版本。升级后需要重跑安装时，用 `sudo PROXYCTL_VERSION=<tag> ./install-proxy.sh <domain>` 指定当前版本。

`rollback` 不带参数时使用最近一次完整会话，按严格 5 步执行：① 持 `L1` 校验发布事务保护与订阅中心角色为有效；② 先于任何写操作和 `show` 校验暂存旧二进制与 `.sha256` 均为普通文件、哈希互验且与 `session.meta` 一致，纯订阅中心上同时校验目标版本 `>= v0.11.0`（拒绝降级到旧版二进制）；③ 若存在 Reality 资产，对回滚目标候选二进制执行只读 `node service show` 兼容门禁并记录基线指纹，随后释放 `L3`；④ 按 `session.meta` 的 `config_snapshot` 字段恢复配置（缺字段或快照文件缺失/非普通文件直接退出 1；显式为空值则告警跳过；`restore` 返回非 0 立即中止且严禁替换二进制）；⑤ 重取 `L3` 复查角色、事务与资产指纹一致后再原子替换二进制与 `.sha256`。`rollback --to <archive>` 仅恢复指定配置归档，不替换二进制、不读取 `session.meta`。找不到任何会话或归档时报错退出，不会静默无操作。

历史版本的特定升级说明与降级避坑提示见 [docs/upgrade.md](docs/upgrade.md)。

## 文件结构

```text
singbox-sub-manager/
├── install-proxy.sh
├── merge-nodes.sh
├── README.md
├── LICENSE
├── SECURITY.md
├── .gitignore
├── Makefile
├── go.mod
├── cmd/
│   └── proxyctl/
├── internal/
├── templates/
├── examples/
│   └── nodes.conf.example
├── tests/
│   ├── test_install_proxyctl.sh
│   └── test_caddy_apt.sh
├── docs/
│   ├── aws.md
│   └── troubleshooting.md
└── .github/
    └── workflows/
        ├── ci.yml
        └── release.yml
```

## 主要文件位置

### Caddy

```text
/etc/caddy/Caddyfile
```

### 订阅中心状态和配置

```text
/etc/singbox-sub-manager/install.json
/etc/singbox-sub-manager/nodes.conf
/var/lib/singbox-sub-manager/token
/var/log/singbox-sub-manager/installer.log
/var/lib/singbox-sub-manager/backups/            # proxyctl backup 生成的归档（0700）
/var/lib/singbox-sub-manager/restore-snapshots/  # 恢复前映像，事务结束后自动清理
/var/lib/singbox-sub-manager/updates/            # 升级会话：旧二进制、校验文件与配置快照（0700）
```

### 订阅文件

```text
/var/www/proxy-sub/<token>/clash.yaml
/var/www/proxy-sub/<token>/sr.txt
```

## 服务管理

查看服务状态：

```bash
sudo systemctl status caddy --no-pager
sudo systemctl status proxyctl-monitor.timer --no-pager
```

重启服务：

```bash
sudo systemctl restart caddy
```

查看日志：

```bash
sudo journalctl -u caddy -n 100 --no-pager
```

实时查看日志：

```bash
sudo journalctl -u caddy -f
```

## 验证端口

检查 TCP 443：

```bash
sudo ss -lntp | grep ':443'
```

正常情况下 TCP 443 应由 Caddy 占用。

如果 TCP 443 被 Xray 占用：

```bash
sudo systemctl stop xray
sudo systemctl disable xray
sudo systemctl restart caddy
```

## 验证订阅

```bash
curl -I https://sub.example.com/<token>/clash.yaml
curl -I https://sub.example.com/<token>/sr.txt
```

正常情况下应返回：

```text
HTTP/2 200
```

查看订阅内容：

```bash
curl https://sub.example.com/<token>/clash.yaml
```

## 更新

订阅中心升级用 `install-proxy.sh update` / `rollback`（见上文“升级与回滚”和 [docs/upgrade.md](docs/upgrade.md)）；节点机升级用 `bootstrap-node.sh --upgrade`。重新运行安装脚本会保留订阅 token 和 `nodes.conf`，并刷新 Caddyfile 与 `install.json`；手工修改过的 `clash.yaml` 在有启用节点时会被重新渲染覆盖。

## 常见问题

### 1. Caddy 无法启动，提示 443 被占用

检查：

```bash
sudo ss -lntp | grep ':443'
```

常见原因是旧的 Xray、Nginx、Apache 或其他服务正在监听 TCP 443。

停止冲突服务：

```bash
sudo systemctl stop xray
sudo systemctl disable xray
sudo systemctl restart caddy
```

### 2. Hysteria2 无法连接

检查 UDP 443：

```bash
sudo ss -lnup | grep ':443'
```

检查云平台安全组是否开放：

```text
UDP 443
```

查看日志：

```bash
sudo journalctl -u sing-box -n 100 --no-pager
```

### 3. HTTPS 订阅无法访问

确认：

- 域名已经解析到服务器公网 IP
- TCP 80 和 TCP 443 已开放
- Caddy 服务正常
- DNS 没有错误地指向旧服务器

检查：

```bash
sudo systemctl status caddy --no-pager
sudo journalctl -u caddy -n 100 --no-pager
```

如果本机检查返回 `403`，确认 Caddy 可以遍历订阅目录：

```bash
sudo namei -l /var/www/proxy-sub/<token>/clash.yaml
sudo ls -ld /var/www /var/www/proxy-sub /var/www/proxy-sub/<token>
```

正常情况下 `/var/www` 和订阅目录应对 Caddy 服务用户可遍历；重新运行安装脚本会修正订阅目录的属主和权限。

### 4. 安装 Caddy 时出现 `NO_PUBKEY`

先确认正在运行最新版 `install-proxy.sh`。脚本会在安装 Caddy 前删除旧的纯 Caddy source，下载官方 source 与 keyring，并验证 active key `ABA1F9B8875A6661`。

若仍失败，检查实际生效的文件：

```bash
sudo cat /etc/apt/sources.list.d/caddy-stable.list
sudo gpg --show-keys --with-colons /usr/share/keyrings/caddy-stable-archive-keyring.gpg \
  | awk -F: '$1 == "fpr" {print $10}'
sudo apt-get update
```

source 应包含 `signed-by=/usr/share/keyrings/caddy-stable-archive-keyring.gpg`，输出的指纹中应包含以 `ABA1F9B8875A6661` 结尾的一项。

### 5. Google Play 在规则模式无法下载

本项目已将以下 Google Play 相关域名放在中国直连规则之前：

```text
play.googleapis.com
android.clients.google.com
android.googleapis.com
googleapis.com
gvt1.com
gvt2.com
ggpht.com
googleusercontent.com
googleusercontent.cn
googleapis.cn
android.com
google.com
```

更新订阅后，在 FlClash 中重新加载配置。

仍有问题时：

1. 清理 FlClash DNS 缓存
2. 重新启动 TUN
3. 删除旧订阅后重新添加
4. 确认当前模式为 `Rule`
5. 确认 Google Play 流量命中了 `Google` 组（默认出口 `节点选择`；如已手动切换 `Google` 组，则跟随该切换结果）

### 6. 全局模式正常，规则模式异常

这通常说明：

- 节点本身正常
- 服务端正常
- 问题在规则顺序、DNS 或规则提供器下载

查看 FlClash 日志，确认目标域名最终匹配了哪一条规则。

### 7. MetaCubeX 规则下载失败

客户端需要能访问 GitHub Raw。首次加载规则时，如果当前网络无法直连 GitHub，可能下载失败。

可尝试：

- 先使用全局代理完成首次规则下载
- 重新更新订阅
- 重启客户端
- 检查系统时间是否正确

## 安全说明

公开仓库中不得提交：

- `/etc/singbox-sub-manager/config.env`
- `/var/lib/singbox-sub-manager/token`
- 真实的 `nodes.conf`
- Hysteria2 password
- obfs password
- 服务器 SSH 私钥
- 云平台 Access Key
- 真实订阅 URL

建议：

- 使用随机且足够长的密码
- 使用随机订阅 token
- 定期更新系统
- 仅开放必要端口
- 限制 SSH 来源 IP
- 禁止密码登录 SSH，改用密钥
- 不在 Issue 中粘贴完整配置和密钥

如发现安全问题，请参阅 [SECURITY.md](SECURITY.md)。

## 隐私说明

本项目不会主动收集、上传或分析用户数据。

安装脚本会访问以下公开服务：

- GitHub Releases：下载 `proxyctl`（以及节点机安装独立代理时下载 `sing-box`）
- Caddy 官方软件源：安装 Caddy
- Let's Encrypt：签发 HTTPS 证书
- MetaCubeX GitHub 仓库：客户端下载规则集

用户应自行审查脚本后再运行。

## 开发

Shell 脚本语法检查：

```bash
bash -n install-proxy.sh
bash -n merge-nodes.sh
```

Go 测试：

```bash
go test ./...
go vet ./...
```

构建：

```bash
make build
```

### 发布 SOP

新版本（如 v0.6.0）发布标准流程：

1. **工作区审查**：确认工作区状态并审查修改 (`git status --short` 与 `git diff`)；
2. **本地测试**：在具备工具的环境中运行全部测试 (`bash -n install-proxy.sh`, `bash -n merge-nodes.sh`, `bash tests/test_install_proxyctl.sh`, `bash tests/test_install_json.sh`, `bash tests/test_install_monitor.sh`, `go test -v ./...`)；
3. **代码提交**：获取用户明确授权后提交并推送至 `main` 分支；
4. **打 Tag 推送**：获取用户明确授权后创建并推送对应版本 Tag（例如 `git tag v0.6.0`）；
5. **CI 门禁等待**：等待 GitHub Actions 的 `caddy-apt-smoke` (Ubuntu 22.04 / Ubuntu 24.04 / Ubuntu 26.04 / Debian 12) 与 `release` 工作流全部成功通过；
6. **发布校验**：在 GitHub Release 页面确认 `proxyctl-linux-amd64`、`proxyctl-linux-arm64` 及 `checksums.txt` 3 个 Asset 已发布，且 `./dist/proxyctl-linux-amd64 version` 正确输出 Tag 名称。

## 贡献

欢迎提交：

- Bug report
- 文档修正
- 新系统适配
- 新协议支持
- 客户端兼容性修复
- 安全改进

提交 Pull Request 前请确保：

```bash
bash -n install-proxy.sh
bash -n merge-nodes.sh
go test ./...
go vet ./...
```

## 免责声明

本项目仅用于合法的网络连接、远程办公、隐私保护和技术研究。

使用者应遵守所在国家或地区的法律法规、云服务商条款以及网络服务条款。项目作者不对滥用、服务中断、数据损失、账号封禁或其他直接或间接损失承担责任。

## License

[MIT License](LICENSE)
