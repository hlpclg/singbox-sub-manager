# INT2 打包安全（已封账）

基线 804a609，主提交 15c1da7446599464bc1215ad3675f9c69125c847。敏感文件泄露风险 L2，单仓构建目标。
初版 186f6c2 引入 make package，未查到仓内消费者。保留入口、check/build、dist/proxy-installer.tar.gz 及 ./ 布局。仅打包固定 Git 提交，行为见 [打包说明](../../packaging.md)，无需重复修改 README。未改 Release 流程。

| 契约和风险 | 实现 | 2026-12-13 隔离验收 |
|---|---|---|
| 未提交、敏感和本机文件不得进入归档 | Makefile、scripts/package-archive.sh 明确文件来源及字面路径 | 旧实现泄露 .env 等模拟文件。临时仓库真实 make package 后 tar 清单对比精确为 254 文件，含 13 份测试资料。复审加入 5 个已提交探针均排除，保留无关临时文件 |
| 失败、取消及超时不得发布半成品 | 同目录临时文件，校验后重命名 | tests/package_test.go 覆盖脏文件、重复、错误根、符号链接、校验或构建失败、清单部分失败、归档失败、单进程及进程组 TERM、超时和清理。go test -v -count=1 ./tests/... 通过 |
| 保持发布资产及既有门禁 | 原有 CI 自动运行 Go 测试 | bash tests/test_release_assets.sh 164 项通过，bash -n 和 ShellCheck 0.9.0 检查打包脚本通过 |

Go 1.22.12 linux/arm64 一次性 --init 容器双命名卷，go test -race -count=1 ./...、go vet ./...、GOOS=darwin go build ./...、git diff --check 通过，gofmt -l . 无输出。独立复审关闭通配符、清理和取消问题。允许路径中的源码内容仍须提交前审查。
