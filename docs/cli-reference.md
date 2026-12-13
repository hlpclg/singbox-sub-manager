# CLI 参数参考

本页收录 `proxyctl` 严格模式命令的参数全集（规格 §4.5），包含 `node service install|reinstall|show|uninstall|recover`，以及 `node publish` 和带 `--publish` 的 `node add/edit/enable/disable/remove`。`bootstrap-node.sh` 首次安装与升级模式（`--upgrade`）的参数见下文。

旧的 `node list/add/edit/remove/enable/disable/migrate`（不带 `--publish`）解析、输出和 `--nodes PATH` 语义不变，不在本页范围内；用法见本页末尾“旧版兼容：节点管理与订阅合并”。

## 严格模式规则（适用于本页全部命令）

- 完整解析全部参数（含 `--help` 和取值校验）先于任何 root 检查、加锁或网络请求；解析失败（用法错误，包括取值不合法，如端口越界、IPv6 的 `--server`、IP 形式的 `--sni`、非法节点名）统一返回退出码 2，不检测 root 和角色、不取锁、不发起网络请求、不修改任何文件。
- 未知 flag、重复 flag、缺少值：返回 2。
- 布尔 flag 只接受 `--x` 或 `--x=true|false` 两种写法。
- 位置参数个数必须与该子命令定义的完全一致；`node service` 全部子命令、`node publish` 和 `node add --publish` 都没有位置参数，`node edit/enable/disable/remove --publish` 恰好一个（节点名）。
- 以 `-` 开头的值（例如节点名）一律拒绝。
- `--help`/`-h` 作为唯一参数时输出该子命令用法并返回 0；与其他参数同时出现时按未知 flag 处理，返回 2。
- flag 可以出现在其他参数之前或之后。

## `proxyctl node service`

顶层用法：`proxyctl node service <install|reinstall|show|uninstall|recover> [args]`；`proxyctl node service --help` 或 `-h` 列出全部子命令，返回 0。

所有 `node service` 子命令均支持可选 `--type vless-reality|hysteria2`（缺省 `vless-reality`，未知值返回 2）。`--type hysteria2` 管理独立 Hysteria2 节点服务（`proxyctl-hy2.service`、UDP 监听、自签 TLS 证书、互斥锁 `L4`：`/run/lock/proxyctl-hysteria2.lock`；变更操作取 `L1 -> L4`，只读 `show` 取 `L4`）。

### `install`

```
proxyctl node service install [--type vless-reality|hysteria2] --name NAME --server ADDR [--port PORT] [--sni SNI]
```

| 参数 | 类型 | 必填 | 默认值 | 说明 |
|---|---|---|---|---|
| `--type` | 字符串 | 否 | `vless-reality` | 节点协议类型：`vless-reality` 或 `hysteria2` |
| `--name` | 字符串 | 是 | — | 节点名，规则同 `nodes.Validate`；不能以 `-` 开头 |
| `--server` | 字符串 | 是 | — | IPv4 字面量或主机名（≤253 字符，每段 1–63 个 `[A-Za-z0-9-]`，不以 `-` 开头/结尾，至少一个 `.`）；不接受 IPv6 字面量 |
| `--port` | 整数 | 否 | `443` | 1–65535（VLESS Reality 为 TCP；Hysteria2 为 UDP，与订阅中心 TCP 80/443 不冲突） |
| `--sni` | 字符串 | 否 | `www.microsoft.com`（`vless-reality`）/ `www.bing.com`（`hysteria2`） | 规则同 `--server` 的主机名规则，但不能是 IP 字面量 |

无位置参数。执行顺序：解析并校验取值 → root → 角色 → 快速预检（Reality 含 dest 探测，Hysteria2 含 UDP 端口检查且遇到残留 `/etc/sing-box/config.json` 或 `sing-box.service` 会拒绝安装并返回 1）→ 取 `L1, L3`（Reality）或 `L1, L4`（Hysteria2）→ 角色与状态复查 → 事务。退出码见下表。

### `reinstall`

```
proxyctl node service reinstall [--type vless-reality|hysteria2] [--singbox-version V --singbox-sha256 H]
```

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `--type` | 字符串 | 否 | `vless-reality`（默认）或 `hysteria2` |
| `--singbox-version` | 字符串 | 与 `--singbox-sha256` 成对 | 显式指定 sing-box 版本；省略时使用本次 `proxyctl` 编译期固定的版本 |
| `--singbox-sha256` | 字符串 | 与 `--singbox-version` 成对 | 对应架构 tarball 的 SHA256；只给出其中一个返回 2 |

不接受 `--name`、`--server`、`--port`、`--sni`（严格模式下这些是未知 flag，返回 2）。无位置参数。

### `show`

```
proxyctl node service show [--type vless-reality|hysteria2]
```

只读，无位置参数。

### `uninstall`

```
proxyctl node service uninstall [--type vless-reality|hysteria2] [--purge [--export-backup PATH]]
```

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `--type` | 字符串 | 否 | `vless-reality`（默认）或 `hysteria2` |
| `--purge` | 布尔（`--purge` 或 `--purge=true|false`） | 否 | 彻底清除：删除身份、manifest 和状态目录；不带时保留身份（“已卸载但保留身份”） |
| `--export-backup` | 字符串（路径） | 否 | 只能与 `--purge` 一起使用（否则返回 2）；空值返回 2；相对路径按当前工作目录解析；PATH 已存在返回 1，不覆盖 |

