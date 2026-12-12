# Troubleshooting

## Caddy 无法启动

检查 TCP 443：

```bash
sudo ss -lntp | grep ':443'
sudo journalctl -u caddy -n 100 --no-pager
```

若 Xray 占用：

```bash
sudo systemctl disable --now xray
sudo systemctl restart caddy
```

## Hysteria2 无法连接

检查 UDP 监听端口（默认 443 或自定义端口）、云平台安全组与独立服务日志：

```bash
sudo ss -lnup | grep ':443'
sudo systemctl status proxyctl-hy2 --no-pager
sudo journalctl -u proxyctl-hy2 -n 100 --no-pager
```

（若尚未从旧版迁移到纯订阅中心，旧服务名为 `sing-box`。）

## HTTPS 订阅无法访问或返回 403

确认域名已解析到服务器公网 IP、TCP 80/443 已放行且 Caddy 正常运行：

```bash
sudo systemctl status caddy --no-pager
sudo journalctl -u caddy -n 100 --no-pager
```

若本机检查返回 `403`，确认 Caddy 用户可遍历订阅目录（重跑 `install-proxy.sh` 会自动修正属主与权限）：

```bash
TOKEN="$(sudo cat /var/lib/singbox-sub-manager/token)"
sudo namei -l "/var/www/proxy-sub/${TOKEN}/clash.yaml"
```

## 安装 Caddy 时出现 `NO_PUBKEY`

确保运行最新版 `install-proxy.sh`（安装前会自动清理旧 source 并验证官方 keyring 指纹 `ABA1F9B8875A6661`）。若仍失败，检查实际生效文件：

```bash
sudo cat /etc/apt/sources.list.d/caddy-stable.list
sudo gpg --show-keys --with-colons /usr/share/keyrings/caddy-stable-archive-keyring.gpg | awk -F: '$1 == "fpr" {print $10}'
sudo apt-get update
```

## Google Play 规则模式无法下载

确认 Google Play、`googleapis.com`、`gvt1.com`、`gvt2.com` 和 `googleusercontent.com` 规则位于 CN/DIRECT 规则之前，然后在客户端重新加载配置并清理 DNS 缓存；确认模式为 `Rule` 且流量命中 `Google` 组。

## MetaCubeX 规则下载失败

客户端首次加载规则需要访问 GitHub Raw。若当前网络无法直连 GitHub，可先开启全局代理完成首次规则下载，再切回规则模式并重新更新订阅，同时检查系统时间是否正确。

## 订阅中心角色检测显示"不确定"

v0.10 起，涉及 Reality 节点或发布的命令会先判定本机是否为订阅中心。判定结果为“不确定”时，输出会逐项列出缺失或异常的文件；两种常见原因：

