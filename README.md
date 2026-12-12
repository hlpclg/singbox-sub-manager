# singbox-sub-manager

可组合的订阅中心与独立节点管理工具：支持部署纯订阅中心、独立 VLESS Reality / Hysteria2 节点，并自动生成统一的 FlClash（Mihomo）与 Shadowrocket 订阅。

> Composable subscription center & standalone VLESS Reality / Hysteria2 node manager for FlClash (Mihomo) and Shadowrocket.

## 核心功能

- **纯订阅中心**：`install-proxy.sh` 一键部署 Caddy + HTTPS 证书 + 随机订阅路径 + `proxyctl` + `proxyctl-monitor.timer`，自动保留已有 token 与 `nodes.conf`。
- **独立双协议节点**：`proxyctl node service` 统一管理 VLESS Reality 与 Hysteria2 实例（免域名、免 Caddy、事务式安装与回滚），支持独立节点机或与订阅中心同机共存。
- **统一订阅下发**：自动合并多节点并生成 `clash.yaml` 与 `sr.txt`，内置适配 macOS FlClash TUN 的分流规则（Google / OpenAI / Claude / GitHub / YouTube 代理，国内及私有网络直连）。
- **组件化运维**：按本机实际组件自动编排健康检查（`proxyctl health`）与订阅中心 5 分钟周期自愈（`proxyctl monitor`），支持订阅中心一键备份/回滚恢复与安全升级。

## 支持环境

- **服务端系统**：Ubuntu 22.04 LTS、Ubuntu 24.04 LTS、Ubuntu 26.04 LTS、Debian 12（依赖 `apt`，暂不支持 RHEL/CentOS/Arch 系）。
- **适用客户端**：FlClash、Mihomo Party、Clash Verge Rev、Shadowrocket。

## 架构与端口

订阅中心仅负责 TCP 80/443 的 HTTPS 订阅下发；代理节点由 `proxyctl node service` 隔离管理，端口互不冲突，最终统一汇总到同一订阅。

| 协议 | 端口 | 用途 |
|---|---:|---|
| TCP | 80 / 443 | 订阅中心（Let's Encrypt 验证 + Caddy HTTPS 订阅下发） |
| TCP（可选） | `443`（同机推荐 `8443`） | 独立 VLESS Reality 节点（同机部署时禁止占用 80/443） |
| UDP（可选） | `443` 或自定义（如 `8443`） | 独立 Hysteria2 节点 |