无位置参数；`--abandon` 不属于本命令，出现返回 2。执行顺序：解析 → root → 快速预检 → 取 `L1, L3`（Reality）或 `L1, L4`（Hysteria2）→ 复查实例状态 → （`--export-backup`）导出 → 事务。**不检测订阅中心角色。** stdout：不带 `--purge` 输出 disable（备选注释的 remove）；带 `--purge` 输出 remove（备选注释的 disable）。归档内容、限制和不受支持的解压恢复见 [docs/reality-node.md](reality-node.md)，归档含私钥见 [SECURITY.md](../SECURITY.md)。

### `recover`

```
proxyctl node service recover [--type vless-reality|hysteria2] [--abandon]
```

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `--abandon` | 布尔（`--abandon` 或 `--abandon=true|false`） | 否 | 人工放弃出口：仅当全部受管路径都已处于事务前状态时可用，不重启、不跑门禁，stderr 警告服务可能没有运行；条件不满足返回 1 |

无位置参数。只在“未完成事务”状态可用，否则返回 1。`--abandon` 只允许出现在 `node service recover` 和 `node publish --recover`；在 `install`、`reinstall`、`show`、`uninstall` 上出现一律返回 2（不取锁、不做任何 IO）。成功（回滚、向前清理、丢弃空事务区或墓碑）都返回 0，stdout 无输出；检测到篡改、未知 journal schema、门禁失败或超时返回 5 并输出事务区路径。

## `node publish` 与带 `--publish` 的 CRUD

订阅中心把节点变更发布成可恢复的事务：`nodes.conf`、`clash.yaml`、`sr.txt` 三个文件在同一个持久化事务里逐个替换，通过本机 Caddy 验证后提交，任何一步失败都回滚到事务前状态（规格 §10）。标准发布入口是 `proxyctl node publish`；`proxyctl merge` 与 `proxyctl subscription build` 保留为兼容接口。

```
proxyctl node publish [--min-version vX.Y.Z]
proxyctl node publish --recover [--abandon] [--min-version vX.Y.Z]
proxyctl node add --publish [--min-version vX.Y.Z] --name NAME --server ADDR --port PORT --sni SNI
                  [--type hysteria2|vless-reality] [--password P --obfs-password O | --uuid U --public-key K [--short-id S]]
                  [--enabled[=true|false]]
proxyctl node edit    --publish [--min-version vX.Y.Z] NAME [--name NEW] [--server ADDR] [--port PORT] [--sni SNI]
                  [--password P] [--obfs-password O] [--uuid U] [--public-key K] [--short-id S] [--enabled[=true|false]]
proxyctl node enable|disable|remove --publish [--min-version vX.Y.Z] NAME
```

模式判定（规格 §4.5）：对 `node add/edit/enable/disable/remove`，按该子命令的已知 flag 表逐个 token 扫描，需要取值且没写成 `=` 形式的 flag 会跳过下一个 token；在 flag 位置上遇到 `--publish` 或 `-publish` 才是严格模式。因此 `--name --publish` 里的 `--publish` 是 `--name` 的值，命令仍按原来的兼容模式执行（节点名就叫 `--publish`）。`node publish` 始终是严格模式。

| 参数 | 适用命令 | 说明 |
|---|---|---|
| `--publish` | `node add/edit/enable/disable/remove` | 只接受 `--publish`（不接受 `--publish=...`）；`-publish`（单横线）会触发严格模式，但因拼写不合法最终返回 2，不会回退到兼容模式。`node publish` 本身没有这个 flag |
| `--min-version vX.Y.Z` | 以上全部 | 要求本机 `proxyctl` 版本不低于该值。版本格式 `vMAJOR.MINOR.PATCH`，按数值逐段比较（`v0.10.10` 高于 `v0.10.9`）；本机版本不是这种格式（例如开发构建 `dev`）一律视为无法证明兼容，返回 1；取值本身格式不合法返回 2。只在严格模式下有效；不带它时不做版本检查 |
| `--recover` | `node publish` | 处理遗留的发布事务（回滚，或对已提交的事务只做向前清理；墓碑整体删除；只含 `journal.json.tmp` 或为空的事务区被丢弃）。没有遗留事务时直接返回 0 |
| `--abandon` | `node publish --recover` | 人工放弃出口：仅当三个受管文件和 staging 都已处于事务前状态、且没有未登记临时名时才删除事务区；已提交的事务、条件不满足、没有事务可放弃，均返回 1 且不做任何修改。单独使用（不带 `--recover`）返回 2 |
| `--nodes` | — | 与 `--publish` 同时出现返回 2：发布始终作用于标准布局的默认 `/etc/singbox-sub-manager/nodes.conf` |
| 节点字段 flag | `add`、`edit` | 含义与不带 `--publish` 的同名命令相同。严格模式不交互补问：缺少必填字段（`add` 的 `--name --server --port --sni`，以及 hysteria2 的 `--password --obfs-password` 或 vless-reality 的 `--uuid --public-key`）返回 2，即使 stdin 是 TTY；`--short-id ''` 合法。`add` 的 hysteria2 与 vless-reality 专属 flag 互斥（返回 2）；`edit` 对节点类型不适用的字段 flag 在读取节点后以 1 拒绝 |

