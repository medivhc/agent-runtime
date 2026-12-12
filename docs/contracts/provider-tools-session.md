# 契约测试表 · provider / tools / session

本表是 p2-contract-tests 契约测试（`*_contract_test.go`）的索引。每一行都对应一个可执行用例；
失败时以用例名定位。约定：**输入**为公开函数参数或可注入依赖，**输出**为返回值的可观察
部分，**错误**为调用方可以 `errors.Is/As` 判定的约定。

P21 GA 加固迭代补充了 provider 诊断保留、tools 超时/panic/未知工具、session/store 终态与
恢复，以及 engine 工具/供应商超时恢复用例（见文末三节）。

## provider（`internal/provider`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestContractError` | `*Error` 的 message/kind/cause 组合、nil 接收者 | `Error()` 优先 message → cause → kind；`<nil>` 安全 | `Unwrap` 暴露 cause，`errors.As` 命中 `*provider.Error` |
| `TestContractErrorKinds` | 7 个 `ErrorKind` | 字符串值稳定 | 未知 kind 不属于公开词表 |
| `TestContractStreamEventTypes` | 4 个 `StreamEventType` | `text_delta/tool_call_delta/usage/done` | delta 字段可独立携带 |
| `TestContractChatRequestZeroValue` | 零值 `ChatRequest/ChatResponse` | 结构安全、无需构造器 | 参数校验属于 adapter，不属于类型 |
| `TestContractErrorKeepsDiagnostics` | `*Error` 经 `%w` 包装后再 `errors.As` | Kind/StatusCode/RetryAfter/RequestID 全部保留 | cause 仍可 `errors.Is` 命中；`Error()` 使用已脱敏 message |

## provider/openai（`internal/provider/openai`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestContractNewConfigTable` | BaseURL 空/空白/坏 URL/非 http(s)/无 host、MaxRetries 负数/0/正数 | 合法时返回 client；0 使用默认重试次数 | 构造期错误，不产生 client |
| `TestContractStatusClassificationTable` | HTTP 401/403/408/429/400/422/500/503 + 错误文案 | 对应 `Error.Kind/StatusCode/RequestID` | 429 优先于文案；context 文案归一为 `context_length` |
| `TestContractStatusErrorBodyFallbacks` | 纯文本、带空白、空 body、扁平 `message` | 提取可读 message；空 body 用 `http.StatusText` | 永不把未解析的密钥原文暴露出去（另有脱敏用例） |
| `TestContractRetryPolicyTable` | 各 `ErrorKind` | `rate_limit/server/timeout/unavailable` 可重试 | auth/bad_request/context 不重试；纯 error 不重试 |
| `TestContractChatInvalidResponseBody` | 2xx + 非 JSON body | 重试耗尽后失败 | 归一为 `ErrServer`，信息为 `invalid response body` |
| `TestContractChatTransportErrors` | 传输层 timeout / 连接拒绝 | — | 分别归一为 `ErrTimeout` / `ErrUnavailable`，并 wrap 原始 cause |
| `TestContractChatStreamNilYield` | nil yield | 流完整消费 | nil 消费者替换为 no-op，不 panic |
| `TestContractChatStreamInvalidPayload` | 非法 SSE `data:` | — | `ErrUnavailable`，消息 `invalid SSE payload` |
| `TestContractChatStreamEndsBeforeCompletion` | 200 空流 | — | `ErrUnavailable`，消息 `ended before completion` |
| `TestContractAppendFragment` | 增量 id/name 片段 | 首次拼接、重复全量去重 | 空片段不改变累积值 |
| `TestContractParseRetryAfterBoundaries` | `""/0/-5/bogus/空白` | `0` | 非正数/不可解析一律 0 |
| `TestContractNormalizeFinishReason` | 供应商私有 finish reason | 归一为 `stop` | 原始值不泄漏给调用方 |

