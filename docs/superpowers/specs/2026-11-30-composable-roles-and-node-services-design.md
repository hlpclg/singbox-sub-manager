# 可组合主机角色与独立节点服务 — 设计规格（v7 定稿）

- 日期：2026-11-30
- 版本策略：正式发布严格使用 `vMAJOR.MINOR.PATCH` 数字 tag（`.github/workflows/release.yml` 增加严格正则门禁校验）；以下里程碑 1/2/3 分别对应可独立发布的数字版本（如 `v0.11.0` / `v0.12.0` / `v0.13.0`，若合并发布则统一为首个包含该能力的数字版本）
- 状态：已通过 Sol 独立复审批准，可进入实施计划阶段
- 关联文档：
  - `docs/superpowers/specs/2026-09-18-v0.10-reality-node-install-design.md`（v0.10 独立 Reality 节点设计）
  - `docs/superpowers/specs/2026-09-25-suite-update-rollback-design.md`（套件统一更新草案，保持独立）

## 1. 背景、定位与目标

### 1.1 背景与定位

本项目当前为单人自用多台 VPS + 单个订阅中心的场景。v0.10 遗留两处不合理设计：
1. Hysteria2 只能通过 `install-proxy.sh` 部署，强绑域名和 Caddy 订阅中心，导致多节点时每台机器都被迫成为订阅中心。
2. 订阅中心与本机 VLESS Reality 被角色级硬互斥挡住，少机部署无法在订阅中心本机跑非 443 端口的 VLESS Reality。

本规格直接收敛到单一清晰架构：**订阅中心只负责订阅下发；所有代理服务（VLESS Reality、Hysteria2）统一由 `proxyctl node` 管理，可自由组合在任意主机上。**

### 1.2 目标

1. **订阅中心纯粹化**：`install-proxy.sh` 默认且只安装纯订阅中心（Caddy + 域名证书 + 订阅目录 + token + `proxyctl` + `proxyctl-monitor.timer`），不再捆绑安装旧版 `sing-box.service` 和自签 Hysteria2。
2. **订阅中心同机部署 VLESS Reality**：解除角色级硬互斥，改为按端口互斥（订阅中心存在时，Reality 禁止占用 TCP 80/443，交互菜单默认 `8443`，CLI 保持默认 `443`）。
3. **独立 Hysteria2 节点机**：`proxyctl node service` 统一支持 `--type vless-reality|hysteria2`（缺省 `vless-reality`），免域名、免 Caddy，复用 `bootstrap-node.sh` 和事务引擎，装完打印可粘贴的 `proxyctl node add --publish --type hysteria2 ...` 命令。
4. **组件化 `health` 与 `monitor`**：按本机实际安装的组件动态编排健康检查与自愈，且不掩盖配置损坏；空订阅中心支持完整的“安装 → 更新 → 首次发布”闭环。

### 1.3 非目标

- 不维护 `install-proxy.sh`“中心 + 旧版 `sing-box.service`”双模式共存或跨模式归档互转（已有旧订阅中心按 §5.1 一次性重装迁移）。
- 不做 Caddy layer4 / SNI 分流以在订阅中心上复用 TCP 443。
- 不支持同机同协议多实例（每台主机最多 1 个订阅中心 + 1 个 Reality 实例 + 1 个 Hysteria2 实例）。
- 不引入节点机到订阅中心的远程推送或 SSH 自动注册。
- 不把 Reality 或 Hysteria2 实例私钥纳入订阅中心的 `proxyctl backup/restore` 归档。

## 2. 全局约束

以下约束高于后续实施计划中的所有 Task，不得被单个 Task 覆盖或放宽：

- **G1 资产独占隔离**：订阅中心（`/etc/singbox-sub-manager/`、`/etc/caddy/Caddyfile`、`/var/lib/singbox-sub-manager/`）、Reality 实例（`/etc/proxyctl-reality/`、`/var/lib/proxyctl-reality/`、`proxyctl-reality.service`）、Hysteria2 实例（`/etc/proxyctl-hy2/`、`/var/lib/proxyctl-hy2/`、`proxyctl-hy2.service`）三者资产与事务目录完全独立，互不读写。
- **G2 全局单调锁顺序与无循环依赖**：
  - 锁级别固定升序 `L1 -> L2 -> L3 -> L4`，释放逆序：
    - `L1`：`/run/lock/singbox-sub-manager.lock`（共享 `proxyctl` 二进制、`install-proxy.sh`、默认 `nodes.conf`、订阅发布、独立 `restore`、`merge-nodes.sh`）
    - `L2`：`/run/lock/singbox-sub-manager-monitor.lock`（`monitor`、`backup`、`restore`、订阅发布、`install-proxy.sh install`、正式目录 `merge`）
    - `L3`：`/run/lock/proxyctl-reality.lock`（Reality 实例生命周期）
    - `L4`：`/run/lock/proxyctl-hysteria2.lock`（Hysteria2 实例生命周期）
  - 底层 `flock` 原语下沉到独立叶子包（不依赖 `internal/monitor`），消除 `hostlock -> monitor` 依赖，使 `monitor`、CLI 与 `backup` 可统一按序加锁。
  - `hostlock.Acquire` 遇到未知 `Level` 必须返回错误，不得静默跳过。
  - 所有 shell 脚本遵守同一锁顺序；在 `exec` 或调用自行取锁的子进程前必须关闭对应锁 fd。