**不带 `--publish` 的 CRUD 保持原样**：解析、输出、`--nodes PATH` 语义、`.bak`、退出码都不变，不检测角色、不输出角色行。发布路径和它的区别：作用于固定的默认 `nodes.conf`；不产生 `.bak`（回滚依据是事务快照）；先在内存里算出结果，再渲染、校验、替换、验证。

### 执行顺序

1. 完整解析 argv（取值格式、`--min-version`、`add` 的节点字段校验）。用法错误返回 2，节点字段本身不合法（例如 UUID 格式错误）返回 1；两者都发生在 root 检查、加锁和任何网络请求之前。
2. root、订阅中心角色为“是”（角色行写到 stderr，stdout 保持命令自己的输出）。
3. 快速预检（不修改任何东西）：`--min-version`；`install.json` 的 `domain`、`subscription_root`、`token_file`（不读取任何其他来源，也不创建它们）；默认 `nodes.conf` 是分节格式（旧竖线格式提示先执行 `proxyctl node migrate`）；发布目录 `<subscription_root>/<token>` 存在且是目录（缺失时拒绝并提示重新运行安装器，发布不创建它）；`dirname(subscription_root)` 属于 root 且 group/other 不可写；叶子和整条目录链上没有符号链接；没有遗留的发布事务区或墓碑（有则提示 `publish --recover`）。
4. 取 L1，再取 L2（各最长等待 30 秒，等待期间收到信号立即返回 1），然后重新检查第 2、3 步。
5. 在内存里计算新的节点列表（见下表），渲染 `clash.yaml` 与 `sr.txt`。
6. 开始事务（`/var/lib/singbox-sub-manager/publish/`），登记全部步骤；在 `dirname(subscription_root)` 下创建 staging 目录 `.proxyctl-publish-<txn_id>`（root:root、0700，不在 Caddy 的服务根目录之下），把渲染结果写入 staging，运行与 `proxyctl validate` 相同的校验（同一份实现）。校验失败：删除 staging 和事务区，返回 1。
7. 把存在的文件快照进事务区，然后依次对 `nodes.conf`（0600，root:root；节点列表未变化时跳过）、`clash.yaml`、`sr.txt`（0644，属主沿用前状态，前状态不存在时用 `caddy:caddy`）执行 `write_file`：临时文件创建在目标文件自己的目录里，写入、`fchmod`、`fchown`、fsync 后 `rename` 并 fsync 目录；不从 staging 跨文件系统 rename。
8. 验证：回读发布目录，两个订阅文件的 SHA256 必须与 staging 相同；再通过 HTTPS 分别获取 `/<token>/clash.yaml` 和 `/<token>/sr.txt`（TLS 的 SNI 和 Host 都是 `install.json` 的域名，实际连接 `127.0.0.1:443`），都必须返回 200 且正文 SHA256 与 staging 相同；每个文件超时 10 秒。
9. 提交，删除 staging，删除事务区（快照含节点凭据）。提交之后只有清理，不再回滚。

### 幂等与拒绝规则

| 命令 | 情形 | 结果 |
|---|---|---|
| `add` | 同名节点字段完全相同且已启用 | 不修改 `nodes.conf`，直接重新发布，返回 0（重复注册安全） |
| `add` | 同名、字段相同但已禁用 | 返回 1，提示用 `enable` |
| `add` | 同名但字段不同 | 返回 1，提示用 `edit` |
| `enable` / `disable` | 节点已处于目标状态 | 不修改 `nodes.conf`，直接发布，返回 0 |
| `remove` | 节点不存在 | 不修改 `nodes.conf`，直接发布，返回 0 |
| `edit` / `enable` / `disable` | 节点不存在 | 返回 1 |
| 任意 | 结果中没有任何启用节点（例如 `disable`/`remove` 最后一个启用节点） | 返回 1，提示先添加或启用另一个节点；不发布空订阅 |

以上拒绝都发生在事务开始之前，不做任何修改。

### 发布命令的退出码

取值与下表相同（规格 §13.1），在发布命令上的具体含义：**0** 发布成功（包括幂等空操作，以及 `--recover` 的任何成功结果）；**1** 第一个受管路径被修改之前失败——用法之外的预检、角色、版本、锁超时（含等待锁期间收到信号）、渲染校验失败、遗留事务等；**2** 用法错误；**4** 修改已开始后失败（含 Caddy/HTTPS 验证失败、验证超时、收到信号），已自动回滚到事务前状态，且本地三个文件的内容、权限属主和“原本不存在”都已核对恢复，事务区已删除；**5** 需人工介入：检测到外部篡改、回滚失败，或提交后清理未完成，保留事务区并在 stderr 输出路径。回滚成功只按**本地状态**判定；回滚后再做一次 HTTPS 复验，期望值为事务前的哈希（原本不存在的文件跳过），复验失败**只**在 stderr 告警，不改变退出码，也不保留事务区。

### 退出码

