# 上下文压缩设计

## 1. 目标

长时间运行的 Agent 会不断追加 assistant 消息和工具结果。上下文达到模型窗口的 90% 时，系统使用模型生成交接摘要，把历史缩短后继续执行任务。

本期只维护进程内的当前工作历史，不保存被替换掉的原始消息。

## 2. 两个概念

`Session.history` 是唯一的工作历史，也是下一次请求的历史来源。系统消息和工具定义不放入 Session，每次提交模型时单独传入。

模型请求使用的消息由以下内容组成：

```text
system message + 工具定义 + Session.history + 可选的 Thinking
```

请求数组只是一次调用的临时拼接结果，不作为第二份长期上下文维护。

## 3. 上下文判断

每次准备调用模型前，直接估算：

```text
EstimateTokens(system) + EstimateTools(tools) + estimateHistory(Session.history)
```

估算达到 `ContextWindow * 90 / 100` 时进行摘要。账单里的 `Usage` 由 `CostTracker` 独立统计，不参与这个判断。

## 4. 摘要流程

```mermaid
flowchart TD
    A[调用方收到用户消息] --> B[Session.Append 用户消息]
    B --> C[调用 AgentEngine.Run 或 RunLocked]
    C --> D[获取 Session 执行锁，构造 system prompt]
    D --> E[进入一轮模型请求]
    E --> F[直接估算 system + tools + 当前 history]
    F --> G{是否达到模型窗口 90%}
    G -- 否 --> H[直接调用模型]
    G -- 是 --> I[复制当前 history，发起摘要请求]
    I --> J{摘要请求结果}
    J -- 成功 --> K[BuildCompactedHistory]
    K --> L[ReplaceHistory，替换 Session.history]
    L --> E
    J -- 上下文超长 --> M[从摘要请求副本删除一组最老可删除消息]
    M --> N{还有可裁剪消息吗}
    N -- 是 --> I
    N -- 否 --> O[保留原 history，本次 Run 返回超窗错误]
    J -- 其他错误 --> P{是否已经重试过}
    P -- 否 --> I
    P -- 是 --> Q[保留原 history，本次 Run 返回错误]
    H --> R{模型是否返回工具调用}
    R -- 否 --> S[追加 assistant 回复，结束本次 Run]
    R -- 是 --> T[执行工具并追加 assistant 调用和工具结果]
    T --> E
```

Thinking 和 Action 都是独立的模型请求。每个请求都从当前 `Session.history` 重新估算。Thinking 的临时输出只拼入对应的 Action 请求，不写入 `Session.history`。

摘要请求的消息顺序为：

```text
system + 当前请求历史 + CompactPrompt
```

工具定义继续传给摘要模型。`CompactPrompt` 明确要求只输出纯文本摘要，不调用工具。摘要响应带工具调用或返回空文本都视为失败。

摘要成功后，`BuildCompactedHistory` 生成新的历史：

- 从历史中保留真实用户消息，排除工具结果、提醒消息和旧摘要。
- 按 20,000 token 的用户消息预算从新到旧保留用户消息，超预算消息在 UTF-8 字符边界截短。
- 保留最近一组完整的 assistant 工具调用及对应结果。
- 在末尾追加一条 `MessageKindCompactionSummary` 摘要消息。

下一轮继续在这份新历史上追加 assistant 回复和工具结果。

## 5. 摘要请求过长时的处理

摘要请求可能因为 `system + tools + history + CompactPrompt` 本身过长而失败。此时只复制摘要请求使用的历史，按消息组删除最老的可删除组后重试。首条真实用户消息、末条真实用户消息和最近一组完整工具调用及结果受保护。

这类裁剪只服务于摘要请求。摘要成功后，替换历史以最终摘要请求副本为基础。摘要请求副本全部不可裁剪时，返回上下文超窗错误，原 `Session.history` 保持不变。

摘要遇到其他错误时，使用同一份请求重试一次。第二次失败返回原错误。上下文超窗错误优先走消息组裁剪规则，不走普通错误重试。

## 6. 主 Agent 与子 Agent

主 Agent 在每轮 Thinking 和 Action 前都经过同一个 `maybeCompact` 检查。Thinking 和 Action 直接使用当前历史，不再做硬上限裁剪，也不在 Provider 超窗后额外重试。

`RunSub` 创建局部 `subHistory`，使用相同的摘要 prompt、摘要请求裁剪和 `BuildCompactedHistory`。摘要结果只写回局部历史，子任务结束后销毁。摘要提示仍然要求子 Agent 不调用工具，工具调用约束由原有提示词继续承担。

## 7. 错误行为

- 摘要成功后才替换 Session。摘要失败不会破坏原历史。
- 摘要失败会让本次 Run 结束并返回错误。
- 普通 Thinking 或 Action 请求返回 Provider 错误时，本阶段直接结束并返回错误。
- 工具结果写入历史前限制为 `ToolOutputMaxBytes`，避免单次工具输出挤满后续请求。

## 8. 并发与账单

同一个 Session 通过执行锁串行运行。`Append`、`Snapshot` 和 `ReplaceHistory` 使用 Session 内部读写锁。

`CostTracker` 对摘要、Thinking、Action 和子 Agent 请求分别累计 Prompt、Completion、Cached Tokens 与费用。累计费用和 Usage 日志不作为 Session 上下文估算的基准。

## 9. 后续持久化

后续加入 Session 持久化日志后，恢复出的当前工作历史仍按同一套 90% 阈值判断。持久化日志用于恢复历史，摘要逻辑继续只处理当前工作历史。