- **G3 资源与目标状态互斥**：
  - 订阅中心独占 TCP 80、TCP 443；Reality 同机部署禁止使用 80/443（包括停机但保身份的实例）。
  - 订阅中心角色为 `StatusUncertain` 时，禁止安装或重装任何本机代理实例。
  - 若主机残留旧版 `/etc/sing-box/config.json` 或 `sing-box.service`，禁止安装独立 `proxyctl-hy2.service`（提示先停用并清理旧版服务）。
- **G4 统一事务与恢复模型**：独立 Hysteria2 实例完全复用 `internal/transaction` 的 journal、dirfd/`O_NOFOLLOW`、本机门禁与自动回滚引擎。
- **G5 CLI 与版本兼容**：
  - `proxyctl node service <subcmd>` 不传 `--type` 时等价 `--type vless-reality`。
  - `.github/workflows/release.yml` 强制校验发布 tag 匹配 `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`。

## 3. 主机组件视图与故障可见性

`internal/role` 保留 `DetectSubscriptionCenter` 三态结果（`StatusYes` / `StatusNo` / `StatusUncertain`），并新增只读聚合结构 `HostComponents`：

| 组件 | 启用判定（是否纳入健康检查） | 健康/实例状态 |
|---|---|---|
| 订阅中心 | `role != StatusNo`（即 `install.json`、默认 token、默认 `nodes.conf` 任一存在） | `StatusYes`（完整）或 `StatusUncertain`（损坏/残缺） |
| 独立 Reality 实例 | `realitynode.DetectInstanceState != StatusNotInstalled` | 5 态（未完成事务/未安装/已安装/已卸载保身份/不一致） |
| 独立 Hysteria2 实例 | `hy2node.DetectInstanceState != StatusNotInstalled` | 5 态 |

故障可见性约束：
- 只要 `role != StatusNo`，订阅中心组件即视为“已启用”。当 `role == StatusUncertain` 时，健康检查必须显式输出 `role.center` 为 `FAIL`（逐项列出缺失/损坏项），避免 `internal/health/source.go` 通过 Caddyfile 或旧 token 路径回退把角色损坏掩盖成 `PASS`。
- 只有 `role == StatusNo`（纯节点机）才跳过订阅中心检查。

## 4. 锁编排、反向拦截与二进制替换门禁

### 4.1 锁获取矩阵与父子交接契约

| 入口 | 锁序列 | 说明 |
|---|---|---|
| `install-proxy.sh install` | `L1 -> L2`（兼容检查阶段涉及 `L3`/`L4` 时按 §4.3 交接） | 全程与 `backup`、`restore`、`monitor`、`publish`、`merge` 串行，消除重跑安装与备份/监控的并发写竞争 |
| `install-proxy.sh update / rollback` | `L1`（调用子进程时显式交接） | 调 `backup` 关 fd 9 由子进程取 `L2`；调 `restore --dry-run` 关 fd 9（只读不取锁）；调 `restore --l1-fd=9` 继承 fd 9 由子进程取 `L2 -> L3 [-> L4]`；兼容检查与自动回滚见 §4.3 |
| `proxyctl backup` | `L2` | 只读打包纯订阅中心资产（里程碑 2 起不再归档 `/etc/sing-box/config.json`） |
| `proxyctl restore --dry-run` | 无锁（只读） | 保留现有只读不取锁契约，仅校验归档与纯中心规则，不写盘、不重启 |
| `proxyctl restore`（独立写路径） | `L1 -> L2 -> L3 [-> L4]` | 补齐 L1，消除与 `install-proxy.sh` 及默认 `nodes.conf` CRUD 的写竞争 |
| `proxyctl restore --l1-fd=N`（内部） | 继承父进程 `L1` fd + `L2 -> L3 [-> L4]` | 仅用于 `install-proxy.sh` 已持 L1 的子进程调用 |
| `proxyctl merge` / `subscription build` | 写入正式订阅根时取 `L1 -> L2`；`--l1-fd=N --l2-fd=M` 用于已持 `L1 -> L2` 的父进程（`install-proxy.sh`、`merge-nodes.sh`） | 写入非正式订阅根的临时/测试目录时不取锁，保持离线用法和单测兼容 |
| `proxyctl node publish` / `--publish` CRUD | `L1 -> L2` | 沿用 v0.10 |
| 默认 `nodes.conf` 兼容 CRUD | `L1` | 沿用 v0.10 |
| `proxyctl node service`（Reality） | 变更取 `L1 -> L3`；`show` 只取 `L3`（10 秒） | 沿用 v0.10 |
| `proxyctl node service`（Hy2） | 变更取 `L1 -> L4`；`show` 只取 `L4`（10 秒） | 里程碑 3 引入 |
| `proxyctl monitor` | `L2`（TryLock）；自愈实例时顺次 `TryLock(L3)` 或 `TryLock(L4)` | 严格遵守 `L2 -> L3 / L4`；见 §7.3 |
| `bootstrap-node.sh` 首次安装 | `L1` | `exec proxyctl` 前关闭 fd 9 |
| `bootstrap-node.sh --upgrade` | `L1 -> L3 [-> L4]` | 兼容检查时反序释放实例锁并关闭子进程 fd，查完按序重取 |

