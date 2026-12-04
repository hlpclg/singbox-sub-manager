# 验证门禁

## 三级验证

- 聚焦测试：开发循环（含多轮审查修复）仅运行对应失败复现测试与受影响最小变化，不得称为完整门禁。
- Task 专项门禁：覆盖当前 Task 全部影响范围，待 P0/P1 审查阻断项全部闭环后在交接前运行。
- 完整门禁：正式交付或合并前运行一次。

门禁失败或门禁后发生任何代码、脚本或配置改动，原门禁证据立即失效，必须在最终代码树上重跑受影响专项门禁。

`test_bootstrap_upgrade.sh`、`test_v010_flow.sh`、`test_install_update.sh` 在未开启 `PROXYCTL_REAL_FS_TESTS=1` 时会跳过真实路径区段并返回退出码 0。若当前开发或修复位于真实路径、真实候选二进制等 `PROXYCTL_REAL_FS_TESTS=1` 专属区段，聚焦复现必须在 `--rm` root 容器中显式开启该变量，严禁将 `SKIP` 计为复现或通过证据。

纯文档或流程变更可以复用仍有效的构建和测试证据，但必须记录基线、变更范围、证据时间、未受影响理由和省略命令。代码、测试、依赖、配置、迁移或生成物变化按影响范围补跑。

## 本仓库完整门禁

Go 命令在 Go 1.22 容器中执行：

```text
go test -race -count=1 ./...
go vet ./...
gofmt -l .
```

`gofmt -l .` 必须无输出。Shell 文件变化时执行对应 ShellCheck 和专项 Shell 测试；工具版本或安装来源必须与 CI 一致。CI 使用系统包时，不能用另一版本通过替代 CI 等价证据。

容器执行约束：

- 可提前基于 `golang:1.22-bookworm` 构建本地测试镜像（预装与 CI 同版本的 `shellcheck`、`procps` 等依赖）以省去每轮 `apt-get`；门禁报告须记录 `go version` 与 `shellcheck --version` 并核对与当前 CI 一致，CI 工作流或 runner 升级时必须重建校准镜像。
- 必须保持 `docker run --rm` 一次性容器，严禁改为 `docker exec` 长驻复用根文件系统，以免容器内残留路径干扰真实路径测试。
- 编译与模块缓存必须挂载 Docker 命名卷（同时挂载 `/go/pkg/mod` 与 `/root/.cache/go-build`），严禁将缓存挂载到工作区目录内。

Git 门禁：

```text
git diff --check
git diff --cached --name-only
git status --short
git show --stat --oneline HEAD
```

## 报告格式

完成报告至少包含：比较基线、变更文件、实际运行命令、退出码或成功结论、首个失败根因、复用和省略的证据、主提交 SHA、状态封账结果和最终工作区状态。封账提交通过 Git 历史和固定提交消息识别，不要求在其自身内容中记录自身 SHA。

不得使用以下替代关系：

- race 通过不能替代并发逻辑确定性测试。
- linter 通过不能替代构建或行为测试。
- 聚焦测试通过不能替代专项或完整门禁。
- 测试通过不能替代规格逐项核对。
