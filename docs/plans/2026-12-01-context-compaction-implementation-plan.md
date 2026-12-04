# 上下文压缩实现计划

本文记录本期已经落地的进程内上下文压缩方案。本期只维护一份工作历史，不做 Session 持久化、重启恢复或 rollout 日志。

## 已确认的规则

- `Session.history` 是当前唯一的工作历史。系统消息和工具定义每次请求时单独传给模型。
- 每次准备调用模型前，按 `system + tools + Session.history` 直接估算上下文大小。
- 估算达到模型窗口的 90% 时，调用摘要模型。摘要成功后用摘要结果替换历史，并重新检查。
- 摘要失败时保留原历史，本次 Run 结束并返回错误。
- 摘要请求如果因为上下文过长失败，复制请求历史并按消息组删除最老的可删除消息后重试。首条和末条真实用户消息、最近一组完整工具调用及结果会保护。裁剪只影响摘要请求副本。
- 摘要请求遇到其他错误时，使用同一份请求重试一次。第二次仍失败才结束本次 Run。
- 普通 Thinking 和 Action 请求不做请求副本裁剪，也不做 Provider 超窗后的额外重试。Provider 返回超窗错误时，本阶段直接失败。
- 摘要成功后的历史保留真实用户消息、最近一组完整工具调用及结果，以及最新摘要。旧摘要、旧 assistant 回复和更早工具结果不再保留。
- 摘要 prompt 继续要求模型只输出纯文本，不调用工具，不增加 `tool_choice` 或新的 Provider 接口。
- 主 Agent 和 `RunSub` 使用同一套摘要逻辑。主 Agent 写回 `Session.history`，子 Agent 写回局部 `subHistory`。
- 账单由 `CostTracker` 按每次 Provider 调用单独统计。账单 Usage 不参与上下文大小判断。

## 请求流程

```mermaid
flowchart TD
    A[调用方收到用户消息] --> B[Session.Append 用户消息]
    B --> C[调用 AgentEngine.Run 或 RunLocked]
    C --> D[获取 Session 执行锁，构造 system prompt]
    D --> E[准备 Thinking 或 Action 请求]
    E --> F[估算 system + tools + 当前 history]
    F --> G{是否达到 90%}
    G -- 否 --> H[直接调用当前阶段模型]
    G -- 是 --> I[复制 history，调用摘要模型]
    I --> J{摘要结果}
    J -- 成功 --> K[保留用户消息、最近完整工具组和最新摘要]
    K --> L[ReplaceHistory]
    L --> E
    J -- 上下文超长 --> M[裁剪摘要请求副本的一组最老消息]
    M --> N{还能裁剪吗}
    N -- 是 --> I
    N -- 否 --> O[原 history 保留，Run 返回超窗错误]
    J -- 其他错误 --> P{同一请求已重试吗}
    P -- 否 --> I
    P -- 是 --> Q[原 history 保留，Run 返回错误]
    H --> R{是否有工具调用}
    R -- 否 --> S[追加 assistant 回复并结束]
    R -- 是 --> T[执行工具，追加 assistant 调用和工具结果]
    T --> E
```

一次 Turn 中新增的 assistant 消息和工具结果继续追加到同一份 `Session.history`。下一次请求再次从这份历史直接估算。

## 代码职责

### `internal/context/session.go`

- `Append`、`Snapshot`、`ReplaceHistory` 管理当前工作历史。
- `ContextTokens` 每次直接计算 `EstimateTokens(system) + EstimateTools(tools) + estimateHistory(history)`。
- `RecordUsage` 只累计账单，不参与上下文估算。
- `LockRun`、`TryLockRun`、`UnlockRun` 保证同一 Session 的 Run 串行执行。

### `internal/context/compaction.go`

- `EstimateTokens` 和 `EstimateTools` 使用字节数除以 3 的近似算法。
- `Summarize` 发送 `system + tools + history + CompactPrompt`。
- 摘要请求超窗时调用摘要请求裁剪算法，每次删除一组消息并重试。
- 其他摘要错误使用同一请求重试一次。
- `BuildCompactedHistory` 保留用户消息、最近完整工具组和最新摘要。

### `internal/engine/compaction.go`

- `maybeCompact` 每次被调用都重新判断 90% 阈值。
- 摘要错误直接返回，不吞掉错误，也不设置“一次 Run 只能摘要一次”的状态。
- `requestMessages` 只负责拼接 system、history 和可选 Thinking，不做裁剪。

### `internal/engine/loop.go`

- 主 Agent 和 `RunSub` 每轮调用 `maybeCompact`。
- Thinking、Action 和子 Agent 请求直接使用当前历史。
- Provider 超窗或其他模型错误直接返回对应阶段错误。
- 工具结果写入历史前统一限制为 `ToolOutputMaxBytes`，并保留最近工具组完整性。

## 测试重点

- Session 上下文估算始终来自当前 history，不读取 Provider Usage 基准。
- 摘要成功后历史被替换，最近完整工具调用和结果仍存在。
- 摘要超窗会按消息组裁剪摘要请求并重试，原 history 不被修改。
- 摘要遇到普通错误会使用同一请求重试一次。
- 摘要连续失败时 Run 返回错误，原 history 保留。
- 普通 Action 超窗直接返回错误，不再做额外裁剪重试。
- RunSub 与主 Agent 使用相同摘要 prompt 和历史构建规则。

## 后续扩展

未来如果加入 Session 持久化日志，仍从持久化后的当前工作历史判断是否达到 90% 阈值。持久化不会改变本期摘要和裁剪职责。