**`--l1-fd` 与 `--l2-fd` 内核级继承锁交接契约（抗 `SIGKILL` 竞态）**：
- 父进程（`install-proxy.sh`、`merge-nodes.sh`）持有 `L1`（fd 9）及 `L2`（fd 8）后，调用 `proxyctl restore --l1-fd=9` 或 `proxyctl merge --l1-fd=9 --l2-fd=8` 时**保持对应锁 fd 打开供子进程继承**。由于 `flock(2)` 绑定在内核 open file description 上，即使父进程在子进程写入期间被 `SIGKILL` 杀掉，内核仍维持锁有效直至子进程退出，无关进程无法趁隙抢锁。
- 子进程启动后、在任何写操作或派生孙进程之前必须完成三步校验与防护：
  1. 对继承的 fd 立即设置 `FD_CLOEXEC`，防止孙进程（`systemctl`、`caddy` 等）泄漏锁；
  2. 校验 `fstat(fd)` 与 `stat(lockPath)` 的 `(dev, ino)` 相同（确认 fd 指向目标锁文件）；
  3. 读取 `/proc/self/fdinfo/<fd>`，校验存在 `lock:` 行且包含 `FLOCK` 与 `WRITE`（Linux 内核证明**该 fd 自身**当前正持有排他 `flock`，无关进程持锁时传入未加锁 fd 不会出现此行，无法伪造）。
- 任一校验不通过立即返回退出码 1，拒绝执行。
- **继承 fd 释放规则**：子进程退出时**仅 `close(fd)`**，**严禁**对继承的 fd 调用 `flock(fd, LOCK_UN)`（复用 `Unlock()` 中的 `LOCK_UN` 会直接解除父进程仍依赖的 open file description 锁）。
- 独立 `restore`、父子 `--l1-fd`、直接 `merge`、父子 `--l1-fd/--l2-fd`、**无关进程持锁且传入未加锁 fd 拒绝**、**父进程被 `SIGKILL` 后子进程仍持有锁直至写完退出**，以及**子进程先退出而父进程继续运行时第三方仍无法取得锁**，均须由真实 `flock` 集成测试验证。

### 4.2 按操作与目标状态的反向拦截

**顶层公共前置条件（发布事务保护）**：
- 以下全部入口在持锁后**无条件**检查遗留发布事务区（`/var/lib/singbox-sub-manager/publish`）与墓碑（`/var/lib/singbox-sub-manager/.publish.tomb-*`），只要存在即拒绝执行（返回退出码 1，提示先执行 `proxyctl node publish --recover`），**即使本机没有任何 Reality/Hy2 实例**：
  - `install-proxy.sh install / update / rollback`
  - `proxyctl restore`
  - `merge-nodes.sh` 及写入正式订阅根的 `proxyctl merge`
  - 默认 `nodes.conf` 兼容 CRUD

不再共用单一 `legacyGuardReason`，各操作按目标状态独立判定：

1. **`proxyctl node service install / reinstall`（Reality）**：
   - 角色检查：`StatusUncertain` 返回 1；`StatusYes` 与 `StatusNo` 均允许。
   - `role == StatusYes` 时：`install` 若 `--port` 为 `80` 或 `443`，预检与持锁复查均返回 1；`reinstall` 复查 `instance.json.listen_port`，若为 `80` 或 `443` 返回 1。
   - 交互菜单：`role == StatusYes` 时安装项可用，`--port` 默认 `8443` 并在确认前拒绝 `80`/`443`；对历史 `80`/`443` 实例，重装项直接显示阻断原因。stdout 保持 v0.10 既有粘贴块契约（`install` 与已安装来源 `reinstall` 输出单行可执行 `add` 命令，保留身份来源 `reinstall` 输出单行可执行 `enable` 命令及 `#` 备选 `add`），`role == StatusYes` 时 stderr 提示可直接在本机执行。

2. **`install-proxy.sh install` 与 `proxyctl restore`**：
   - 持锁后先执行上述**发布事务保护**，再检查本机 Reality / Hy2 实例状态（`DetectInstanceState`）：
     - 存在未完成实例事务或墓碑：拒绝（退出码 1）。
     - 实例状态为 `Inconsistent`（含空状态目录、孤立 unit 等残缺资产）：拒绝（退出码 1）。
     - Reality 状态为 `Installed` 或 `UninstalledKeepIdentity`：读取可信 `instance.json.listen_port`，若为 `80` 或 `443` 一律拒绝（即使停机或传 `restore --no-restart`）。
     - 合法的非 80/443 Reality 实例与合法的独立 Hy2 实例：允许共存。
   - `proxyctl restore` 落盘前校验归档清单与内容（不满足任一项即返回退出码 3，不做任何写入）：
     1. 归档不得包含旧版 `etc/sing-box/config.json`；
     2. 归档必须包含 `etc/singbox-sub-manager/install.json` 且解析后 `"mode" == "center"`；
     3. 归档必须包含 `etc/caddy/Caddyfile` 且包含 `/.well-known/proxyctl-health`。
   - 边界契约：`backup` / `restore` 仅读写订阅中心资产，绝不触碰 `/etc/proxyctl-reality/`、`/var/lib/proxyctl-reality/`、`/etc/proxyctl-hy2/`、`/var/lib/proxyctl-hy2/`。

