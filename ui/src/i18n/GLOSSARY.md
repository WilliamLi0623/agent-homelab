# UI glossary

One term per concept in every locale. The UI catalogues in this directory and
the translated READMEs use the same terms. When a concept is missing, add a row
here in the same change that introduces it.

Not translated, in any locale: product and component names (Codex, Controller,
Hermes Kanban, Cloudflare Access, App Server, Proxmox, OpenAI, Spark, Git, MCP,
K3s; a document may gloss Controller once, e.g. Controller（控制器）), model and profile
names, identifiers, task and attempt IDs, repository names, refs, commit SHAs,
raw state and error codes (`RUNNING`, `setup_failed`, `intake_paused`), and log
or event text that comes from the Controller.

| Concept | en | zh-CN | zh-TW | ja | ko |
| --- | --- | --- | --- | --- | --- |
| task | task | 任务 | 任務 | タスク | 작업 |
| attempt (one execution of a task) | attempt | 尝试 | 嘗試 | 試行 | 시도 |
| repository | repository | 仓库 | 儲存庫 | リポジトリ | 저장소 |
| branch | branch | 分支 | 分支 | ブランチ | 브랜치 |
| commit | commit | 提交 | 提交 | コミット | 커밋 |
| base ref | base ref | 基准引用 | 基準引用 | ベース参照 | 기준 참조 |
| checkout | checkout | 检出 | 簽出 | チェックアウト | 체크아웃 |
| fetch (Git) | fetch | 获取 | 擷取 | フェッチ | 가져오기 |
| cancel | cancel | 取消 | 取消 | キャンセル | 취소 |
| retry | retry | 重试 | 重試 | 再試行 | 다시 시도 |
| interrupt | interrupt | 中断 | 中斷 | 中断 | 중단 |
| continuation (follow-up instruction to a running attempt) | continuation | 追加指令 | 追加指示 | 追加指示 | 후속 지시 |
| objective | objective | 目标 | 目標 | 目的 | 목표 |
| worker | worker | 工作节点 | 工作節點 | ワーカー | 워커 |
| operator | operator | 操作员 | 操作人員 | オペレーター | 운영자 |
| console | console | 控制台 | 主控台 | コンソール | 콘솔 |
| session (Codex session) | session | 会话 | 工作階段 | セッション | 세션 |
| thread (Codex conversation thread) | thread | 对话串 | 對話串 | スレッド | 스레드 |
| turn | turn | 回合 | 回合 | ターン | 턴 |
| conversation | conversation | 对话 | 對話 | 会話 | 대화 |
| prompt | prompt | 提示词 | 提示詞 | プロンプト | 프롬프트 |
| approval (of a Codex action) | approval | 批准 | 核准 | 承認 | 승인 |
| authorization (permission to use) | authorization | 授权 | 授權 | 認可 | 권한 |
| authentication (who you are, sign-in) | authentication | 认证 | 身分驗證 | 認証 | 인증 |
| provider (model provider) | provider | 提供方 | 提供者 | プロバイダー | 제공자 |
| model | model | 模型 | 模型 | モデル | 모델 |
| route (model route) | route | 路由 | 路由 | ルート | 경로 |
| fallback route | fallback route | 备用路由 | 備援路由 | フォールバックルート | 대체 경로 |
| quota | quota | 配额 | 配額 | クォータ | 할당량 |
| reasoning effort | reasoning effort | 推理强度 | 推理強度 | 推論の強度 | 추론 강도 |
| generation (route generation) | generation | 代次 | 世代 | 世代 | 세대 |
| event timeline | event timeline | 事件时间线 | 事件時間軸 | イベントタイムライン | 이벤트 타임라인 |
| working directory | working directory | 工作目录 | 工作目錄 | 作業ディレクトリ | 작업 디렉터리 |
| setup (worker setup stage) | setup | 准备 | 準備 | 準備 | 준비 |
| cleanup | cleanup | 清理 | 清理 | クリーンアップ | 정리 |
| intake (task intake) | intake | 接收任务 | 接收任務 | タスクの受付 | 작업 접수 |
| publish / publication | publish | 发布 | 發布 | 公開 | 게시 |
| copy | copy | 复制 | 複製 | コピー | 복사 |
| handoff (to human operator) | handoff | 交接 | 交接 | 引き継ぎ | 인수인계 |
| filter | filter | 筛选 | 篩選 | 絞り込み | 필터 |
| validate / validation | validation | 验证 | 驗證 | 検証 | 검증 |
| credential(s) | credential | 凭据 | 憑證 | 認証情報 | 자격 증명 |
| token | token | 令牌 | 權杖 | トークン | 토큰 |
| operation (an action the operator asked for) | operation | 操作 | 操作 | 操作 | 오퍼레이션 |
| scheduling (Hermes Kanban) | scheduling | 调度 | 排程 | スケジューリング | 스케줄링 |
| execution (the Controller) | execution | 执行 | 執行 | 実行 | 실행 |
| Kanban board | board | 看板 | 看板 | ボード | 보드 |
| agent (coding agent) | agent | 智能体 | 代理程式 | エージェント | 에이전트 |
| gateway | gateway | 网关 | 閘道 | ゲートウェイ | 게이트웨이 |
| template (guest template) | template | 模板 | 範本 | テンプレート | 템플릿 |
| container | container | 容器 | 容器 | コンテナー | 컨테이너 |
| merge gate | merge gate | 合并门禁 | 合併關卡 | マージゲート | 병합 게이트 |
| backend | backend | 后端 | 後端 | バックエンド | 백엔드 |
| request (HTTP/API request) | request | 请求 | 要求 | リクエスト | 요청 |
| loading | loading | 加载中 | 載入中 | 読み込み中 | 불러오는 중 |
| language | language | 语言 | 語言 | 言語 | 언어 |
| custody (the Controller's own store of a finished change) | custody | 托管 | 託管 | カストディ | 커스터디 |
| reconcile (settle an unknown outcome by reading the platform's record) | reconcile | 对账 | 對帳 | 照合 | 대조 확인 |
| check (ask again about the same request; not a retry) | check | 核对 | 核對 | 確認 | 확인 |
| verdict (the card with the state and the next step; UI term, not shown as a word) | current state and next step | 当前状态与下一步 | 目前狀態與下一步 | 現在の状態と次の手順 | 현재 상태와 다음 단계 |
| draft (text not sent yet) | draft | 草稿 | 草稿 | 下書き | 초안 |
| refresh (read the data again, in place) | refresh | 刷新 | 重新整理 | 更新 | 새로 고침 |
| try again (repeat a failed read; starting work again is retry) | try again | 再试一次 | 再試一次 | もう一度読み込む | 다시 불러오기 |
| reload (the page or the conversation) | reload | 重新加载 | 重新載入 | 再読み込み | 새로 고침 (페이지) / 다시 불러오기 (대화) |

### State labels

In-progress and completed forms must never look alike. Use the pattern on
the left for "in progress" and the one on the right for "done" in every
state list.

| Concept | en | zh-CN | zh-TW | ja | ko |
| --- | --- | --- | --- | --- | --- |
| in progress / done pattern | Running / Completed | 正在… / 已… (运行中 / 已完成) | 正在… / 已… (執行中 / 已完成) | …中 / …済み・完了 | … 중 / …됨 |
| connected / connecting (stream) | Live / Connecting | 已连接 / 正在连接 | 已連線 / 正在連線 | 接続済み / 接続中… | 연결됨 / 연결 중 |
| in progress (count of all active task states) | In progress | 进行中 | 進行中 | 進行中 | 진행 중 |
| running (one state) | Running | 运行中 | 執行中 | 実行中 | 실행 중 |
| blocked (task cannot proceed; not a ban) | Blocked | 已受阻 | 已受阻 | 進行不可 | 진행 불가 |
| needs attention (a task the operator should look at) | Needs attention | 需要关注 | 需要注意 | 要対応 | 확인 필요 |
| unknown (an outcome that nobody has read back) | Unknown | 未知 | 不明 | 不明 | 알 수 없음 |
| not confirmed (a request without an answer; not the same as unknown or pending) | Not confirmed | 未确认 | 未確認 | 未確認 | 확인되지 않음 (칩: 미확인) |
| live / not live (page data; opposites shown in one place) | Live / Not live | 实时连接 / 非实时 | 即時連線 / 非即時 | リアルタイム / 非リアルタイム | 실시간 / 실시간 아님 |
| stale (data from an earlier read) | Data from {time} | 数据截至 {time} | 資料截至 {time} | {time} 時点のデータ | 데이터 기준 시각: {time} |
| pending (waiting to be processed) | Pending | 待处理 | 待處理 | 処理待ち | 대기 중 |
| queued | Queued | 排队中 | 已排入佇列 | キュー待ち | 대기열에 있음 |
| dispatched | Dispatched | 已派发 | 已分派 | ディスパッチ済み | 배정됨 |

## Style

- zh-CN: Mainland terminology. zh-TW: Taiwan terminology, written directly in
  Traditional characters, never converted from Simplified (软件/軟體,
  默认/預設, 设置/設定, 信息/資訊, 登录/登入, 加载/載入, 网络/網路).
- zh-CN, zh-TW, ja: full-width punctuation in sentences, no space before it.
- zh-CN, zh-TW: a space between Han text and Latin words, numbers or
  placeholders (`共 {count} 个`, `Codex 任务控制台`).
- ja: です・ます for sentences; noun phrases for buttons and labels; no space
  before counters (`{count}件`); a half-width space between kana/kanji and
  Latin words or numbers (`Codex セッション`).
- ko: 합니다체 for sentences; noun phrases for buttons and labels.
- Input-format examples stay in English (`owner/repository`).
- Who does what: Hermes Kanban schedules; the Controller executes. Never
  write that the Controller schedules or decides priority.
- Keep every `{placeholder}` exactly as in English. Plural messages list only
  the plural categories the locale uses (`one`/`other` for English, `other`
  only for Chinese, Japanese and Korean).
