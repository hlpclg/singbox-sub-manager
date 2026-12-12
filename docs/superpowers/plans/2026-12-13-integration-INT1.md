# INT1 用户文档精简（已封账）

基线 804a609（v0.11.0），原稿补丁 SHA-1 ec40a31128564beb83bde80a554b663efe2d6974。
主提交 4599abd7b14cb2995270d7fa3f0250ffe34bca90。仅 README、SECURITY、CLI、节点、排障及升级六份文档，保留精简结构。无代码和版本变更。

| 契约 | 验证与结果 |
|---|---|
| 快速部署、空中心、端口、注册与恢复 | 对照真实 proxyctl 帮助、安装脚本和 e00954a 差异，校验先于执行，迁移备份失败须停止，旧版 latest 路径仅作历史说明 |
| 链接和示例 | 34 个相对链接含锚点、围栏、29 个 Bash 块 bash -n 通过，六个 Release URL 返回 200 |
| 回滚与资产 | bash tests/test_bootstrap_restore.sh、bash tests/test_release_assets.sh 分别通过 102、164 项 |
| 回归 | 2026-12-13 Go 1.22.12 一次性容器双命名卷，go test -count=1 ./...、go test -race -count=1 ./...、go vet ./... 成功，gofmt -l . 无输出，git diff --check 通过 |

独立复审已关闭恢复占位符、备份失败继续清理及历史升级风险。纯 Markdown 无新增运行时 I/O、取消、超时或持久化路径，未执行真实部署。