- **Reality 节点机上误创建了 `/etc/singbox-sub-manager/nodes.conf`**：说明在节点机上误执行过订阅中心的 CRUD 命令。删除该文件即可恢复正常判定；不要在 Reality 节点机上手工创建它。
- **v0.4 之前安装、缺少 `install.json` 的订阅中心**：`install.json` 是 v0.4 之后才写入的角色判定依据。重新执行一次 `sudo bash install-proxy.sh install <domain> [email]` 即可补写该文件，该操作会保留现有 `nodes.conf` 与 token，但在存在启用节点时会重新渲染 `clash.yaml` / `sr.txt`（覆盖对生成订阅文件的任何手工修改；安装器日志位于 `/var/log/singbox-sub-manager/installer.log`）。若旧主机仍残留 `/etc/sing-box/config.json` 或 `sing-box.service`，重跑 `install-proxy.sh` 会直接被拒绝，需先按 [upgrade.md](upgrade.md#纯订阅中心迁移与升级要求)「旧订阅中心一次性迁移」安全备份并清理残留旧 `sing-box` 后再执行。

判定为“否”（不是订阅中心）本身不是错误，只表示本机既不是订阅中心也没有 Reality 节点相关的旧文件残留。

## 交互菜单（`sudo proxyctl node`）里某些项显示“不可用”

菜单的“不可用”后面写着原因，依据是订阅中心角色（[规格 §4.2](superpowers/specs/2026-09-18-v0.10-reality-node-install-design.md)）与 Reality 实例状态（§4.3）：

- “订阅中心角色不确定：…”：按上一节处理（删除节点机上误创建的 `nodes.conf`，或在 v0.4 之前安装的订阅中心上按上一节清理残留旧 `sing-box`（如有）后重新运行 `install-proxy.sh install <domain> [email]` 补写 `install.json`）后重新打开菜单。
- “本机不是订阅中心”：添加节点、管理节点、重新发布只能在订阅中心上做。订阅中心允许安装/重装非 80/443 端口的 VLESS Reality（菜单默认 `8443`，仅阻断历史 80/443 Reality 实例重装）和独立 Hysteria2 节点，仅在角色“不确定”时拒绝安装/重装。
- “存在未完成的事务”/“存在未完成的发布事务”：按角色行下方给出的命令恢复（Reality 为 `sudo proxyctl node service recover`，独立 Hysteria2 为 `sudo proxyctl node service recover --type hysteria2`，发布事务为 `sudo proxyctl node publish --recover`），见下一节和再下一节。
- “实例状态不一致：…”：菜单列出不一致的路径，需要人工处理，没有自动修复。

选择添加/管理/重新发布时若菜单提示“默认节点文件仍是旧格式”：新装订阅中心初始化的是 `# schema-version: 2` 分节空文件，直接支持 `node add --publish`（0 节点分节文件及完全空文件均直接放行，仅拒绝最终启用节点数为 0 的空发布）；只有历史遗留的旧竖线格式才会触发此提示。菜单会先显示备份位置 `/etc/singbox-sub-manager/nodes.conf.bak`（已有的同名备份会被覆盖），确认后才执行 `node migrate`；如果拒绝、输入结束或迁移失败（例如取锁超时），原 `nodes.conf` 保持不变，菜单返回 1，不会继续注册或发布，可随后手工执行 `sudo proxyctl node migrate` 再重新打开菜单。

## 安装被 OOM killer 杀掉（`Killed`，退出码 137）

`sudo proxyctl node service install`（或需要下载 sing-box 的 `reinstall`）在内存很小的机器上会被系统杀掉：终端只显示 `Killed`，`echo $?` 为 137。确认原因：

```bash
free -m; sudo dmesg -T | grep -iE 'out of memory|killed process' | tail -5
```

如果有 `Out of memory: Killed process … (proxyctl)`，说明内存不足。处理：

1. 检查有没有残留的事务区：`sudo ls -d /var/lib/proxyctl-reality-txn /var/lib/.proxyctl-reality-txn.tomb-* /var/lib/proxyctl-hy2-txn /var/lib/.proxyctl-hy2-txn.tomb-* 2>&1`。存在就执行 `sudo proxyctl node service recover`（Hysteria2 加 `--type hysteria2`），成功（退出码 0）后再继续；没有残留就直接做下一步。进程被 SIGKILL 杀掉后的恢复结果没有在真机上记录过，以实际输出为准，出现退出码 5 时按下文的通用做法保留现场。
2. 换成至少 1 GB 内存的实例（建议值，见 [reality-node.md](reality-node.md) 的“已知限制”），或临时增加 swap 后重试。
3. 重新执行 `install`。

## 崩溃后残留的事务目录（`*-txn` / `.proxyctl-*.tomb-*`）

v0.10 起，Reality 实例生命周期操作、独立 Hysteria2 实例生命周期操作（v0.11）与订阅中心发布共用同一套持久化事务引擎：任何中途中断（进程被杀、系统断电、取消）都会在磁盘上留下事务区（`/var/lib/proxyctl-reality-txn/`、`/var/lib/proxyctl-hy2-txn/`、`/var/lib/singbox-sub-manager/publish/`）或墓碑目录（`.proxyctl-reality-txn.tomb-<txn_id>`、`.proxyctl-hy2-txn.tomb-<txn_id>`、`.publish.tomb-<txn_id>`），直到下一次自动回滚或 `recover` 把它清理干净。

Reality 节点用 `sudo proxyctl node service recover` 处理；独立 Hysteria2 节点用 `sudo proxyctl node service recover --type hysteria2` 处理；订阅中心上的发布事务用 `sudo proxyctl node publish --recover` 处理（见下一节）。`node service show` 等命令在这种状态下返回 1 并提示存在未完成事务；无未完成事务时执行 `recover` 返回 1。

- **不要手工删除事务区或墓碑目录，也不要手工编辑其中的 `journal.json`**：快照可能含私钥，且手工修改会破坏恢复所依赖的记录。
- 执行 `sudo proxyctl node service recover`：残留在“执行中/回滚中”的事务被回滚（并恢复 systemd 状态和服务，原本运行的会 restart 并重跑门禁）；已提交的事务只做向前清理；墓碑目录直接整体删除；只含 `journal.json.tmp` 或为空的事务区被丢弃。成功返回 0。recover 本身被中断后可以直接再执行一次。
- 返回 **5**：保留了事务区和现场，stderr 会给出事务区路径。原因是：某个受管路径或 unit 的当前状态不属于该阶段允许的任何一种（内容被外部修改、目录被替换、存在未登记的临时文件），journal 无法识别（未知 schema——请用 journal 里 `proxyctl_version` 所记录的版本执行 recover）或状态序列非法，事务区里除 `journal.json.tmp` 外还有别的东西却没有 `journal.json`，恢复后的本机门禁失败，或回滚超过 120 秒。先人工核对现场；确认问题已排除后重新执行 `recover`。
- 恢复后的门禁失败、但文件已经全部恢复到事务前状态时，可以用 `sudo proxyctl node service recover --abandon` 放弃：它不重启服务、不跑门禁，只删除事务区并保持 systemd 当前状态（返回 0，stderr 警告服务可能没有运行）；之后请人工检查 `systemctl status proxyctl-reality`，必要时执行 `reinstall`。任何受管路径尚未回到事务前状态时 `--abandon` 返回 1 且不做任何修改。
- 不要凭猜测手工修复；需要求助时保留现场，且不要把事务区内容（可能含私钥）贴到 issue 或日志里。
- 已知限制（真实 systemd 主机上尚未验证）：uninstall/purge 在 unit 文件已删除之后、`daemon-reload` 完成之前发生崩溃，或 `daemon-reload` 调用本身失败时，回滚的降级步骤会对已不存在的 unit 文件执行 `systemctl disable`，真实 systemd 可能拒绝，结果是返回 5（而不是 4 或 0）、现场原样保留。遇到 5 时按上面的通用做法处理：保留现场，不要手工编辑或删除事务区和 `journal.json`，收集 `systemctl status proxyctl-reality` 的输出（不含私钥等敏感内容）后求助。

## 订阅发布事务（`proxyctl node publish`）的中断与恢复

`proxyctl node publish` 和带 `--publish` 的 `node add/edit/enable/disable/remove` 把 `nodes.conf`、`clash.yaml`、`sr.txt` 作为一个持久化事务发布（用法与退出码见 [cli-reference.md](cli-reference.md)）。

### 原子性声明（请如实理解）

只承诺两点：**每个文件单独原子替换**；**整个事务可恢复**。`clash.yaml` 和 `sr.txt` 之间存在短暂的新旧并存窗口，客户端可能在这个窗口内拿到一新一旧两个文件；**不是**对外整体原子的发布。发布失败或被中断时，三个文件都会恢复到事务前的内容、权限和属主（原本不存在的文件会被删除）。

### 常见结果

- **退出码 4**：已自动回滚。最常见的原因是 Caddy 没有运行、证书异常，或 HTTPS 返回的状态不是 200、正文与刚写入的文件不一致（stderr 会说明是哪个文件、哪种差异）。验证是通过 `127.0.0.1:443` 并以订阅域名作 SNI/Host 完成的，与公网 DNS 无关：先看 `systemctl status caddy`、`proxyctl health`，修好后重新执行同一条命令（`add` 等命令幂等，可以重复执行）。回滚成功只按本地三个文件的状态判定，事务区已经删除；回滚后会再做一次 HTTPS 复验，复验失败只在 stderr 告警，不影响退出码，也不会遗留事务区。
- **退出码 1**：修改开始之前被拒绝，没有任何变化。常见原因：`nodes.conf` 仍是旧竖线格式（先执行 `sudo proxyctl node migrate`）；发布目录 `<subscription_root>/<token>` 不存在（重新运行安装器，发布不会创建它）；结果里没有任何启用节点；`--min-version` 高于本机版本；锁被占用（另一个发布、backup、restore、monitor 或安装脚本正在运行）；`dirname(subscription_root)`（通常是 `/var/www`）对 group/other 可写或不属于 root；`nodes.conf`、订阅文件或目录是符号链接。
- **monitor 可能有一轮显示 failed**：发布持有恢复锁（L2）期间（最长约为 HTTPS 验证超时加渲染时间），`proxyctl monitor` 那一轮会因为取不到锁返回 3，对应的 systemd unit 那一轮显示为 failed，下一轮自动恢复正常。
- **`.bak` 的差异**：发布路径**不**产生 `nodes.conf.bak`，回滚以事务快照为准（事务结束后快照随事务区删除）；不带 `--publish` 的 `node add/edit/...` 仍调用原来的写入函数，照旧产生 `.bak`。

### 遗留的发布事务（事务区 `/var/lib/singbox-sub-manager/publish/` 或墓碑 `.publish.tomb-<txn_id>`）

进程被杀、断电，或提交后清理失败时，会在 `/var/lib/singbox-sub-manager/` 下留下事务区或墓碑。此时下列命令都会无条件拒绝执行并返回 1（即使本机没有任何 Reality 实例），提示先恢复：`proxyctl node publish`、写默认 `nodes.conf` 的 `node add/edit/enable/disable/remove/migrate`（不带 `--publish` 也一样）、`proxyctl restore`、写入正式订阅根的 `proxyctl merge` / `proxyctl subscription build`、`install-proxy.sh` 的 install/update/rollback、`merge-nodes.sh`。恢复：

```bash
sudo proxyctl node publish --recover
```

- 处在“执行中/回滚中”的事务被回滚：三个文件恢复到事务前状态，staging 目录被删除，成功返回 0，并再做一次仅告警的 HTTPS 复验；已提交的事务只做向前清理（删除 staging 和事务区），已发布的内容保留；墓碑整体删除（不读取其内容）；只含 `journal.json.tmp` 或为空的事务区被丢弃；没有任何遗留时也返回 0。`recover` 自己被中断后可以直接再执行一次。
- 返回 **5**：保留了事务区，stderr 给出路径。原因是三个受管文件或 staging 的当前状态不属于该阶段允许的任何一种（例如 `restore` 或人手在两次操作之间改了文件、目录被替换、存在未登记的 `.proxyctl-txn-*` 临时文件、journal 的 schema 未知——请用 journal 里 `proxyctl_version` 所记录的版本执行 recover）或回滚超过 120 秒。5 不会修改任何路径和 journal。
- `sudo proxyctl node publish --recover --abandon`：仅当三个文件和 staging 都已经回到事务前状态、且没有未登记临时名时才可用；它直接删除事务区（返回 0），不做任何其他动作。条件不满足（包括已提交的事务）返回 1，不做任何修改。
- **仍然返回 5 时的人工出口**（例如路径被上面几类以外的程序改写，`--abandon` 又因为路径不在事务前状态而不可用）：先人工核对并妥善备份当前的 `nodes.conf`，确认 `nodes.conf`、`<subscription_root>/<token>/clash.yaml` 和 `sr.txt` 的当前内容可以接受之后，再清理 `/var/lib/singbox-sub-manager/publish/` 和 `/var/lib/singbox-sub-manager/.publish.tomb-*` 目录，随后执行一次 `sudo proxyctl node publish`，由它按当前的 `nodes.conf` 重新渲染并发布三个文件。同时清理 `dirname(subscription_root)`（通常是 `/var/www`）下残留的 `.proxyctl-publish-*` staging 目录，以及发布目录和 `/etc/singbox-sub-manager/` 里残留的 `.proxyctl-txn-*` 临时文件。事务区的快照含节点凭据：清理前不要把其中内容贴到 issue 或日志里。这是最后手段：只有在 `--recover` 与 `--abandon` 都不可用时才这样做。

### 锁顺序与并发保护

所有写路径统一遵循 `L1`（安装/共享 `proxyctl` 与默认 `nodes.conf`）→ `L2`（恢复/监控/订阅输出）→ `L3`（Reality 实例）→ `L4`（独立 Hysteria2 实例，`/run/lock/proxyctl-hysteria2.lock`）的固定锁序，释放顺序相反：

- `install-proxy.sh install`、`merge-nodes.sh`、写入正式订阅根（`/var/www/proxy-sub`）的 `proxyctl merge` / `subscription build` 均持 `L1 -> L2`；当调用支持 `--l1-fd`/`--l2-fd` 的新版 `proxyctl` 时，父子脚本通过内核级继承 fd 交接锁以抵抗父进程异常退出导致的失锁；调用确认旧版（如 `v0.10.2`）时，脚本会关闭子进程锁 fd 并由父进程维持持锁。写入非正式临时目录的 `merge` / `subscription build` 保持不加锁以便离线使用。
- 独立执行的 `proxyctl restore` 持 `L1 -> L2 -> L3 -> L4`（`--dry-run` 保持只读不加锁），并在持锁后拒绝 80/443 Reality 实例、不一致或未完成事务的 Reality/Hysteria2 实例，放行非 80/443 的合法 Reality 及合法独立 Hysteria2 实例。
- 写默认 `nodes.conf` 的兼容 CRUD 持 `L1`，在订阅中心主机上放行与合法 Reality/Hysteria2 实例共存，仅在纯节点机上拒绝写入。
- 若遇到 `another operation is in progress` 或 `monitor is holding the recovery lock`，等待正在运行的安装/发布/备份/监控结束或临时执行 `sudo proxyctl monitor pause` 后重试。

## 共享 `proxyctl` 替换兼容检查失败或自动回滚返回 5

全部 6 个会替换 `/usr/local/bin/proxyctl` 的入口（`install-proxy.sh install/update/rollback`、`merge-nodes.sh`、`bootstrap-node.sh` 及 `bootstrap-node.sh --upgrade`）在检测到本机存在 Reality 或独立 Hysteria2 实例资产时，都会按 `L3 -> L4` 采集资产指纹并反序释放，再对候选二进制分别执行只读 `node service show`（Reality）与 `node service show --type hysteria2`（Hysteria2，15 秒硬超时），重取 `L3 -> L4` 复核角色、事务状态与资产指纹快照：

- **兼容检查失败、超时或期间资产变化**：脚本立即中止，不会替换 `/usr/local/bin/proxyctl`，也不会修改配置。请先确认 `sudo proxyctl node service show` / `sudo proxyctl node service show --type hysteria2` 正常且没有未完成事务（必要时先执行 `sudo proxyctl node service recover` 或 `sudo proxyctl node service recover --type hysteria2`），再重试升级或回滚。
- **独立 Hysteria2 证书缺失/损坏或过期**：执行 `sudo proxyctl node service reinstall --type hysteria2` 可在事务内成对续签 `/etc/proxyctl-hy2/certs/server.crt` 与 `server.key`；若自检失败会自动成对回滚。
- **`proxyctl monitor` 跳过 `proxyctl-reality` 或 `proxyctl-hy2` 自愈或出现 `remote_probe_skipped: "no_singbox_runtime"`**：
  - 若本机正在执行 `proxyctl node service` 维护（`L3`/`L4` 占用）、实例状态已不再是 `Installed`、或目标 TCP/UDP 端口被其他进程占用/归属不可判定，`monitor` 会直接跳过本轮重启且不写入 `recovery_in_progress` 或冷却；待并发操作结束或释放端口后下个周期自动恢复。
  - 纯订阅中心未安装 `sing-box` 时，30 分钟远程探测会按预期跳过并记录 `remote_probe_skipped: "no_singbox_runtime"`，不影响本机 Caddy 监控与退出码。
- **`proxyctl restore`（含 `--dry-run`）返回退出码 3（纯订阅中心归档校验拒绝）**：
  - 纯订阅中心 `proxyctl backup` 仅打包订阅中心资产（不再归档 `/etc/sing-box/config.json`，也不触碰独立 Reality / Hysteria2 实例资产）。
  - `proxyctl restore` 在任何写盘与重启前强制校验三项规则：① 不得包含旧版 `etc/sing-box/config.json`；② 必须包含 `etc/singbox-sub-manager/install.json` 且 `"mode": "center"`；③ 必须包含 `etc/caddy/Caddyfile` 且含 `/.well-known/proxyctl-health` 健康路由。任一项不满足即返回退出码 3 且零写入。
