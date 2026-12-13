# 升级

v0.10 起有两类主机，升级入口不同。**先确认这台主机是哪一类**：订阅中心有 `/etc/singbox-sub-manager/install.json`，独立节点机（VLESS Reality / Hysteria2）没有（订阅中心角色的完整判定见 [reality-node.md](reality-node.md)）。

| 主机 | 升级入口 | 说明 |
|---|---|---|
| 订阅中心 | `sudo ./install-proxy.sh update` | 带更新会话、配置快照、健康检查和 `rollback`；见下文“订阅中心升级”。脚本必须与要升级到的二进制来自同一个 tag |
| 独立节点机（Reality / Hysteria2） | `sudo bash bootstrap-node.sh --upgrade` | 只升级 `proxyctl`（及其 `.sha256`），不 exec `proxyctl`、不改实例资产；持 `L1 -> L3 -> L4`，没有更新会话和回滚命令 |

两者不能互换：

- **不要**在独立节点机上运行 `install-proxy.sh update`：它的健康检查只适用于订阅中心，脚本要求本机订阅中心角色为“是”（`StatusYes`），否则拒绝执行并返回 1（同机合法共存了 Reality/Hysteria2 的订阅中心可正常执行 `update`）。
- **不要**在订阅中心上运行 `bootstrap-node.sh`（含 `--upgrade`）：它在角色不是“否”时返回 1，不下载、不修改。

## 节点机升级（`bootstrap-node.sh --upgrade`）

从**目标版本的 Release** 下载 `bootstrap-node.sh` 与 `checksums.txt`（脚本内置的版本就是目标版本，不接受环境变量或参数覆盖），校验通过后再执行（任一步或校验失败即停止）：

```bash
BASE="https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.12.0"
curl -fsSLO "${BASE}/bootstrap-node.sh" \
  && curl -fsSLO "${BASE}/checksums.txt" \
  && grep -E '^[0-9a-fA-F]{64} [ *]bootstrap-node\.sh$' checksums.txt | sha256sum -c - \
  && sudo bash bootstrap-node.sh --upgrade
```

要点（完整的顺序、锁、兼容检查、旧副本、信号和退出码见 [reality-node.md](reality-node.md) 的“升级”一节）：

- `--upgrade` 必须是唯一参数，否则返回 2。
- 本机 `proxyctl` 版本等于目标版本时返回 0（已是该版本，不下载、不修改）；高于目标版本返回 1（不降级）；不存在、`.sha256` 缺失或不符、版本不可解析时返回 1，不执行该二进制。
- 存在未完成的实例事务（`/var/lib/proxyctl-reality-txn/`、`/var/lib/proxyctl-hy2-txn/` 或对应 `.tomb-*` 墓碑）时返回 1，先分别执行 `sudo proxyctl node service recover` 或 `sudo proxyctl node service recover --type hysteria2`。
- 替换之前，新版本持 `L1 -> L3 -> L4` 采集资产指纹并对本机存在的 Reality / Hysteria2 实例分别做只读兼容检查（`node service show` / `node service show --type hysteria2`）；未知 schema、状态不一致、资产变化或超过 15 秒都会拒绝升级，已安装的文件和实例资产不变。
- 升级前的 `proxyctl` 与 `.sha256` 保存在 `/var/lib/proxyctl-bootstrap/previous/`（只保留最近一次）。替换或验证失败自动恢复旧版本：返回 4；恢复也失败返回 5，需人工介入。
- 成功后新版本固定的 sing-box 版本可能与实例当前使用的不同：执行 `sudo proxyctl node service show [--type hysteria2]` 查看，必要时 `sudo proxyctl node service reinstall [--type hysteria2]`。

退出码：`0` 成功或已是该版本，`1` 替换之前失败，`2` 用法错误，`4` 已恢复旧版本，`5` 需人工介入。

### 回退与修复