> **旧订阅中心一次性迁移**：若旧主机仍残留 `/etc/sing-box/config.json` 或 `/etc/systemd/system/sing-box.service`，纯中心安装/升级会直接拒绝。请先按 [docs/upgrade.md](docs/upgrade.md#纯订阅中心迁移与升级要求) 以安全权限备份旧配置并按实际残留停止清理（会停止旧节点），再重跑 `install-proxy.sh`（自动保留 token 与旧 `nodes.conf`）。若原机仍需承载 Hysteria2，迁移后按步骤 2 部署独立 `proxyctl-hy2`（会生成新凭据）；旧竖线格式 `nodes.conf` 须先 `sudo proxyctl node migrate`，再通过 `sudo proxyctl node edit --publish` 原地更新凭据（或新节点名 `add --publish` 后 `remove --publish` 旧节点），避免客户端拿到过期凭据。

## 快速开始（四步部署）

准备：一台受支持的 Linux 服务器、root/`sudo` 权限、已解析到公网 IP 的域名（仅订阅中心需要），并在云安全组放行上述端口。

### 1. 安装订阅中心

下载 `install-proxy.sh` 与 `checksums.txt`，先校验指定脚本的 SHA256 通过后再执行（任一步或校验失败即停止）：

```bash
BASE="https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.11.0"
curl -fsSLO "${BASE}/install-proxy.sh" \
  && curl -fsSLO "${BASE}/checksums.txt" \
  && grep -E '^[0-9a-fA-F]{64} [ *]install-proxy\.sh$' checksums.txt | sha256sum -c - \
  && chmod +x install-proxy.sh \
  && sudo ./install-proxy.sh sub.example.com admin@example.com
```

新装空中心在步骤 3 首次发布前暂不生成订阅文件，此时 `proxyctl health` 返回 `WARN`（`uninitialized_subscription`，退出码 2）属预期状态。

### 2. 安装节点服务（独立节点机或同机）

**独立节点机**（订阅中心已自带 `proxyctl`，同机部署请勿运行 `bootstrap-node.sh`）：下载并先校验 `bootstrap-node.sh`，校验通过后执行：

```bash
BASE="https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.11.0"
curl -fsSLO "${BASE}/bootstrap-node.sh" \
  && curl -fsSLO "${BASE}/checksums.txt" \
  && grep -E '^[0-9a-fA-F]{64} [ *]bootstrap-node\.sh$' checksums.txt | sha256sum -c - \
  && sudo bash bootstrap-node.sh
```

无参运行 `bootstrap-node.sh` 在安装完 `proxyctl` 后会直接进入 `sudo proxyctl node` 交互菜单，可在菜单内直接安装 VLESS Reality / Hysteria2 节点（非交互终端则返回 2）；也可将下方安装参数直接传给 `sudo bash bootstrap-node.sh ...` 一步安装首协议。

**订阅中心同机部署，或以命令行安装节点服务**（同机跳过 `bootstrap-node.sh`，也可运行 `sudo proxyctl node` 交互菜单；**同一协议已安装后不能重复 `install`**，会返回 1，更新请用 `reinstall`，同机可继续安装另一协议）：

```bash
# VLESS Reality 节点（与订阅中心同机时禁止 80/443，请改为如 --port 8443）
sudo proxyctl node service install --name 'My-Reality' --server '<节点公网IP>' --port 443 --sni 'www.microsoft.com'

# 独立 Hysteria2 节点（UDP + 自签 TLS，默认 --sni www.bing.com，不与 Caddy TCP 80/443 冲突）
sudo proxyctl node service install --type hysteria2 --name 'My-Hy2' --server '<节点公网IP>' --port 443 --sni 'www.bing.com'
```

安装完成后终端会打印一条可直接复制的注册命令。

### 3. 在订阅中心注册并发布

直接粘贴步骤 2 终端输出的整行命令到订阅中心执行（无需手填占位符；下为 Reality 示例，Hysteria2 会自动输出对应的 `--min-version v0.11.0 --type hysteria2` 命令），即可原子更新节点并发布订阅：

```bash
sudo proxyctl node add --publish --min-version v0.10.0 --type vless-reality \
  --server '<server>' --port '443' --uuid '<uuid>' --public-key '<pubkey>' \
  --short-id '<short_id>' --sni 'www.microsoft.com' --name 'My-Reality'
```

### 4. 客户端导入订阅

```text
FlClash:      https://sub.example.com/<token>/clash.yaml
Shadowrocket: https://sub.example.com/<token>/sr.txt
```

订阅 token 位于 `/var/lib/singbox-sub-manager/token`，重跑安装脚本不会改变。

## 日常使用

```bash
# 统一交互菜单（自动识别订阅中心 / 节点机角色）
sudo proxyctl node

# 健康检查与自动监控
proxyctl health                      # 支持 --verbose / --json / --remote
proxyctl monitor status              # 支持 pause / resume

# 订阅中心备份与恢复
sudo proxyctl backup                 # 归档到 /var/lib/singbox-sub-manager/backups/
ARCHIVE="/var/lib/singbox-sub-manager/backups/backup-YYYYMMDDTHHMMSSZ.tar.gz"
sudo proxyctl restore "$ARCHIVE" --dry-run
sudo proxyctl restore "$ARCHIVE"

# 升级与回滚
sudo ./install-proxy.sh update       # 订阅中心升级（健康检查失败触发自动回滚；中断/回滚失败见 docs/upgrade.md）
sudo ./install-proxy.sh rollback     # 订阅中心回滚到最近会话
sudo bash bootstrap-node.sh --upgrade # 独立节点机升级（不要用 install-proxy.sh）
```

## 详细文档

| 文档 | 内容 |
|---|---|
| [docs/cli-reference.md](docs/cli-reference.md) | 全部 CLI 参数、`health` / `monitor` / `backup` / `restore` 行为与退出码、客户端与多节点合并说明 |
| [docs/reality-node.md](docs/reality-node.md) | 独立节点服务生命周期、事务恢复、`bootstrap-node.sh` 安装与人工回滚 |
| [docs/upgrade.md](docs/upgrade.md) | 订阅中心与节点机升级/回滚流程、中断处理、跨版本迁移注意事项 |
| [docs/troubleshooting.md](docs/troubleshooting.md) | 常见故障排查（端口占用、HTTPS 403、Caddy 源、规则分流、事务残留与锁冲突） |
| [docs/aws.md](docs/aws.md) | AWS EC2 安全组与网络检查要点 |

## 安全与隐私

- 切勿将 `nodes.conf`、`/var/lib/singbox-sub-manager/token`、备份归档（含节点凭证与 token）或真实订阅链接提交到公开仓库。
- 本项目不收集或上传用户数据；安装与节点部署仅按需访问 GitHub Releases、Caddy 官方源、Let's Encrypt 及公网 IP / 连通性自检端点，客户端规则集来自 MetaCubeX。安全漏洞报告见 [SECURITY.md](SECURITY.md)。

## 开发

```bash
bash -n install-proxy.sh
bash -n merge-nodes.sh
bash -n bootstrap-node.sh
go test -race -count=1 ./...
go vet ./...
make build
```

## 免责声明与 License

本项目仅用于合法的网络连接、远程办公、隐私保护和技术研究，使用者须遵守当地法律法规与服务商条款。基于 [MIT License](LICENSE) 开源。