3. **`install-proxy.sh update` 与 `install-proxy.sh rollback`**：
   - 持锁后必须校验**发布事务保护**与**订阅中心角色为 `StatusYes`**（防止在纯节点机上误跑替换共享二进制）。
   - `update` 额外校验本机已彻底迁移为纯订阅中心：`install.json` 包含 `"mode": "center"`、Caddyfile 包含 `/.well-known/proxyctl-health`，**且 `/etc/sing-box/config.json` 与 `/etc/systemd/system/sing-box.service` 均不存在**；任一项不满足即拒绝 `update`（退出码 1）并提示先完成 §5.1 清理与一次性重装迁移。
   - `update` 在 `proxyctl backup` 生成升级前配置快照后、**覆盖线上二进制之前**，必须用 `proxyctl restore --dry-run <snapshot>`（复用于 `restore` 的同一套纯中心归档校验规则）验证该快照可恢复；若快照校验失败（例如 `install.json` 因硬链接被 `backup` 跳过导致归档缺项），立即中止 `update`（退出码 1），线上二进制与配置原样不动。
   - `update` 与 `rollback` 在纯订阅中心上均须校验候选二进制版本 `>= <PURE_CENTER_RELEASE_VERSION>`（支持纯中心与 `https.caddy` 的首个版本），拒绝降级或替换到仍要求 `sing-box` 的旧版二进制。

4. **默认 `nodes.conf` 兼容 CRUD（`cmd/proxyctl/node.go`）**：
   - 持 `L1` 后先检查**发布事务保护**；仅当 `role == StatusNo` 且存在任一 Reality/Hy2 实例资产时拒绝写入（防止纯节点机误建 `nodes.conf`）；`role == StatusYes` 共存时正常放行。

### 4.3 共享 `/usr/local/bin/proxyctl` 替换的统一兼容门禁

以下全部 6 个会替换 `/usr/local/bin/proxyctl` 的入口，在覆盖线上二进制（以及 `rollback` 恢复配置归档）**之前**，若本机存在 Reality 或 Hy2 实例资产（非 `NotInstalled`），必须用候选二进制执行只读兼容检查：
- `install-proxy.sh install`
- `install-proxy.sh update`
- `install-proxy.sh rollback`（见下方严格执行顺序）
- `merge-nodes.sh`（版本不匹配需要下载替换时）
- `bootstrap-node.sh`（含 `--replace-proxyctl` 覆盖已有二进制的路径）
- `bootstrap-node.sh --upgrade`

兼容检查统一流程：
1. 按序持有当前所需锁（例如 `install-proxy.sh` 已持 `L1` 时顺次取 `L3 [-> L4]`；`bootstrap-node.sh` 取 `L1 -> L3 [-> L4]`），确认对应实例无未完成事务/墓碑。
2. 对存在资产的实例目录采集只读指纹快照（路径、类型、属主、mode、内容哈希）。
3. 保持 `L1`（及 `install` 持有的 `L2`），按反序释放实例锁（`L4` 后 `L3`），在关闭全部锁 fd 的独立会话子进程中以 15 秒超时运行候选二进制：
   - 存在 Reality 资产：运行 `<cand> node service show`（**不传 `--type`**，确保与 v0.10 候选二进制严格模式兼容）。
   - 存在 Hy2 资产（里程碑 3 起）：运行 `<cand> node service show --type hysteria2`（旧二进制不认识 `--type` 返回退出码 2，安全阻断不兼容降级）。
4. 任一 `show` 非 0 或超时即中止，不替换二进制、不修改配置。
5. 按序重取 `L3 [-> L4]`，复查角色、事务状态与资产快照完全一致。

**`install-proxy.sh rollback` 与 `update` 自动回滚的严格顺序、失败阻断与实例锁交接**：
1. **手动 `install-proxy.sh rollback`**：
   1. 父进程持 `L1`，校验发布事务保护与订阅中心角色为 `StatusYes`。
   2. **先于任何写操作和 `show` 执行**：校验暂存旧二进制与 `.sha256` 均为普通文件、两者哈希互验且与 `session.meta` 一致；校验候选版本 `>= <PURE_CENTER_RELEASE_VERSION>`（里程碑 2 起）。任一项不通过直接退出（退出码 1），不执行候选二进制、不修改配置。
   3. 若本机存在 Reality/Hy2 实例资产，按上述流程 1–5 完成只读 `show` 兼容检查并记录基线指纹快照；**随后反序释放 `L4`、`L3`（仅保留 `L1`）**，防止阻塞下一步子进程。
   4. **配置快照判定与恢复**：检查 `session.meta` 中的配置快照字段：
      - 若 `session.meta` **缺失该字段**（无法判定），或**已声明**配置快照但目标文件缺失或不是普通文件：立即中止 `rollback`（退出码 1），严禁跳过恢复直接替换二进制；
      - 仅当 `session.meta` **字段显式记录为无快照**（纯二进制升级会话）：跳过 `restore` 并打印告警，直接进入第 5 步；
      - 若快照存在：父进程保持 fd 9 打开调用 `proxyctl restore --l1-fd=9`，由子进程校验 fd 9 后按 `L2 -> L3 [-> L4]` 取锁完成配置恢复并释放 `L4 -> L3 -> L2`（仅 `close(9)`，不 `LOCK_UN`）。**若 `restore` 返回非 0（拒绝、失败、已回滚或超时），立即中止 `rollback`（原样返回失败/退出码 5 提示人工介入），严禁替换 `/usr/local/bin/proxyctl` 或 `.sha256`**。
   5. 仅当第 4 步 `restore` 返回 `0`（或 `session.meta` 字段显式记录为无快照的纯二进制会话）后，父进程按序重取 `L3 [-> L4]`，复查无未完成 Reality/Hy2 事务且实例资产快照与第 3 步完全一致，然后原子替换 `/usr/local/bin/proxyctl` 与 `.sha256`，校验通过后按 `L4 -> L3 -> L1` 逆序释放。