- **人工回滚**：本版本没有回滚命令。只有升级后只做过只读 `node service show`、没有执行过任何 `node service` 变更命令（包括失败或被取消的变更、`recover`）、且实例没有未完成事务时，才可以按 [reality-node.md](reality-node.md) 的步骤从旧副本换回旧版本；做过任何变更之后不要直接换回旧二进制，无法确认时不要执行。
- **安装文件修复**：升级被 SIGKILL 或断电打断，可能留下新二进制配旧 `.sha256`。普通运行会拒绝执行它；用**同一个目标 Release** 的 `bootstrap-node.sh` 加 `--replace-proxyctl` 修复，不要用更旧的脚本。这与上面的降级是两回事。

## 订阅中心升级

订阅中心用 `install-proxy.sh update` / `rollback`（无需域名参数）：

```bash
# 升级 proxyctl 到最新 Release
sudo ./install-proxy.sh update

# 回滚到最近一次完整升级会话（二进制 + 配置）
sudo ./install-proxy.sh rollback

# 回滚到指定升级会话，或仅恢复指定配置归档
sudo ./install-proxy.sh rollback --to 20260910T101112Z
sudo ./install-proxy.sh rollback --to backup-20260909T100000Z.tar.gz
```

### 执行顺序、中断与回滚语义

- **更新会话**：保存在 `/var/lib/singbox-sub-manager/updates/<时间戳>/`（目录 `0700`，文件 `0600`）。成功升级后保留最近一个成功会话供手动 `rollback`，失败会话一律保留。
- **固定流程**：校验纯中心状态与目标版本 `>= v0.11.0` → 用当前二进制创建配置快照并执行 `restore --dry-run`（若旧二进制尚不支持 `backup`/`restore`，则按仅升级二进制流程继续）→ 暂存当前二进制和 `.sha256` 到会话目录并写入 `session.meta` → 下载并校验候选二进制 → 用候选二进制对快照执行 `restore --dry-run` → 若本机存在 Reality/Hysteria2 资产，执行 15 秒硬超时的双协议只读 `node service show` 兼容门禁并复核指纹 → 原子替换二进制与校验文件 → 用新二进制执行 `proxyctl health --json`。
- **自动回滚**：健康检查失败时先恢复升级前配置快照；若 `restore` 返回非 0 则立即以退出码 `5` 中止并严禁回退二进制；配置恢复成功且资产指纹一致后才原子还原旧二进制。
- **`SIGINT`/`SIGTERM` 中断**：退出码 `130`。元数据落盘前中断会清理不完整会话且不触碰线上；落盘后中断保留会话，可用 `rollback` 恢复；健康检查期间中断不会自动回滚，需手动执行 `sudo ./install-proxy.sh rollback`。
- **重跑安装脚本注意**：`update` 后若再次执行 `sudo ./install-proxy.sh <domain> [email]`（等价语法：`sudo ./install-proxy.sh [install] --domain <domain> [--email <email>]`），会把 `proxyctl` 重置为脚本内置版本；需要保持当前版本时显式传 `sudo PROXYCTL_VERSION=<tag> ./install-proxy.sh <domain>`。
- **`rollback` 语义**：无参数时回滚最近一次完整会话（含 `session.meta`），先校验暂存旧二进制与 `.sha256` 哈希及版本 `>= v0.11.0`、执行只读兼容门禁，再恢复配置快照，最后复核指纹并原子替换二进制；当 `session.meta` 中显式记录空的 `config_snapshot=`（仅升级二进制的会话）时跳过配置恢复并直接执行二进制回退，而缺少 `config_snapshot` 字段、快照文件缺失/异常或 `proxyctl restore` 返回非 0 时一律立即中止，严禁替换二进制。`rollback --to <archive>` 仅恢复配置归档，不替换二进制。

### 纯订阅中心迁移与升级要求

