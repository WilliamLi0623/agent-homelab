# 设计方向已批准：WP-01B 真实 PVE 任务身份契约

2026-10-08，owner 在当前 codex-b 会话中确认接受 caaf2da 所载提案，批准
新增 additive migration 和持久化 operation task expectation 的设计方向。
实现尚未开始；以下提案正文保留为批准时的依据。批准不等于迁移完成、目标
PVE 版本验证、T8 验收、PR 合并、部署或产品凭据使用授权。历史 UNKNOWN 的
具体人工终态操作仍需独立证据与对应操作授权，不能根据这次确认直接执行。

本文是可复核提案，未修改已接受规格、schema-17 或运行中的服务。
当前实现安全修复为 `f09b6d6fadd36624c7cddc85489d62e0b9b88b54`，
基点 `a6076757d0eb202e2b2088c595577e129451d510`，PR #16 保持 draft。

## 需要决定的冲突

已接受规格把 S1 的 task.id 与 issuance VMID 直接比较。
PVE 的 clone 任务使用源模板 VMID；跨容器 move 使用源/目标 volume key 的复合 ID。
因此严格执行规格会保留 UNKNOWN，无法完成真实 clone/move。
仅把所有任务 ID 都当成目标 VMID、由 UPID 合成返回字段，或从 guest status
推断任务成功，都会绕过本轮修复，不能用来解除阻断。

依据：[PVE 容器 API 源码](https://github.com/proxmox/pve-container/blob/master/src/PVE/API2/LXC.pm)、
[task status 源码](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Tasks.pm)。
已核对 repository SubmitMutation 使用模板 clone、跨容器 move；不是另一种 API。

## 推荐的后续设计（需要规格决定）

新增一个版本化、不可修改的 operation task expectation，与 issuance 在同一
事务内写入。保留 schema-17 字面 SQL，通过新的 additive migration 建立
expectation 表；不能偷偷修改 schema-17，也不能只依赖进程内 runtime 配置。
每次 durable expectation 与具体 op_id、binding/generation、epoch、issuance
revision 绑定；历史缺少 expectation 的 open operation 继续 UNKNOWN。

| 操作 | 发送前必须持久化的关联信息 |
| --- | --- |
| clone | worker=vzclone，源模板 VMID，目标 VMID，session/epoch/generation 所有权，node，controller principal |
| start/stop/destroy | 对应 worker，精确 VMID、generation、node、controller principal |
| move | worker=move_volume，源/目标 VMID，源/目标 volume key，精确 workspace volume，generation、node、controller principal |
| config/attach | 明确 synchronous S0；若目标版本有 asynchronous 形式，先规定其 worker 和 identity，未知形式保持 UNKNOWN |

principal 仅是 token 标识，不能包含 secret；事件仍只记录去标识的 reason。
S1 必须同时验证返回记录、完整 UPID、预先持久化的 expectation 和 ended exitstatus。
clone 的成功任务证据与目标所有权 readback 分工明确：readback 不能代替任务结束证据。
move 的 source key/target key 目前在 adapter preflight 内才决定；需要把只读
preflight 和唯一 mutation leaf 的边界明确化，让 Manager 在发送前记录准确选择。
不得把 preflight 扩展成第二次 mutation，也不得遇到 UNKNOWN 就重发。

需要新增原子 open/handoff、CAS、外来写入 quarantine 和 expectation 生命周期
规则；Store settlement 不应接受绕过上述关联检查的 caller-supplied evidence。
完成/删除 expectation 与 ledger/archive 的审计保留关系也需明确，不能先删证据。

## 接受条件

1. owner 接受修订的 task identity 定义及 schema 版本边界，更新 T5/T8 验收矩阵。
2. 在发送前、收到 UPID 后、结算/交接前逐点注入 crash；恢复只观察、不重发。
3. 正确真实 clone/move 记录能结算；错源模板、目标 VMID、volume key、generation、
   node、user/tokenid、missing/running/failed task 都有正负控制。
4. 迁移回滚失败、旧 open operation、并发 CAS、事件去重和签名身份检查通过。
5. 非作者审查精确 SHA，Linux/race CI 通过；指定 verifier 在获授权的隔离目标上
   验证目标 PVE 版本。此提案不授予 live mutation 或产品凭据使用权限。

当前可选择：接受上述 additive migration 的设计方向后实施；或保持 gate closed，
先要求一个不改变 schema 的替代关联方案证明它能持久化相同的完整期望信息。
不建议在不修订规格的情况下“放宽比较”直接进入 T8/合并。

## 提案复核后的补充决定点

Gemini 对提案文本的只读架构评估认为持久化方向合理，同时指出历史 UNKNOWN
处理、quarantine 及职责边界还需决定；它未执行命令或验证目标 PVE 版本。
其“目标版本 worker 行为稳定”的假设尚未证实，不能直接用于部署验收。

- Move preflight 应在事务外只读执行，不能在 BEGIN IMMEDIATE 内进行网络 I/O。
  随后在 Store 事务中 CAS 检查完整 generation/phase/revision，原子写入精确计划
  和 issuance。唯一 leaf 使用该计划与两个 digest；digest 冲突只接受明确拒绝，
  不能重新选择 key、重写 expectation 或在同一 issuance 上重发。
- expectation 的 operation key 唯一且不可更新；包含版本、node、worker、principal、
  source/target/key/volume 和相应 generation。handoff 原子保留旧记录并写入下一条；
  settlement 与 expectation 对齐，归档后仍保留可审计关联。
- 外来写入、缺失 expectation、版本不支持或字段冲突都 quarantine/UNKNOWN。
  不根据 status、时间或新的运行时配置补齐历史 expectation。
- 历史 open operation 的人工恢复/终态裁决必须另有明确证据和 owner 授权规范；
  不能把 discard/abort 当作默认解锁方式，也不能绕过 settlement trigger。
  该流程应允许保留证据并明确无法恢复的状态，不能宣称已自动解决。
- schema 新增范围、preflight 与 Store/Manager/adapter 合约变化、历史终态裁决
  三项均纳入 owner 的同一具体设计决定；接受提案方向不等于批准 live 操作。