| 退出码 | 含义 |
|---|---|
| 0 | 成功（可能伴随告警，写到 stderr）；`recover` 的任何成功结果都是 0 |
| 1 | 用法之外的失败，且发生在第一个受管资产被修改之前：root 或角色不符、快速预检失败（含 dest 探测）、锁超时或等待锁期间收到信号、取锁后复查失败、下载或 `check` 失败、`--export-backup` 失败、`recover --abandon` 条件不满足 |
| 2 | 用法错误：严格解析失败、必填参数缺失、`--singbox-version`/`--singbox-sha256` 未成对出现、`--export-backup` 缺少 `--purge`、`--abandon` 出现在 `recover` 之外等 |
| 4 | 已自动回滚到事务前状态 |
| 5 | 需人工介入：事务已经开始而无法确认已恢复（外部篡改、回滚失败或超时、恢复后复查失败、提交后清理未完成），保留事务区并在 stderr 输出其路径 |

## `proxyctl node`（无参数）：交互菜单

`proxyctl node` 不带任何参数时：

| 条件 | 行为 |
|---|---|
| stdin 与 stdout 都是终端，且是 root | 打开菜单（见下） |
| stdin 与 stdout 都是终端，但不是 root | stderr 提示用 `sudo proxyctl node` 重新运行，返回 1；不读取角色和实例状态，不读取输入 |
| 任一端不是终端 | 输出 `usage: proxyctl node ...` 到 stderr，返回 2（与 v0.9 相同） |

菜单展示 7 个操作和“退出”（角色行同时显示 `主机角色：订阅中心=<...>；Reality=<...>；Hysteria2=<...>`），每个操作最终都调用与命令行**同一个**入口（`proxyctl node <子命令> ...`），不存在独立的写入路径：

| 项 | 等价命令 | 说明 |
|---|---|---|
| 1 安装 | `sudo proxyctl node service install [--type hysteria2] --name 'N' --server 'S' --port 'P' --sni 'D'` | 先选择协议（VLESS Reality / Hysteria2）；公网 IPv4 探测结果只作 `--server` 的默认值，参数校验不合法在确认之前直接返回 2 |
| 2 显示 | `... node service show [--type hysteria2]` | 先选择协议；任何状态下都可选，由命令自己报告状态 |
| 3 重装 | `... node service reinstall [--type hysteria2]` | 先选择协议；状态为已安装或已卸载但保留身份（Reality 在订阅中心上禁止重装 80/443 端口实例） |
| 4 卸载 | `... node service uninstall [--type hysteria2] [--purge [--export-backup 'PATH']]` | 先选择协议；已安装可选“保留身份”或“彻底清除”；已卸载但保留身份只能彻底清除；彻底清除时再询问是否导出备份 |
| 5 添加 | `... node add --publish --type vless-reality|hysteria2 ... --name 'N'` | 先选择协议（VLESS Reality 或 Hysteria2）；Reality 的 `--short-id` 留空时打印为 `''`，Hysteria2 收集 `--password`、`--obfs-password`、`--sni` |
| 6 管理 | `... node edit --publish [--name ..] [--server ..] [--port ..] [--sni ..] [--uuid ..] [--public-key ..] [--short-id ..] 'NAME'`；`... node enable/disable/remove --publish 'NAME'` | 先列出默认 `nodes.conf` 的节点；edit 只发送你修改过的字段（回车保持不变；short id 输入 `-` 清空）；没有任何修改则取消 |
| 7 发布 | `... node publish` | |

约定：

- 流程是“收集全部输入 → 打印等价命令（flag 在节点名之前，参数值单引号，空值 `''`）→ 询问确认 → 调用命令”。**确认之前不取锁、不写入**；所有确认默认“否”（`[y/N]`），只有只读的“显示”（`node service show`）默认“是”（`[Y/n]`），直接回车即执行。回答 `n`（或任何不是 `y`/`yes` 的内容）、在默认“否”的确认处直接回车、输入结束（EOF），或在选择类提示处输入 `0`/`q`，都在没有任何副作用的情况下取消，返回 0。确认之后的取消（锁等待、事务中收到 SIGINT/SIGTERM）完全由被调用的命令按 §13.3 处理，菜单没有自己的信号处理。
- 菜单返回被调用命令的退出码（0/1/2/4/5 的含义见各命令）；报错原样输出，菜单不改写。菜单自己发现的输入问题在确认之前报告：install 的参数不合法、端口不是整数、节点名以 `-` 开头返回 2；添加/编辑的节点字段语义不合法返回 1（与 `--publish` 命令自己的预检一致）。
- 不可用项和原因：添加/管理/发布要求订阅中心为“是”；安装/重装在独立节点机（“否”）和订阅中心（“是”）上均可用（订阅中心上 Reality 菜单默认 `8443` 且禁止 80/443 安装及历史 80/443 实例重装，独立 Hysteria2 与订阅中心 TCP 80/443 无冲突）；角色“不确定”时这些项均不可用并列出原因；存在未完成的发布事务时添加/管理/发布不可用。
- 添加/管理/发布前，如果默认 `nodes.conf` 仍是旧格式：显示备份位置 `nodes.conf.bak`，请求确认后执行 `proxyctl node migrate`（沿用迁移的备份语义和默认 `nodes.conf` 的锁）。拒绝、EOF 或迁移失败：原文件保持不变，不继续注册或发布，返回 1（迁移失败时返回迁移命令自己的退出码）。非交互命令（`node publish`、`--publish` 的 CRUD）遇到旧格式仍然只拒绝（返回 1），不会自动迁移。

详细的命令行为、粘贴输出格式和已知限制见 [docs/reality-node.md](reality-node.md)。

## `bootstrap-node.sh`（首次安装模式）

