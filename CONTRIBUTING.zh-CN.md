[English](CONTRIBUTING.md) · **简体中文** · [繁體中文](CONTRIBUTING.zh-TW.md) · [日本語](CONTRIBUTING.ja.md) · [한국어](CONTRIBUTING.ko.md)

# 参与贡献

Agent Homelab 是一个实验性的单维护者项目。欢迎提交 Issue 和 Pull Request，但不提供支持承诺，维护者将视时间情况进行评审。动手前请先阅读[项目总览](README.zh-CN.md)与[安全策略](SECURITY.md)。在选定的架构设计中，Hermes Kanban 负责调度；历史保留的早期 Controller 代码、服务单元及引导脚本仅作归档参考，不应用于全新部署。

无需 homelab 环境、服务商登录、个人 CLI 配置或部署包装脚本，即可构建和测试源码。[源码引导指南](docs/development/bootstrap.md)列出了所需前置依赖。源码测试通过不代表已验证实机强制执行、受认证工具调用、账号隔离或部署就绪度。

## 从 Fork 参与贡献

1. Fork 本仓库并从 `main` 创建主题分支。
2. 涉及行为变更时，先补充失败的回归测试，再提交修复。仅对你修改的 Go 文件运行 `gofmt`。
3. 在仓库根目录运行合并门禁检查：

   ```sh
   go build ./...
   go vet ./...
   go test ./... -count=1
   git diff --check
   bash scripts/check-public-hygiene.sh
   python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
   go run ./cmd/contract-runner -python .venv/bin/python
   ```

   契约测试需要固定版本的 `tests/requirements.txt` 依赖，CI 采用相同方式安装（参见 [docs/ci.md](docs/ci.md)）。

   UI 变更还需运行 `npm --prefix ui ci --no-audit --no-fund`、`npm --prefix ui test -- --run` 与 `npm --prefix ui run build`。`scripts/` 下的变更还需运行 `bash scripts/test-check-scripts.sh`。仅限 Linux 的行为需在 Linux 下测试。

   本地常见注意事项：`internal/sessionruntime` 测试要求 `PATH` 中存在 OpenSSH `ssh-keygen`。部分测试会在临时目录创建路径长度上限约 100 字节的 Unix socket，因此请设置不含空格的短 `TMPDIR`（例如 `TMPDIR=/tmp/ah`，权限 `0755`）并以 `umask 022` 运行。报 `AF_UNIX path too long` 或找不到 `ssh-keygen` 属于环境问题而非产品缺陷。
4. 向 `main` 提交 Pull Request，写明变更说明、执行的命令及完整结果（含跳过和失败项）。每个 Pull Request 只聚焦一个主题。

CI 运行在 GitHub 托管运行器上。对于来自 Fork 的 Pull Request，维护者需先人工审阅 diff 并批准后才会触发工作流；在审阅前，涉及 `.github/`、`scripts/`、测试或构建输入的 PR 未获批准时会显示等待状态，属正常现象。

纯文档修改无需新增测试，但请核对准确性、相对链接、占位符以及所提及命令是否真实存在。

## 提交要求

CI 会检查 Pull Request 中每个提交的作者与提交者邮箱地址（`scripts/check-commit-identity.sh`）。因此提交必须使用 GitHub 的 noreply 邮箱（开启 Settings > Emails 中的 "Keep my email addresses private" 后可见），格式如下（替换为你的数字 ID 与用户名）：

```sh
git config user.email "12345678+your-login@users.noreply.github.com"
```

同一检查也会拒绝提交信息里包含其他邮箱地址，因此请勿在 `Signed-off-by` 或 `Co-authored-by` 尾注中使用个人邮箱。若需修正分支上的历史提交，请用 noreply 邮箱 amend 或 rebase 后强推自己的 Fork 分支。

欢迎（但不强制外部贡献者）使用签名提交，也不要求 DCO 签字。提交 Pull Request 即表示你同意按 [Apache License, Version 2.0](LICENSE) 与 [MIT License](LICENSE-MIT) 双重许可提供你的贡献，不附带额外条件或限制。

## 凭据与私有数据

本地合成测试无需任何生产或模型凭据。统一使用 `example.invalid`、`192.0.2.0/24`、`<user>`、`<home>` 和 `<repo-root>` 等文档占位值。严禁将真实网络拓扑、凭据路径、账号邮箱、令牌或设备码写入源码、日志、提交说明和 Pull Request 正文。疑似泄露请按 [SECURITY.md](SECURITY.md) 中说明，仅以位置与类别私下报告。

## 维护者与智能体协作工作流

维护者协同多个 AI 编程智能体开发本项目。[AGENTS.md](AGENTS.md) 是其工作规范，[项目状态板](docs/CURRENT_STATE.md)记录维护者的当前状态、决策与未决门禁。外部贡献者提交 Pull Request 无需了解这些内部流程，它们主要用于说明部分文档为何保留了内部记录风格。

工作流内各角色分工如下：

| 角色 | 职责 |
| --- | --- |
| Implementer | 在独立 worktree 中负责单个指定范围，单写者边界；负责实现、验证并返回精确候选提交。 |
| Orchestrator | 分配互不重叠的改动面、协调依赖、校验交接并维护状态板。 |
| Independent reviewer | 只读审查他人提交的不可变 SHA 或范围，在不修改候选代码的前提下记录发现的问题。 |
| Verifier / runtime operator | 在明确授权的环境中将测试或部署证据绑定到经审查的源码与产物哈希。 |
| Owner | 决定架构、凭据与权限；保留最终合并、发布及实机操作门禁。 |

候选提交在审查前需冻结：审查记录需明确完整基准与提交 SHA、范围、变更文件、命令、退出码、环境与已知缺口。候选内容若发生变更必须重新审查。审查者不修改主目录树，写入文件的测试在独立临时副本中运行。P0/P1 问题、违背不变量及强制门禁失败会阻塞合入；不可获得的证据保持 pending。交接、审查与验证格式见 [AGENTS.md](AGENTS.md)。维护者提交还会按部署配置的签名器与 noreply 身份签名，参见[提交签名指南](docs/development/git-signing.md)。

通过源码检查或获得评审批准均不自动授予发布或部署权限；单独的证据与所有者门禁记录在[发布检查清单](docs/release-checklist.md)中。