2. **`install-proxy.sh update` 健康检查失败后的自动回滚**：
   - 复用同一失败阻断与锁交接规则：确保父进程未持有 `L3`/`L4`（仅持 `L1`）→ 调用 `proxyctl restore --l1-fd=9` 恢复升级前配置快照 → **若 `restore` 返回非 0，立即以退出码 5 中止并保留会话，严禁回退二进制** → 仅当 `restore` 返回 `0` 后，校验暂存旧二进制与 `.sha256` 哈希匹配 `session.meta`，并在存在 Reality/Hy2 资产时取 `L3 [-> L4]` 复查无未完成事务且资产快照与升级前一致，再原子恢复旧二进制与 `.sha256` 并校验。

## 5. 纯订阅中心、一次性迁移与空中心闭环

### 5.1 纯订阅中心安装与旧中心一次性迁移

- **新装 / 重装**：`sudo ./install-proxy.sh [install] <domain> [email]`（及 `--domain` 形式）直接安装纯订阅中心：
  - 仅检查 TCP 80 和 TCP 443，不检查 UDP 443。
  - 不下载 `/usr/local/bin/sing-box`，不生成自签证书，不创建 `/etc/sing-box/config.json` 和 `sing-box.service`。
  - 创建 `<subscription_root>/<token>/` 目录（属主 `caddy:caddy`，权限 `0755`）。
  - Caddyfile 在 `$DOMAIN` 站点块内增加内置健康探测路由：
    ```caddyfile
    $DOMAIN {
      handle /.well-known/proxyctl-health {
        respond "ok" 200
      }
      root * $SUB_ROOT
      file_server
    }
    ```
  - 若 `/etc/singbox-sub-manager/nodes.conf` 不存在，初始化为带分节头部的空文件（`# schema-version: 2\n`，权限 `0600`）。
  - 节点发布：若 `nodes.conf` 已有启用节点，调用 `proxyctl merge --l1-fd=9 --l2-fd=8` 生成订阅；若尚无启用节点，跳过 `merge` 并提示用 `sudo proxyctl node add --publish ...` 添加首个节点。
  - 安装后本机 HTTPS 门禁：通过 `127.0.0.1:443`（SNI/Host=`$DOMAIN`）请求 `/.well-known/proxyctl-health`，要求 HTTP 200 且正文为 `ok`。
  - 写入 `install.json`（保留 `# 13. Write install state` 注释锚点与 `0644` 原子写入）：
    ```json
    {
      "mode": "center",
      "domain": "<domain>",
      "caddy_config": "/etc/caddy/Caddyfile",
      "subscription_root": "/var/www/proxy-sub",
      "token_file": "/var/lib/singbox-sub-manager/token"
    }
    ```
- **旧订阅中心一次性迁移步骤**：
  1. 停用并清理旧版 Hysteria2 服务：`sudo systemctl disable --now sing-box && sudo rm -f /etc/systemd/system/sing-box.service /etc/sing-box/config.json && sudo systemctl daemon-reload`。
  2. 运行新版 `sudo ./install-proxy.sh <domain> [email]` 刷新 Caddyfile（补齐 `/.well-known/proxyctl-health`）、`install.json`（写入 `"mode": "center"`）与 `proxyctl` 二进制（自动保留既有 token 与 `nodes.conf`）。
  3. 若本机仍需提供 Hysteria2 节点，改用 `sudo proxyctl node` 安装独立 Hysteria2 服务并注册。
  - **硬性前置检查**：若 `/etc/sing-box/config.json` 或 `/etc/systemd/system/sing-box.service` 仍存在，`install-proxy.sh install` **拒绝执行**（退出码 1，不做任何修改）并打印上述清理命令，确保不会出现“带 `"mode": "center"` 但残留旧 `sing-box` 配置”的半迁移状态。

### 5.2 空中心首次发布闭环

- `internal/nodes`：仅含 `# schema-version: 2` 注释头（无节点条目）的 `nodes.conf` 解析为 `FormatSectioned`（0 节点）；`publish.Precheck` 在有效订阅中心（`role == StatusYes`）上同时允许 `FormatSectioned`（0 节点）与 `FormatEmpty` 执行 `add --publish`。
- 严格底线不变：任意发布动作计算出的**最终启用节点数**必须 `>= 1`（空中心直接执行 `node publish` 或禁用/删除最后一个启用节点仍返回退出码 1）。

### 5.3 空中心的健康检查与更新门禁