```text
sudo bash bootstrap-node.sh
sudo bash bootstrap-node.sh [--replace-proxyctl] [--type vless-reality|hysteria2] --name NAME --server ADDR [--port PORT] [--sni SNI]
```

脚本自己只认识 `--replace-proxyctl`；其余参数不解释，原样传给 `proxyctl node service install`（解析、取值校验和退出码以该命令为准，见上文 `install`）。

| 形式 | 行为 |
|---|---|
| 无参数，stdin 与 stdout 都是终端 | `proxyctl` 确认后 `exec proxyctl node`（交互菜单） |
| 无参数，任一端不是终端 | `proxyctl` 确认后输出用法，返回 2 |
| 带参数 | 去掉 `--replace-proxyctl`，其余参数逐字节不变地 `exec proxyctl node service install ...` |

- `--replace-proxyctl`：本机 `/usr/local/bin/proxyctl` 的 `.sha256` 缺失或与二进制不符时，授权重新安装固定版本的 `proxyctl`。它不会替换或降级校验通过的 `proxyctl`，也不会传给 `proxyctl`。可以和其他参数同时出现，位置不限。
- 已安装同一协议后不能重复执行 `install`（返回 1，更新请用 `reinstall` 或先 `uninstall --purge`）；若通过无参菜单已完成某协议安装，无需再对同一协议执行 `install`（同机可继续安装另一协议）。
- 固定版本（`v0.12.0`）是脚本内置的，不接受环境变量或参数覆盖。下载每个文件限时 120 秒，锁等待最长 30 秒。
- 退出码：`1` 修改之前失败（非 root、OS 或架构不支持、订阅中心角色不是“否”、取锁超时、下载或校验失败、本机 `proxyctl` 决策表要求停止）；`2` 用法错误；带参数或进入菜单时，其余退出码就是被 exec 的 `proxyctl` 命令的退出码。
- 决策表、角色预检和锁顺序见 [reality-node.md](reality-node.md) 的“首次安装”一节。

## `bootstrap-node.sh --upgrade`（升级模式）

```text
sudo bash bootstrap-node.sh --upgrade
```

`--upgrade` 必须是唯一参数；与任何其他参数（包括 `--replace-proxyctl`）同时出现返回 2，早于 root 检查、加锁和网络。升级模式不 exec `proxyctl`。

| 本机 proxyctl | 处理 |
|---|---|
| 不存在 | 返回 1，提示不带 `--upgrade` 运行 |
| `.sha256` 缺失或不符 | 不执行，返回 1，提示 `--replace-proxyctl` |
| 版本不可解析（含 `dev`） | 返回 1 |
| 版本等于固定版本 | 返回 0，不下载、不修改 |
| 版本高于固定版本 | 返回 1，不降级 |
| 版本低于固定版本 | 升级（候选验证 → 只读兼容检查 → 保存旧副本 → 替换 → 验证） |

- 退出码：`0` 成功或已是该版本；`1` 替换之前失败（已安装文件不变）；`2` 用法错误；`4` 替换或验证失败、已从旧副本恢复；`5` 恢复也失败，需人工介入（输出旧副本路径 `/var/lib/proxyctl-bootstrap/previous/`）。
- 取消：替换开始之前收到 SIGINT/SIGTERM 返回 1；替换开始之后、验证完成之前收到按失败处理（4 或 5）；验证完成之后收到仍返回 0。
- 锁：L1（30 秒）后 L3（10 秒）、L4（10 秒）；兼容检查期间父进程只保留 L1。
- 完整流程、旧副本、人工回滚步骤和 SIGKILL 后的修复见 [reality-node.md](reality-node.md) 的“升级”一节。

## 旧版兼容：节点管理与订阅合并

以下内容原在 README，随首页精简迁入。

### FlClash 使用方法

1. 打开 FlClash
2. 进入订阅管理
3. 添加脚本输出的 `clash.yaml` 地址
4. 更新订阅
5. 开启 TUN
6. 模式选择 `Rule`
7. 在 `节点选择` 中选择 `自动选择`（测速）、`故障转移`（节点故障时自动切换）或指定节点

配置默认包含：

- TUN mixed stack
- Fake-IP DNS
- 自动路由
- DNS 劫持
- 国内直连
- 国外代理
- Google Play 下载修正规则
- 3 个基础策略组：`节点选择`（手动选择）、`自动选择`（url-test 测速）、`故障转移`（fallback 故障转移）
- 11 个服务策略组，可在客户端单独为每个服务切换出口：
  - 默认出口为 `节点选择`：`AI服务`（OpenAI、Claude）、`GitHub`、`流媒体`（YouTube、Netflix、Spotify）、`Disney`、`TikTok`、`Telegram`、`Google`
  - 默认出口为 `DIRECT`：`Bilibili`、`Apple`、`Microsoft`、`游戏`

### Shadowrocket 使用方法

1. 打开 Shadowrocket
2. 添加订阅
3. 粘贴脚本输出的 `sr.txt` 地址
4. 更新订阅
5. 选择节点并连接

`sr.txt` 每行包含一个已启用节点的订阅 URI（同时支持 `vless://` 与 `hysteria2://`）。

### 合并多个节点

订阅中心的节点列表保存在：

```text
/etc/singbox-sub-manager/nodes.conf
```

在每台节点上安装完成后，收集该节点的公网 IP、Hysteria2 password、Salamander obfs password 和 SNI；然后在订阅中心编辑此文件：

