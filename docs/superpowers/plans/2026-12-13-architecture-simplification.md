# 架构精简实施与验收

按 2026-12-13 用户批准的路线图串行实施。Neon 实施和测试，Astra 独立审查与本地提交。
分支 feature/architecture-simplification，起点 75b7763。六份用户文档保持未暂存，初始
`git diff | shasum` 为 ec40a31128564beb83bde80a554b663efe2d6974。
按仓库 task-lifecycle、review-closure 和 verification-gates 执行，契约冲突或安全边界变化时停止。
各项回滚均先 revert 对应封账提交，再 revert 主提交，涉及多项时逆序操作。

## AS3 · Shell 公共逻辑（已封账）

基线 75b7763。单仓测试变更，L1。独立比对三个入口的顶层函数，仅忽略函数名。
install / bootstrap / merge 各 2674 / 887 / 516 行。8 组三方共用、4 组两方共用，
多余副本 197 / 4077 行。片段、生成器、生成物和漂移检查需要同步维护，
因此只在已有 tests/test_shared_guards.sh 约束相同函数，不引入生成步骤或运行时依赖。

| 契约 | 成功及失败验证 | 取消、超时及清理 |
| --- | --- | --- |
| 校验、资产、角色与后台辅助函数 | 原件一致，临时副本漂移或缺失应失败 | 静态源码检查无服务生命周期，沿用测试目录清理 |
| CLI、输出、状态与锁 | 单文件隔离运行，核对入口及失败退出，生产脚本逐字节不变 | 保留 install 同步 9/8/7/6、bootstrap 后台 9/8/7、merge 前台 9/8 与后台 7/6。用既有共享守卫测试检查锁等待、信号、超时与释放 |

README 不适用，用户调用方式无变化。生成一致性不适用，没有生成物。

主提交 638f74e。测试 +71 行，覆盖组数 0 → 12，三个脚本行数与内容不变。
初版 bootstrap --help 会经过主机检查，已改用 --upgrade --replace-proxyctl。
断网单文件验证 install --help、bootstrap 冲突参数、merge 临时锁与缺失节点文件分别返回 0、2、1。
bash tests/test_shared_guards.sh 54/54，含正文漂移、缺失与截断负例。独立验证截断单一函数也被拒绝。
三入口和该测试逐文件 bash -n 与 ShellCheck 0.9.0（Ubuntu 24.04 apt 同版本）通过。
未变更生产入口，不涉及下载探测。规格与质量复审通过，无遗留阻断。

本文完整 Go 门禁均用 docker run --rm --init，golang:1.22-bookworm，
命名卷 singbox-gomod 和 singbox-gobuild。AS3 在 Go 1.22.12 linux/arm64 下
go test -count=1 ./... 和 go test -race -count=1 ./... 各 15 包通过，
go vet ./... 成功，gofmt -l . 无输出。各项提交前后核对差异、暂存清单、状态和提交统计。

## AS4 · 服务职责拆分（已封账）

基线 db7240d，主提交 bed0f80。L1 原包机械移动，按事务生命周期风险做专项核对。
Reality 与 Hy2 各保留 service.go 放共享定义和 Show，分别另建 txn、install、
reinstall、uninstall、recover 五个文件。原文件 2740 → 596、1589 → 340 行，
各包最大文件 943、518 行。总计 4329 → 4439 行，增量来自文件头、导入和定位注释。

| 契约 | 检查 | 结果 |
| --- | --- | --- |
| 符号、签名、初始化及函数体 | Go 解析器按声明比较非注释 token，核对 go doc -all、导入和包级变量 | 121 + 41 个非导入声明全等，仅调整失效位置注释，lifecycleHook 留在原文件 |
| 事务、失败恢复、取消超时及释放 | go test -count=1 ./internal/realitynode ./internal/hy2node，含 TestServiceCrashRecovery、TestServiceRecoverMatrix、TestCancellationMatrix、TestUninstallRollbackTimeout | 两包通过，聚焦 vet 与格式检查通过 |
| 全仓兼容 | 同 AS3 的完整 Go 门禁重新执行，另跑 GOOS=darwin go build ./... | 15 包普通和 race 均通过，vet 与构建成功，格式无输出 |

规格和质量审查通过，提交前复核 12 个文件摘要一致。README 不适用，无用户行为变化。
Shell 未变，不重复执行 AS3 专项。

## AS5 · 历史构建与死路径清理审计（已封账）

基线 c4802fd。L0 纯审计记录，删除 0 项，已跟踪文件数 262 → 262，代码与脚本 0 变更。

- `Makefile` `package`（`dist/proxy-installer.tar.gz`，仅 `186f6c2` 初始提交引入）：全仓代码、测试、CI、release.yml 及文档均无仓内调用；正式发布已由 `release.yml` 产出 5 份独立资产与 `checksums.txt`。该目标 `tar` 虽排除 `.git`/`bin`/`dist`，但打包工作目录仍可能包含未排除的忽略文件，验收仅执行 dry-run，不运行实际打包。因无法确认外部消费者，予以保留并记录。
- 无 `//go:generate` 或其他无消费者生成逻辑；13 份 `testdata`（`internal/backup/testdata/v0.7.0-backup.tar.gz`、`internal/transaction/testdata/schema1/journal.json`、`internal/realitynode/testdata/` 下 11 份 fixture）均有兼容或集成测试用途，全部保留。
- `docs/aws.md`（被 README 引用）、`docs/reality-node-validation.md`（被 CI/release/测试引用）、`docs/walkthrough-v0.2.0.md`（历史演练记录）、`examples/nodes.conf.example` 与 `docs/superpowers/` 历史规格/计划均保留。
- HEAD `README.md` 中的旧三资产说明在用户工作区既有修改中已移除，本任务保持不碰；本地未跟踪/忽略资产（`bin/`、`dist/`、`proxyctl`、`plan.md` 等）保持不碰。

验收（日志 `/tmp/AS5-gates.log`）：`make -n build test fmt check package` 退出码 0；只读断网容器（不设 `DIST_DIR`）执行 `bash tests/test_release_assets.sh` 通过（164/164）。纯文档记录复用 AS4 Go 1.22.12 完整门禁（`/tmp/AS4-gates.log`，15 包普通与 race、`go vet`、`gofmt -l .`、`GOOS=darwin go build ./...` 全通过），无需重复运行 Go。README 不适用，未触碰 6 份用户文档。

主提交 e46d06f。独立复核了目标历史、发布清单、测试引用与工作区差异，规格与质量审查通过。
2026-12-13 核对 bed0f80 至本项仅验收记录改变，Go 门禁证据仍有效。
没有引入运行时 I/O、取消、超时或清理路径。外部打包调用情况仍未知。