- 保留既有检查 ID 不变更：`subscription.token`、`subscription.clash`、`subscription.sr`、`http.subscription`、`service.caddy`、`port.tcp443`、`port.tcp80`、`config.caddy`、`tls.certificate`、`tls.expiry`、`dns.resolve`、`disk.space`；新增 `https.caddy`（探测 `/.well-known/proxyctl-health`）和 `role.center`（仅在 `StatusUncertain` 时输出 `FAIL`）。
- 首发前 `WARN` 的严格判定条件：仅当 `role == StatusYes` 且 `nodes.Load(defaultNodesPath)` **成功解析**且启用节点数为 `0` 时，`subscription.clash`、`subscription.sr`、`http.subscription` 返回 `StatusWarn` 并携带机器可读字段 `"code": "uninitialized_subscription"`。若 `nodes.conf` 缺失、损坏或 `role == StatusUncertain`，一律报 `FAIL`。
- `install-proxy.sh update` 健康门禁：
  - `proxyctl health --json` 退出码 `0`：通过。
  - 退出码 `2`（`DEGRADED`）：解析 JSON（空输出或非法 JSON 一律判失败），**当且仅当**检查列表非空且所有非 `PASS` 项均为 `status == "warn"` 且 `code == "uninitialized_subscription"` 时放行；任何其他 `WARN` 或 `FAIL` 一律触发自动回滚。

## 6. 独立 Hysteria2 节点机（`proxyctl node service --type hysteria2`）

### 6.1 CLI 与交互菜单

- 严格模式子命令统一增加可选 `--type vless-reality|hysteria2`（缺省 `vless-reality`）：
  ```bash
  proxyctl node service install   [--type vless-reality|hysteria2] --name NAME --server ADDR [--port PORT] [--sni SNI]
  proxyctl node service reinstall [--type vless-reality|hysteria2] [--singbox-version V --singbox-sha256 H]
  proxyctl node service show      [--type vless-reality|hysteria2]
  proxyctl node service uninstall [--type vless-reality|hysteria2] [--purge [--export-backup PATH]]
  proxyctl node service recover   [--type vless-reality|hysteria2] [--abandon]
  ```
- `--type hysteria2` 参数与默认：
  - `--name`、`--server` 必填（规则同 Reality：IPv4 或主机名，拒绝 IPv6 字面量与 `-` 开头节点名）。
  - `--port` 默认 `443`（UDP 1–65535）。
  - `--sni` 默认 `www.bing.com`（主机名，拒绝 IP 字面量）。
  - 预检若检测到旧版 `sing-box.service` 或 `/etc/sing-box/config.json` 存在，拒绝安装（退出码 1）。
- 交互菜单 `sudo proxyctl node`：
  - 角色行显示：`主机角色：订阅中心=<...>；Reality=<...>；Hysteria2=<...>`。
  - “本机代理服务”安装时选择协议（VLESS Reality / Hysteria2），管理操作按协议定位实例。
  - “本机订阅中心 → 添加远程节点”同时支持 `vless-reality` 和 `hysteria2`。
- `bootstrap-node.sh`：首次安装仅限 `role == StatusNo` 并原样透传 `--type hysteria2 ...`；`--upgrade` 按 §4.3 执行双协议锁交接与只读兼容检查。

### 6.2 独占资产、证书、UDP 归属与自检

| 资产 | 路径 | mode |
|---|---|---|
| systemd unit | `/etc/systemd/system/proxyctl-hy2.service` | 0644 |
| 配置目录 / 配置 | `/etc/proxyctl-hy2/`、`/etc/proxyctl-hy2/config.json` | 0700 / 0600 |
| 自签证书 / 私钥 | `/etc/proxyctl-hy2/certs/server.crt`、`server.key` | 0644 / 0600 |
| 状态目录 | `/var/lib/proxyctl-hy2/` | 0700 |
| 身份凭据 | `/var/lib/proxyctl-hy2/secrets.json`（`password`、`obfs_password`） | 0600 |
| 实例参数 | `/var/lib/proxyctl-hy2/instance.json`（`name`、`server`、`listen_port`、`sni`、`selfcheck_port`） | 0600 |
| manifest | `/var/lib/proxyctl-hy2/manifest.json`（`schema=1`） | 0600 |
| 私有二进制 | `/usr/local/lib/proxyctl-hy2/versions/<version>/sing-box` | 目录 0755，文件 0755 |
| 事务区 / 墓碑 | `/var/lib/proxyctl-hy2-txn/`、`/var/lib/.proxyctl-hy2-txn.tomb-<txn_id>/` | 0700 / 0600 |
| 实例锁（L4） | `/run/lock/proxyctl-hysteria2.lock`（非实例资产，不入 manifest） | — |

- **自签证书生命周期**：
  - `install` 生成 24 字节随机 hex `password`/`obfs_password` 及自签 X.509 证书（`CN=<sni>` 且含 `DNSNames: [<sni>]` 的 SAN，有效期 365 天）。
  - 证书与私钥写入及 `reinstall` 续签（缺失、公钥不匹配或剩余不足 30 天）在事务内成对执行，回滚时成对恢复原证书与私钥。
  - `uninstall`（保身份）保留 `secrets.json`、`instance.json`、`manifest.json`，删除 unit、config、certs 与私有二进制；`reinstall` 复用原密码并按 `instance.json.sni` 重新签发证书。