```bash
nano /etc/singbox-sub-manager/nodes.conf
```

格式：

```text
# 注释行会被忽略
JP-HY2|1.1.1.1|443|PASSWORD|OBFS_PASSWORD|www.bing.com
SG-HY2|2.2.2.2|443|PASSWORD|OBFS_PASSWORD|www.bing.com
US-HY2|3.3.3.3|443|PASSWORD|OBFS_PASSWORD|www.bing.com
```

字段说明：

```text
节点名 | 服务器IP或域名 | 端口 | Hysteria2密码 | 混淆密码 | SNI
```

节点名不得与内置策略组名或 `DIRECT`、`REJECT` 相同——即 `节点选择`、`自动选择`、`故障转移`、`AI服务`、`GitHub`、`流媒体`、`Disney`、`TikTok`、`Telegram`、`Google`、`Bilibili`、`Apple`、`Microsoft`、`游戏`、`DIRECT`、`REJECT`，共 16 个保留名。已启用节点使用其中任一名称时，`merge` 与 `validate` 会失败并在输出中指出冲突的节点名；禁用节点不受影响。

重新运行安装脚本会读取 `nodes.conf` 并生成订阅，同时保留当前节点的 token 和密钥：

```bash
sudo ./install-proxy.sh sub.example.com admin@example.com
```

也可以单独运行 `merge-nodes.sh`（先下载并校验指定脚本，失败停止），避免重装服务：

```bash
BASE="https://github.com/hlpclg/singbox-sub-manager/releases/download/v0.12.0"
curl -fsSLO "${BASE}/merge-nodes.sh" \
  && curl -fsSLO "${BASE}/checksums.txt" \
  && grep -E '^[0-9a-fA-F]{64} [ *]merge-nodes\.sh$' checksums.txt | sha256sum -c - \
  && chmod +x merge-nodes.sh \
  && sudo ./merge-nodes.sh
```

`merge-nodes.sh` 会下载并校验 GitHub Release 中的 `proxyctl`。这要求项目已发布对应的 `v0.12.0`（或由 `PROXYCTL_VERSION` 指定的）Release。

`proxyctl` 校验与执行逻辑：
- 只复用固定路径 `/usr/local/bin/proxyctl`，且要求版本匹配、当前 SHA256 与同路径 `.sha256` 记录一致；
- 固定路径文件缺失或任一校验不匹配时，从 GitHub Release 下载对应架构二进制并校验 SHA256 及 `version` 输出；
- PATH 中其他同名 `proxyctl` 不会被复用或执行；
- `install-proxy.sh` 若无法安装带 `monitor` 支持且通过校验的 `proxyctl` 会直接失败退出，不会启用监控 timer，也不会继续执行后续订阅渲染；
- `merge-nodes.sh` 无内置渲染器回退，若无法获取校验通过的 `proxyctl` 会明确报错退出。

自 v0.10.0 起，`merge-nodes.sh` 整个运行期间会依次获取安装锁和恢复锁（各最长等待 30 秒），从而与 `install-proxy.sh`、`backup`、`restore`、`monitor` 串行；取到两把锁后如果发现遗留的订阅发布事务，会拒绝执行并提示先运行 `proxyctl node publish --recover`。

两个命令都会覆盖生成：

```text
/var/www/proxy-sub/<token>/clash.yaml
/var/www/proxy-sub/<token>/sr.txt
```

不需要重启 Caddy，客户端更新订阅即可。

### 节点管理（proxyctl node）

v0.3 起可用 `proxyctl` 管理 `/etc/singbox-sub-manager/nodes.conf`，无需手改文件。

```bash
# 列出所有节点（含启用状态）
proxyctl node list

# 新增节点（缺省字段在交互终端下会追问；密码不回显）
proxyctl node add --name JP-HY2 --server 1.2.3.4 --port 443 \
  --password 'xxx' --obfs-password 'yyy' --sni www.bing.com

# 新增 VLESS Reality 节点
proxyctl node add --name JP-Reality --type vless-reality --server 1.2.3.4 --port 443 \
  --uuid '<uuid>' --public-key '<reality-public-key>' --short-id '' --sni www.microsoft.com

# 修改字段（只改传入项；--name 可改名）
proxyctl node edit JP-HY2 --port 8443

# 启用 / 禁用（禁用的节点保留在文件中，但不进订阅）
proxyctl node enable JP-HY2
proxyctl node disable JP-HY2

# 删除
proxyctl node remove JP-HY2

# 生成订阅（仅包含启用节点）
proxyctl subscription build --nodes /etc/singbox-sub-manager/nodes.conf --output DIR
```

节点文件权限为 `0600`，每次修改前自动备份为 `nodes.conf.bak`。

自 v0.10.0 起，写入**默认** `nodes.conf`（即不带 `--nodes` 或 `--nodes` 指向同一文件）的 `add/edit/enable/disable/remove/migrate` 会先获取主机级锁 `L1`，避免与 `install-proxy.sh`、`bootstrap-node.sh --upgrade`、订阅发布等操作交叉写入；取锁后若存在遗留的订阅发布事务，或本机为纯节点机（订阅中心角色为“否”）且存在 Reality/Hysteria2 实例痕迹，命令会拒绝执行并返回失败，不做任何修改（订阅中心主机允许与合法的 Reality/Hysteria2 实例同机共存）。用 `--nodes PATH` 指向其他文件的调用不受影响，行为与之前完全一致。