- **旧订阅中心一次性迁移**：`install-proxy.sh update` 要求本机已彻底迁移为纯订阅中心（`install.json` 包含 `"mode": "center"`、Caddyfile 包含 `/.well-known/proxyctl-health`，且 `/etc/sing-box/config.json` 与 `/etc/systemd/system/sing-box.service` 均不存在），未清理时安装/升级会直接拒绝。未迁移的旧中心请以 root 按以下步骤手工完成迁移（会停止旧节点，任一步失败立即停止，切勿未完成备份校验即清理原文件）：
  1. 以 root 核实本机实际残留的旧路径（`/etc/sing-box/config.json`、`/etc/systemd/system/sing-box.service`），避免非 root 判断因目录权限漏检。
  2. 以 root 将实际存在的旧文件备份到仅 root 可访问（如 `0700`）的独立目录（`/etc/sing-box/config.json` 含旧凭据，勿公开），并逐项校验备份副本完整可恢复；备份或校验失败时立即停止，不继续后续步骤。
  3. 仅在确认存在旧 `sing-box` 服务时停止并禁用该 unit；若本机仅残留 `config.json` 而无 unit，跳过停用步骤。
  4. 仅移走已完成备份且校验通过的原残留文件，随后执行 `systemctl daemon-reload` 并复核两处旧路径均不再存在。
  5. 运行新版 `sudo ./install-proxy.sh <domain> [email]` 刷新配置（自动保留 token 与旧 `nodes.conf`）。若原机仍需承载 Hysteria2 节点，迁移后使用 `proxyctl node service install --type hysteria2` 部署独立 `proxyctl-hy2` 服务（会生成新凭据）；若保留的 `nodes.conf` 仍为旧竖线格式请先执行 `sudo proxyctl node migrate`，随后优先使用 `sudo proxyctl node edit --publish` 原地更新节点凭据（如需改名替换，先用新节点名 `add --publish` 再 `remove --publish` 旧节点；同名但字段不同的 `add --publish` 会被拒绝，且仅剩唯一启用节点时直接 `remove --publish` 也会被拒绝），避免客户端继续拿到旧凭据。
- **快照预检与空中心更新门禁**：`update` 在生成配置快照后、覆盖线上二进制前会分别用当前二进制和候选二进制执行 `restore --dry-run <snapshot>` 校验快照可恢复；健康检查门禁允许退出码 `0`，以及退出码 `2` 且全部非 `pass` 项均为 `status == "warn"` 且 `code == "uninitialized_subscription"` 的空中心状态，其他任何告警/失败或非法 JSON 一律触发自动回滚。
- **最低版本门禁**：纯订阅中心上的 `update` 与 `rollback` 均拒绝降级或替换到低于 `v0.11.0`（不支持纯中心与 `https.caddy`）的旧版二进制。
- **双协议节点兼容门禁（`v0.11.0+`）**：当主机存在 Reality 或独立 Hysteria2 节点资产时，所有二进制替换入口均按 `L1 [-> L2] -> L3 -> L4` 取锁、采集资产指纹并反序释放，分别执行 15 秒硬超时的 `node service show`（Reality）与 `node service show --type hysteria2`（Hysteria2），复核角色、未完成事务与资产指纹一致后才原子替换。

### 历史说明：v0.9 升到 v0.10（仅历史背景，勿作当前迁移步骤）

> **仅历史说明**：以下背景仅适用于当年 `releases/latest` 仍为 v0.10.x 的过渡期，**不可**作为当前升级或迁移步骤执行。