- **UDP 归属与门禁**：
  - **启动后门禁（`BuildGate`）**：要求 unit `ActiveState=active`，UDP `<listen_port>` 已绑定（兼容 IPv4 `0.0.0.0`、IPv6 `::` 双栈通配及多 socket），socket 归属 `MainPID`，且 `/proc/<MainPID>/exe` 匹配目标私有 `sing-box`。
  - **重启前归属检查（`monitor`）**：允许以下两种状态执行重启：① 服务已停机（`MainPID=0`）且目标 UDP 端口空闲；② 服务活跃（`MainPID>0`）且目标 UDP 端口的全部监听 socket 均归属该 `MainPID`。若端口被其他 PID 占用或端口已绑定但归属不可判定，拒绝重启。
- **本地三端点自检与客户端信任**：
  - 临时 Hy2 客户端（使用已安装的私有 `sing-box`）→ 本机 `proxyctl-hy2`（`127.0.0.1:<listen_port>`）→ `proxyctl` 自持 HTTP 端点（`127.0.0.1:<selfcheck_port>` 返回随机 nonce）；服务端生产配置内置私网拒绝列表，仅放行 `127.0.0.1/32` 的 `selfcheck_port`。
  - 超时或取消时对临时客户端进程组发 `SIGKILL` 并 `Wait`，并关闭自检监听器。
  - 信任策略统一：`internal/render/render.go`、本地自检客户端与 `internal/health/remote/config.go` 对 Hysteria2 均显式配置 `tls.insecure = true` 与 `server_name = <sni>`，以同一自签证书验收本地自检与远程探测。
- **粘贴输出与 `--min-version`**：
  - stdout 单行可执行命令（`--min-version` 固定写入首个包含空中心首发能力的正式发布版本号 `<EMPTY_CENTER_RELEASE_VERSION>`，如按三版本独立发布则为里程碑 2 的 `v0.12.0`，若合版发布则为 `v0.11.0`；Reality 继续输出 `--min-version v0.10.0`）：
    ```bash
    sudo proxyctl node add --publish --min-version <EMPTY_CENTER_RELEASE_VERSION> --type hysteria2 --server '<server>' --port '<listen_port>' --password '<password>' --obfs-password '<obfs_password>' --sni '<sni>' --name '<name>'
    ```

## 7. 组件化 `health`、`monitor` 与远程探测

### 7.1 `proxyctl health` 动态编排

由 `role.DetectHostComponents` 驱动检查项组装：

| 组件 | 启用条件 | 检查项 |
|---|---|---|
| 订阅中心 | `role != StatusNo` | `service.caddy`、`port.tcp443`、`port.tcp80`、`config.caddy`、`subscription.token`、`https.caddy`、`subscription.clash`、`subscription.sr`、`http.subscription`、`tls.certificate`、`tls.expiry`、`dns.resolve`、`disk.space`（`StatusUncertain` 时追加 `role.center` 为 `FAIL`） |
| 独立 Reality | `RealityInstance != NotInstalled` | `Installed` 时：`service.reality`、`port.reality`、`config.reality`；`Inconsistent`/`UnfinishedTxn` 时：`instance.reality`（`FAIL`） |
| 独立 Hysteria2 | `Hysteria2Instance != NotInstalled` | `Installed` 时：`service.hy2`、`port.hy2`、`config.hy2`；`Inconsistent`/`UnfinishedTxn` 时：`instance.hy2`（`FAIL`） |

- 纯节点机（`role == StatusNo`）追加 `disk.space`。

### 7.2 纯订阅中心的远程探测运行时

远程节点探测（`proxyctl health --remote` 与 `proxyctl monitor` 30 分钟远程探测）按以下优先级解析客户端二进制：
1. 本机有效 manifest 登记的私有 `sing-box`（优先 `proxyctl-reality`，其次 `proxyctl-hy2`）；
2. 系统 `PATH` 中的 `sing-box`；
3. 均不存在时：`proxyctl health --remote` 输出 `WARN`（`code: "remote_probe_runtime_missing"`）；`proxyctl monitor` 跳过远程探测并记录 `remote_probe_skipped: "no_singbox_runtime"`，不影响本机服务监控与退出码。

### 7.3 `proxyctl monitor` 动态自愈

由同一份 `HostComponents` 驱动必需检查 ID、触发器与重启后复检：

| 服务 | 触发检查项 | 自愈锁与保护 |
|---|---|---|
| `caddy` | `service.caddy`、`port.tcp443`、`port.tcp80` | 持 `L2` |
| `proxyctl-reality` | `service.reality`、`port.reality` | 持 `L2` 后非阻塞 `TryLock(L3)`；持锁后重新执行 `DetectInstanceState`，**确认仍为 `Installed`** 且无未完成事务后，按重读后的 `instance.json.listen_port` 与 `manifest.json` 私有二进制路径完成端口归属检查、重启与复检；拿不到 `L3`、存在未完成事务、状态不再是 `Installed`、或**端口归属预检失败**时直接跳过本轮重启，**不写** `RecoveryInProgress` 或冷却 |
| `proxyctl-hy2` | `service.hy2`、`port.hy2` | 同上，使用 `TryLock(L4)` |

