# 源码打包（`make package`）

`make package` 最初于初始提交 `186f6c2` 引入，仓内无其他脚本、测试或工作流消费该归档。正式发版资产由 [.github/workflows/release.yml](../.github/workflows/release.yml) 产出（`proxyctl-linux-amd64`、`proxyctl-linux-arm64`、`install-proxy.sh`、`merge-nodes.sh`、`bootstrap-node.sh` 五份资产与 `checksums.txt`），与 `make package` 互相独立。

为兼顾可能存在的外部调用方，`make package` 保留原有命令名、`check` / `build` 前置门禁、输出路径 `dist/proxy-installer.tar.gz` 及归档内 `./` 根布局，并由 [scripts/package-archive.sh](../scripts/package-archive.sh) 收紧为基于固定单次 Git `HEAD` 提交与正向白名单的安全源码归档，不再打包整个工作区。

## 正向允许与排除范围

脚本在开始时先将 `HEAD^{commit}` 固定为单次提交 SHA，校验 `git ls-tree` 完整退出码为 0，随后仅正向放行以下文件并通过 `git --literal-pathspecs archive --format=tar.gz`（字面量 pathspec，不展开 `*`/`?`/`[` 通配符）直接打包该提交：

- **允许的根目录文件**：`.gitignore`、`AGENTS.md`、`LICENSE`、`Makefile`、`README.md`、`SECURITY.md`、`bootstrap-node.sh`、`go.mod`、`go.sum`、`install-proxy.sh`、`merge-nodes.sh`。
- **允许的目录与扩展名**（排除隐藏路径段 `/.` 与通配符元字符）：
  - `.github/workflows/*.yml`、`.github/workflows/*.yaml`（不递归子目录）
  - `cmd/*.go`、`internal/*.go`（递归 Go 源码与测试）
  - `docs/*.md`（递归 Markdown 文档）
  - `examples/*.example`（示例文件，如 `examples/nodes.conf.example`）
  - `scripts/*.sh`（如 `scripts/package-archive.sh`）
  - `tests/*.sh`、`tests/*.go`
- **明确允许的 13 份兼容 `testdata` 夹具**：固定枚举 `internal/backup/testdata/v0.7.0-backup.tar.gz`、`internal/realitynode/testdata/` 下 11 份夹具（含测试用模拟 `secrets.json`）及 `internal/transaction/testdata/schema1/journal.json`。
- **其余一切默认排除**：工作区未跟踪/忽略文件、未暂存与已暂存未提交改动、`.git/`、`bin/`、`dist/`、本机缓存，以及即使误提交到 `HEAD` 的 `.env`、真实 `nodes.conf`、`id_rsa`、`credentials.json`、`*.pem`、`*.key`、`*.log`、通配符文件名或非白名单 `testdata` 文件均不会进入归档。

## Git、未提交改动与失败语义

- **Git 根校验**：必须在当前仓库的 Git 根目录执行，且禁止设置 `GIT_DIR` / `GIT_WORK_TREE`；非 Git 目录、父 Git 仓库子目录、空仓库、`git ls-tree` 失败或缺少核心仓库文件时一律拒绝并返回非 0。
- **未提交与脏工作区语义**：归档严格读取固定单次 `HEAD` 提交对象库（内置 `tar.gz` 压缩，重复打包 SHA256 稳定）；未暂存改动、已 `git add` 未提交内容与未跟踪文件不会进入归档。
- **符号链接防护**：若 `dist` 为符号链接、非目录或解析到仓库根目录之外，或 `dist/proxy-installer.tar.gz` 为符号链接或非普通文件，立即报错退出，不跟随符号链接读写外部路径。
- **失败、取消、超时与临时文件清理**：
  - `make package` 先仅清理既有 `dist/proxy-installer.tar.gz`（绝不删除 `dist/` 中不属于本次运行的第三方或无关临时文件），再依次执行 `make check` 与 `make build`，最后生成归档；`check`、`build` 或归档任一步失败均不会残留旧的或残缺的 `dist/proxy-installer.tar.gz`。
  - 归档写入本次独有的同目录临时文件 `dist/.proxy-installer.tar.gz.tmp.*`，经 `tar -tzf` 校验并复核 `dist` 路径安全后原子替换发布；单进程 `git archive --format=tar.gz` 不派生外部 `gzip` 子进程，支持 `PACKAGE_ARCHIVE_TIMEOUT`（默认 300 秒）超时回收；收到 `SIGINT`/`SIGTERM`（含单独 `SIGTERM` 发往脚本）或超时时，立即终止并回收子进程，仅清理本次创建的临时文件与未发布目标。

## 验证

在仓库根目录运行隔离单元测试（使用一次性临时 `git init` 模拟仓库与受控替身，不触碰用户工作区）：

```bash
go test -v -count=1 ./tests/...
```