#### 从旧格式迁移

v0.2 的竖线格式（`名称|服务器|端口|密码|obfs|sni`）仍可被 `subscription build` 读取，但节点管理命令要求先迁移一次：

```bash
proxyctl node migrate
```

迁移会把文件重写为分节格式并把原文件备份到 `nodes.conf.bak`。也可以在上面的交互菜单里按提示完成：菜单会先显示备份位置，确认后才迁移。

#### 添加 VLESS Reality 节点

VLESS Reality 只支持分节格式；仍在用竖线格式的机器必须先执行一次：

```bash
proxyctl node migrate
```

再用 `proxyctl node add --type vless-reality ...` 添加节点。VLESS Reality 节点的 `flow`（`xtls-rprx-vision`）、`fingerprint`（`chrome`）和传输方式（裸 TCP）是固定值，不支持自定义。

**版本兼容警告**：一旦 `nodes.conf` 写入 `TYPE=` 字段（执行过 `node migrate`、`node add` 或任何其他节点管理命令之后），就不能再被更早版本的 `proxyctl` 或 `merge-nodes.sh` 解析——它们会报 `unknown key "TYPE"` 并失败。升级到 v0.9.0 及以上版本后，必须同时使用与 `proxyctl` 同一 Release tag 下的 `install-proxy.sh`/`merge-nodes.sh`，不要混用旧脚本。

---

## 健康检查（`proxyctl health`）

`proxyctl health [--json] [--verbose] [--domain DOMAIN] [--remote [--nodes PATH]]` 按本机已检测到的主机组件（订阅中心角色、独立 Reality 实例与独立 Hysteria2 实例状态）动态编排检查项：

- **订阅中心组件（`role != StatusNo`）**：
  - 保留既有检查项 ID：`service.caddy`、`port.tcp443`、`port.tcp80`、`config.caddy`、`subscription.token`、`subscription.clash`、`subscription.sr`、`http.subscription`、`tls.certificate`、`tls.expiry`、`dns.resolve`、`disk.space`；
  - 新增 `https.caddy`：通过 `127.0.0.1:443`（SNI/Host 为订阅域名）探测 `/.well-known/proxyctl-health`，要求 HTTP 200 且正文为 `ok`；
  - 当订阅中心角色为 `StatusUncertain` 时，显式输出 `role.center` 为 `FAIL` 并列出缺失/损坏项；
  - **空中心首发前 `WARN`**：仅当角色为 `StatusYes` 且默认 `nodes.conf` 成功解析且启用节点数为 `0` 时，缺失的 `subscription.clash`、`subscription.sr` 和 404 的 `http.subscription` 返回 `warn` 并携带 JSON 字段 `"code": "uninitialized_subscription"`；若 `nodes.conf` 缺失、损坏或角色为 `StatusUncertain`，一律报 `fail`。
- **独立 Reality 实例（`status != NotInstalled`）**：
  - `Installed`：追加 `service.reality`、`port.reality`、`config.reality`；
  - `Inconsistent` / `UnfinishedTxn`：追加 `instance.reality`（`fail`）。
- **独立 Hysteria2 实例（`status != NotInstalled`）**：
  - `Installed`：追加 `service.hy2`、`port.hy2`、`config.hy2`；
  - `Inconsistent` / `UnfinishedTxn`：追加 `instance.hy2`（`fail`）。
- **纯节点机（`role == StatusNo`）**：跳过订阅中心检查并保留 `disk.space`。
- **远程节点探测（`--remote`）**：
  - 优先使用本机有效 `proxyctl-reality` manifest 登记的私有 `sing-box`，其次使用有效 `proxyctl-hy2` manifest 登记的私有 `sing-box`，最后使用 `PATH` 中的 `sing-box`；
  - 若均不存在，输出 `remote.runtime` 为 `warn` 并携带 `"code": "remote_probe_runtime_missing"`（退出码 `2`），不触发 crash 或 `fail`。
- **只读声明与配置推断**：默认本地检查仅读取系统状态并发起本机连接，绝不修改系统状态或写盘（启用 `--remote` 时会写入临时 `/tmp/singbox-*.json` 配置、启动 `sing-box` 并经远端节点发起探测）。域名/路径推断优先级：`--domain` > `/etc/singbox-sub-manager/install.json` > `/etc/caddy/Caddyfile`。
- **退出码**：`0` HEALTHY（全部 PASS）、`1` UNHEALTHY（至少一个 FAIL）、`2` DEGRADED（至少一个 WARN，无 FAIL）、`3` 参数错误或内部运行异常。

---

## 监控与自动恢复（`proxyctl monitor`）

`proxyctl monitor [pause|resume|status]` 按本机组件视图动态编排受管服务与必需检查项（订阅中心由 `install-proxy.sh` 安装 `proxyctl-monitor.timer` 每 5 分钟运行一次，独立节点机的 `bootstrap-node.sh` 不安装该 timer；触发项连续失败达到阈值才触发重启，每次自愈后进入 30 分钟冷却）：