## 8. 里程碑拆分与门禁更新清单

按三个独立可验收的里程碑依次推进，每个里程碑对应正式数字 tag（禁止非数字后缀进入 tag 或二进制 `Version`）：

1. **里程碑 1（建议 `v0.11.0`）：订阅中心同机部署 VLESS Reality + 锁/守卫/兼容门禁加固**
   - 交付：放开 `role == StatusYes` 非 80/443 安装/重装 Reality；菜单默认 8443 与历史 80/443 阻断；底层 `flock` 下沉与未知 `Level` 报错；独立 `restore` 补齐 `L1`、`install-proxy.sh` `--l1-fd` 与 `merge --l1-fd --l2-fd` 继承锁 fd 内核级校验（`fstat` + `/proc/self/fdinfo` + `FD_CLOEXEC`）；`install-proxy.sh install` 补齐 `L1 -> L2`、正式目录 `merge` 补齐 `L1 -> L2`；拆分 CRUD 与 `restore` 守卫并全路径明确保留发布事务保护；全部 6 个二进制替换入口（含 `bootstrap-node.sh --replace-proxyctl`、`install-proxy.sh install/update/rollback`、`merge-nodes.sh`）接入 Reality 兼容门禁（`rollback` 与 `update` 自动回滚均在 `restore` 失败时阻断二进制替换，使用无 `--type` 的 `node service show`）；`.github/workflows/release.yml` 增加严格数字 tag 校验。
   - 门禁变更与验收：更新 `tests/test_shared_guards.sh`（保留空目录、孤立 unit、仅发布事务/墓碑无实例的拒绝，新增 8443 已安装、干净保身份卸载放行、停机 80/443 拒绝、`StatusUncertain` 拒绝夹具）；新增真实 `flock` 并发测试覆盖独立 `restore`、`--l1-fd`、直接 `merge`、`--l1-fd/--l2-fd`、**无关进程持锁传入未加锁 fd 拒绝**、**父进程 `SIGKILL` 后子进程仍维持持锁直至退出**，以及 `rollback`/`update` 自动回滚失败阻断与实例锁交接无死锁。

2. **里程碑 2（建议 `v0.12.0`）：纯订阅中心 + 空中心闭环 + 组件化 `health`/`monitor`**
   - 交付：`install-proxy.sh` 切换为纯订阅中心与 `/.well-known/proxyctl-health` 探测（残留旧 `sing-box` unit/配置时 `install` 与 `update` 均拒绝）；`proxyctl backup` 停止归档 `/etc/sing-box/config.json`；`restore` 落盘前校验纯中心归档（拒绝含 `etc/sing-box/config.json`、缺 `mode == "center"` 或缺健康路由的归档）；`update`/`rollback` 校验候选版本支持纯中心；空中心 `add --publish` 首发闭环；`update` 门禁仅豁免 `code == "uninitialized_subscription"` WARN；`health`/`monitor` 按 `HostComponents` 动态编排（保留既有 `subscription.*` ID、`StatusUncertain` 显式报 `role.center` FAIL）、纳入 Reality 自愈与纯中心远程探测降级。
   - 门禁变更与验收：
     - 更新 `tests/test_install_update.sh`：接入生产健康门禁解析，覆盖退出码 0、纯 `uninitialized_subscription` WARN 放行、混合其他 WARN 回滚、空/非法 JSON 回滚、超时与自动回滚、**未迁移旧中心拒绝更新**、**纯中心拒绝回滚到旧版二进制**；
     - 更新 `tests/test_install_json.sh`：保留注释锚点、权限和失败清理断言，验证 `"mode": "center"` 与纯中心字段；
     - 更新 `tests/test_shared_guards.sh` / Go 恢复测试：覆盖**旧归档（含 `sing-box` 配置、缺 `mode=center` 或缺健康路由）在落盘前被 `restore` 拒绝（退出码 3）**，以及 `rollback` 实例锁交接无死锁；
     - 端到端验收“空中心安装 → `health`（仅首发前 WARN）→ `install-proxy.sh update` 成功 → 首个 `add --publish` → `health` 返回 0”。

3. **里程碑 3（建议 `v0.13.0`）：独立 Hysteria2 节点机（`--type hysteria2` + `L4`）**
   - 交付：`internal/hostlock` 扩展 `L4`；`internal/hy2node`（复用 `internal/transaction`）；自签证书 SAN、成对回滚与保身份清理；UDP 归属检查（区分启动门禁与重启前检查，支持双栈通配与多 socket）与三端点本地自检；`internal/health/remote/config.go` 自签信任修复；`node service` 与菜单支持 `--type hysteria2` 及添加远程 Hy2；`bootstrap-node.sh --upgrade` 与中心更新/回滚接入双协议 `show` 兼容检查；`health`/`monitor` 接入 Hy2 自愈。
   - 验收：纯节点机与纯订阅中心全生命周期（安装/重装/保身份卸载/`--purge`/崩溃恢复）；与旧版 `sing-box.service` 互斥；本地自检与远程探测同证书验收；双协议 `bootstrap-node.sh --upgrade` 锁交接测试；全量 `go test -race -count=1 ./...`、`go vet ./...`、`gofmt -l .` 及全部 shell 测试通过。
