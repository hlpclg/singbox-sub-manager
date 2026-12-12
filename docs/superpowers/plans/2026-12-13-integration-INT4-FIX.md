# INT4-FIX 同机端口回归（已封账）

基线 804a609，主提交 486fb186ee7c0dc12faf897f61ce908738b1db98。经明确批准仅修正 tests/test_v010_flow.sh 的旧角色互斥断言。README 不适用，生产行为及发布工作流不变。

| v0.11 契约 | 验收 |
|---|---|
| 中心保留 TCP 80 和 443 | 分别返回 1、明确端口错误、未写入实例、show 失败 |
| 9443 可共存 | 安装成功、输出与 show 一致、监听成功、purge 关闭端口且无资产残留 |
| 邻接路径 | 保留 bootstrap 拒绝、订阅发布和清理，沿用既有超时和退出清理，无新增运行时取消路径 |

2026-12-13，原版及首次组合均 119 通过、3 失败。Go 1.22.12 一次性 root 容器双命名卷，PROXYCTL_REAL_FS_TESTS=1 bash tests/test_v010_flow.sh 修正后 140 通过、0 失败、0 跳过。bash tests/test_release_assets.sh 164 通过，bash -n、ShellCheck 0.9.0 和 git diff --check 通过。使用模拟 systemctl，未验证真实 systemd。