- **订阅中心（`role != StatusNo`）**：监控 `caddy`（触发项 `service.caddy`、`port.tcp443`、`port.tcp80`），持 `L2` 锁执行配置校验、端口归属检查与重启复检。
- **独立 Reality 实例（`status == Installed`）**：监控 `proxyctl-reality`（触发项 `service.reality`、`port.reality`）。自愈时在持有 `L2` 的基础上非阻塞 `TryLock(L3)`，持锁后重检实例仍为 `Installed` 且无未完成事务，并重读 `instance.json.listen_port` 与 `manifest.json` 私有二进制路径；TCP 端口归属仅在服务停机且端口空闲、或服务活跃且该端口全部监听 socket 均归属其 `MainPID` 时放行。拿不到 `L3`、状态变更或端口归属预检失败时跳过本轮重启，不写 `recovery_in_progress`、不进入冷却，也不递增 `FailureCount`。
- **独立 Hysteria2 实例（`status == Installed`）**：监控 `proxyctl-hy2`（触发项 `service.hy2`、`port.hy2`）。自愈时在持有 `L2` 的基础上非阻塞 `TryLock(L4)`，持锁后重检实例仍为 `Installed` 且无未完成事务，并重读 `instance.json.listen_port` 与 `manifest.json` 私有二进制路径；UDP 端口归属仅在服务停机且端口空闲、或服务活跃且该端口全部监听 socket 均归属其 `MainPID` 时放行。拿不到 `L4`、状态变更或端口归属预检失败时跳过本轮重启，不写 `recovery_in_progress`、不进入冷却，也不递增 `FailureCount`。
- **30 分钟远程探测降级**：`monitor` 不接受 `--remote` / `--nodes` 参数，自动按 30 分钟节流读取默认 `nodes.conf` 执行远程探测；与 `proxyctl health --remote` 复用同一 `sing-box` 运行时解析顺序（`proxyctl-reality` → `proxyctl-hy2` → `PATH`）；纯订阅中心无可用 `sing-box` 时跳过远程探测并在 JSON 报告中记录 `"remote_probe_skipped": "no_singbox_runtime"`，不影响本机服务监控与退出码。
- **状态与锁**：状态文件 `/var/lib/singbox-sub-manager/monitor-state.json`，暂停标记 `/var/lib/singbox-sub-manager/monitor-paused`。退出码：`0` 最终健康、`1` 恢复失败、`2` 降级但未发生失败恢复、`3` 无法可靠决策（包括与 `backup`/`restore`/`publish` 冲突拿不到恢复锁时跳过本轮，下一周期自动恢复）。

---

## 备份与恢复（`proxyctl backup` / `proxyctl restore`）

`proxyctl backup` 持 `L2` 锁（最长等待 30 秒），将纯订阅中心持久化状态打包为可校验的 `.tar.gz` 归档（`/etc/singbox-sub-manager/`、`/etc/caddy/Caddyfile`、订阅 token、monitor 状态与暂停标记；不包含 `clash.yaml`/`sr.txt` 渲染产物、独立 Reality/Hysteria2 实例私钥，也不归档旧版 `/etc/sing-box/config.json`）。归档权限 `0600`，目录权限 `0700`；归档包含订阅 token 与节点凭证，复制到外部存储时请按同等安全级别保管。

```bash
sudo proxyctl backup                             # 默认写入 /var/lib/singbox-sub-manager/backups/，保留最近 10 份
sudo proxyctl backup --keep 3                    # 保留 3 份（--keep 0 不清理）
sudo proxyctl backup --out /root/before.tar.gz   # 输出到指定路径
sudo proxyctl backup list                        # 列出可用归档

ARCHIVE="/var/lib/singbox-sub-manager/backups/backup-YYYYMMDDTHHMMSSZ.tar.gz"
sudo proxyctl restore "$ARCHIVE" --dry-run        # 只读预览，不加锁、不写盘、不重启
sudo proxyctl restore "$ARCHIVE"                  # 事务恢复 → 重启受影响服务 → 健康复检
sudo proxyctl restore "$ARCHIVE" --no-restart     # 仅恢复文件，不重启服务
```

- **事务与回滚**：`restore` 按 `L1 -> L2 -> L3 -> L4` 顺序持锁，校验归档（校验和、路径安全及纯订阅中心规则：不得含 `etc/sing-box/config.json`、须含 `"mode": "center"` 的 `install.json` 和 `/.well-known/proxyctl-health` 的 `Caddyfile`），落盘前在 `/var/lib/singbox-sub-manager/restore-snapshots/` 保存逐字节恢复前映像。若重启后复检失败则自动回滚；回滚成功返回 `4`，回滚失败返回 `5` 并保留该映像目录供人工恢复。`restore` 不会重新渲染 `clash.yaml`/`sr.txt`，在已部署订阅中心恢复 `nodes.conf` 后请执行 `sudo proxyctl node publish` 重新发布订阅。
- **对 monitor 的影响**：归档中存在的 `monitor-state.json` 与 `monitor-paused` 会按归档内容还原（备份时处于暂停，恢复后仍为暂停，需手动 `proxyctl monitor resume`）；若归档不含 `monitor-paused`，恢复时会删除本机既有暂停标记；若归档不含 `monitor-state.json`，则保留磁盘上现有的状态文件不变。
- **退出码（仅适用于 `backup` / `restore`）**：`0` 成功、`1` I/O 或服务失败、`2` 参数错误、`3` 归档校验或安全预检失败（零写入）、`4` 复检失败且已自动回滚、`5` 回滚失败需人工介入。