- **为何不能再运行旧版 `install-proxy.sh update`**：v0.9.0 的 `install-proxy.sh update` 固定拉取 GitHub `releases/latest`（当前已是 `v0.11.0+`），且在持 `L1` 锁调用 `proxyctl restore` 时不传递 `--l1-fd`；而 `v0.11.0+` 的 `proxyctl restore` 在未交接 `--l1-fd` 时会主动申请 `L1`（与持锁的旧脚本冲突），并且强制校验纯中心归档（拒绝含 `etc/sing-box/config.json`、缺 `"mode": "center"` 或缺 `/.well-known/proxyctl-health` 的旧快照）。因此**切勿**在 v0.9/v0.10 旧主机上用旧脚本执行 `update`。
- **历史资产变更记录**：自 v0.10 起，Release 的 `checksums.txt` 除两个 `proxyctl-linux-*` 二进制外，固定包含 `install-proxy.sh`、`merge-nodes.sh`、`bootstrap-node.sh` 三个脚本条目（共 5 份资产，文件名均不带路径）。
- **当前升级路径**：旧版（含 v0.9 / v0.10）订阅中心请直接先按下方命令从目标 Release（如 `v0.12.0`）同 tag 下载并校验新版脚本，再按上方 [纯订阅中心迁移与升级要求](#纯订阅中心迁移与升级要求) 完成旧配置备份、残留 `sing-box` 清理与重跑新版 `install-proxy.sh <domain> [email]`：

  ```bash
  TAG="v0.12.0"
  BASE="https://github.com/hlpclg/singbox-sub-manager/releases/download/${TAG}"
  curl -fsSLO "${BASE}/install-proxy.sh" \
    && curl -fsSLO "${BASE}/merge-nodes.sh" \
    && curl -fsSLO "${BASE}/checksums.txt" \
    && grep -E '^[0-9a-fA-F]{64} [ *]install-proxy\.sh$' checksums.txt | sha256sum -c - \
    && grep -E '^[0-9a-fA-F]{64} [ *]merge-nodes\.sh$' checksums.txt | sha256sum -c -
  ```

  两个脚本的 `sha256sum -c -` 均须报 OK（任一缺失或不匹配即停止），再用它们替换本机旧副本。
- **删除旧版脚本副本（降级警告）**：升级完成后务必**删除**各目录中残留的旧版脚本副本（例如内置 `PROXYCTL_VERSION=v0.9.0` 等旧版本号的拷贝）。脚本内置的 `PROXYCTL_VERSION` 与本机二进制版本不同时，下一次 `install` 或 `merge` 会把本机二进制替换成脚本内置的版本；脚本版本更旧时这就是**降级**。同一个 tag 的脚本与二进制不会互相替换。

不要从 `main` 分支下载脚本，也不要混用不同 Release tag 的二进制与脚本。

### 对 `update`、`monitor` 和发布的影响

- **备份取 L2**：v0.10 起 `proxyctl backup` 创建归档时要取 L2（monitor 使用的锁，等待上限 30 秒）。`install-proxy.sh update` 在更新前做的快照走 `backup`；如果 monitor 恰好有一轮运行超过 30 秒，快照会因锁超时失败，**更新随之中止，不做任何替换**，可以直接重试。
- **发布与 monitor**：`proxyctl node publish` 和带 `--publish` 的变更持有 L1 + L2。发布持有 L2 的这段时间（最长约为 HTTPS 验证超时加渲染时间），`proxyctl monitor` 的 TryLock 可能失败并返回 3，对应的 systemd unit 那一轮会显示为 failed，下一轮自动恢复正常，不需要处理。
- **锁边界与串行范围**：所有写路径统一遵循 `L1 -> L2 -> L3 -> L4` 锁序。`install-proxy.sh install`、`merge-nodes.sh`、`proxyctl node publish`、带 `--publish` 的变更以及写入正式订阅根的 `proxyctl merge` / `subscription build` 均持 `L1 -> L2`（与 `backup`/`restore`/`monitor` 串行）；默认路径的兼容模式 CRUD 持 `L1`；独立执行的 `proxyctl restore` 持 `L1 -> L2 -> L3 -> L4`（`--dry-run` 不加锁）；仅写入非正式临时目录的 `merge` / `subscription build` 保持不加锁以便离线使用。标准发布入口是 `proxyctl node publish`。