## tools（`internal/tools`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestContractResultOutcome` | `Result` 的 IsError/Meta.outcome | ok/error/denied/cancelled | 显式 meta 优先于 IsError |
| `TestContractDeniedError` | nil / 空 reason / 带 reason | `ErrDenied[: reason]` | 均可 `errors.Is(err, ErrDenied)` |
| `TestContractPanicError` | panic 值 | `tool panic: ...` | 由 `Invoke` 恢复，进程不崩 |
| `TestContractInvokeNilContext` | nil ctx | 正常执行 | 视为 `context.Background()` |
| `TestContractInvokePreservesExplicitOutcome` | 工具显式返回 `cancelled` | 结果保留 cancelled | 不被 IsError 默认覆盖 |
| `TestContractInvokeStructuredRedaction` | Content/Structured/Meta 含密钥 | 三处都脱敏 | 默认 `BasicRedactor` |
| `TestContractInvokeResultLimitBoundary` | 结果长度 = 上限 / 超上限 | 等于上限不截断；超限截断并写 meta | `truncated/size/sha256` 可审计 |
| `TestContractInvokeErrorResultShape` | 工具返回普通 error | Content 为 `{"error","message"}` | `error_code=tool_error`，outcome=error |
| `TestContractInvokeDeadlineExceededWithoutTimeoutOption` | 调用方 deadline | — | `error_code=timeout`，`meta.timeout=true` |
| `TestContractInvokeTimeoutOption` | `InvokeOptions.Timeout` + 阻塞工具 | 在时限内返回 | `error_code=timeout`，`meta.timeout=true`，outcome=error |
| `TestContractInvokePanicRecovered` | 工具 panic | panic 不逃逸 | `error_code=tool_panic`，outcome=error，content 含 panic 值 |
| `TestContractInvokeUnknownTool` | 未注册工具名 | — | `error_code=unknown_tool`，outcome=error，不 panic |
| `TestContractRegisterEmptyParametersDefaults` | Parameters=nil | Spec 参数为 `{"type":"object"}` | 无参工具可直接 Invoke |
| `TestContractTruncateUTF8` | 多字节 UTF-8 边界 | 不切断 rune | 0/超长边界安全 |

## session（`internal/session`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestContractCreateNilRepository` | repo=nil | — | 明确失败，不 panic |
| `TestContractCreateIDGeneratorFailure` | ID 生成器报错 | — | 原样透传生成器错误 |
| `TestContractCreateValidationTable` | provider/model/workspace 缺失或空白 | — | `ErrInvalidArgument` |
| `TestContractGetValidationAndNotFound` | 空 id / 不存在 id | — | `ErrInvalidArgument` / `ErrSessionNotFound` |
| `TestContractSetStatusTransitionTable` | idle/running/paused/failed/completed/cancelled 组合 | 合法迁移落库 | 终态 `ErrSessionTerminal`；failed→completed `ErrInvalidTransition`；未知状态 `ErrInvalidStatus` |
| `TestContractSetStatusNotFound` | 不存在会话 | — | `ErrSessionNotFound` |
| `TestContractEnqueueTurnErrors` | 空输入 / 不存在会话 | — | `ErrInvalidArgument` / `ErrSessionNotFound` |
| `TestContractFinishTurnRejectsNonTerminal` | queued/running/未知 turn 状态 | — | `ErrInvalidTurnStatus` |
| `TestContractAppendMessageValidation` | 空 session / 非法 role / 正常消息 | 自动生成 id、UTC 时间、seq | 参数错误 `ErrInvalidArgument` |
| `TestContractCancelQueuedDefaultReason` | reason="" | 取消计数 | 默认 reason=`cancelled` |
| `TestContractListClampsLimits` | limit=0 / 超上限 | 传给 repo 的 limit=50/200 | 无 |
| `TestContractContextNotFound` | 不存在会话 | — | `ErrSessionNotFound` |
| `TestContractRepositoryErrorsPropagate` | repo 读失败 | — | manager 不吞错，原样透传 |
| `TestContractSyntheticID` | 缺失 message/call id | 确定性 synth id | 无 |
| `TestContractTurnStatusVocabulary` | 6 个 turn 状态 | 字符串稳定 | 仅 4 个终态 |
| `TestContractEnqueueTurnRejectsTerminalSession` | completed/cancelled/failed 会话 | — | `ErrSessionTerminal` |
| `TestContractRecoverInterruptedReport` | running turn + 模拟重启 | 返回 interrupted 计数，会话回到 idle | 二次恢复为 no-op（可重试） |

## store（`internal/store`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestContractInsertTurnRejectsTerminalSession` | terminal 会话 / 不存在会话 | — | `ErrSessionTerminal` / `ErrNotFound` |
| `TestContractFinishTurnStateSentinels` | 不存在 turn / 已终结 turn | — | `ErrNotFound` / `ErrTurnNotRunning` |
| `TestContractClaimTurnOrderAndRunningExclusion` | 多个 queued turn、已有 running turn | 按 seq 认领并原子写入 user message；running 期间不再认领 | finish 后释放下一条（恢复路径） |

## engine 超时与恢复（`internal/engine`）

| 用例 | 输入 | 输出 | 错误约定 |
| --- | --- | --- | --- |
| `TestToolTimeoutDoesNotWedgeSession` | 阻塞工具 + `DefaultToolTimeout` | turn 记录 timeout 工具结果并继续完成；后续 turn 正常 | `tool.finished.error_code=timeout` |
| `TestProviderTimeoutTurnFailsAndRecovers` | provider 首次返回 `context.DeadlineExceeded` | turn 失败且 `error_code=timeout`，会话回 idle；下一次 turn 成功 | 超时后会话可继续使用 |
