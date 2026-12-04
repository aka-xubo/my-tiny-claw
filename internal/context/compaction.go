package context

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aka-xubo/my-tiny-claw/internal/provider"
	"github.com/aka-xubo/my-tiny-claw/internal/schema"
)

const CompactPrompt = "请执行上下文压缩，为接手任务的模型写一份简洁的交接摘要。包括任务目标、当前进展和关键决策、约束和用户偏好、待办步骤、关键文件、命令和数据来源。列出仍在使用的技能及其约束。只输出纯文本摘要，不要调用任何工具。"
const summaryPrefix = "以下为此前工作的交接摘要。结合保留的用户需求继续执行。如果接下来的工作依赖已加载的技能，请先重新读取技能正文。\n"
const userTokenBudget = 20_000

var ErrSummaryHasToolCalls = errors.New("摘要响应包含工具调用")

func EstimateTokens(m schema.Message) int {
	n := len(m.Content)
	for _, c := range m.ToolCalls {
		n += len(c.Name) + len(c.Arguments)
	}
	return (n + 2) / 3
}

func serializedTools(tools []schema.ToolDefinition) string {
	if len(tools) == 0 {
		return ""
	}
	b, _ := json.Marshal(tools)
	return string(b)
}

func EstimateTools(tools []schema.ToolDefinition) int {
	return (len(serializedTools(tools)) + 2) / 3
}

func estimateHistory(history []schema.Message) int {
	n := 0
	for _, m := range history {
		n += EstimateTokens(m)
	}
	return n
}

func isUser(m schema.Message) bool {
	return m.Role == schema.RoleUser && m.Kind == "" && m.ToolCallID == ""
}

// latestToolGroupBounds locates the newest complete assistant tool call and its
// contiguous results. Keeping the whole group preserves the provider's call
// and result relationship after compaction.
func latestToolGroupBounds(history []schema.Message) (int, int) {
	for i := len(history) - 1; i >= 0; i-- {
		message := history[i]
		if message.Role != schema.RoleAssistant || len(message.ToolCalls) == 0 {
			continue
		}
		end := i + 1
		for end < len(history) && history[end].Role == schema.RoleUser && history[end].ToolCallID != "" {
			end++
		}
		if end-i-1 != len(message.ToolCalls) {
			continue
		}
		pending := make(map[string]bool, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			if call.ID != "" {
				pending[call.ID] = true
			}
		}
		if len(pending) != len(message.ToolCalls) {
			continue
		}
		for _, result := range history[i+1 : end] {
			delete(pending, result.ToolCallID)
		}
		if len(pending) == 0 {
			return i, end
		}
	}
	return -1, -1
}

func BuildCompactedHistory(history []schema.Message, summary string) []schema.Message {
	groupStart, groupEnd := latestToolGroupBounds(history)
	var compacted []schema.Message
	remaining := userTokenBudget
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if i >= groupStart && i < groupEnd {
			compacted = append(compacted, m)
		} else if remaining > 0 && isUser(m) {
			size := EstimateTokens(m)
			if size > remaining {
				m.Content = TruncateHead(m.Content, remaining*3)
			}
			compacted = append(compacted, m)
			remaining -= size
		}
	}
	slices.Reverse(compacted)
	return append(compacted, schema.Message{Role: schema.RoleUser, Kind: schema.MessageKindCompactionSummary, Content: summaryPrefix + summary})
}

// trimSummaryRequestHistory 删除摘要请求副本中最老的一组可删除消息。
// Session.history 保持不变，只有摘要请求会使用裁剪后的副本。
func trimSummaryRequestHistory(history []schema.Message) ([]schema.Message, int) {
	lastUser := -1
	firstUser := -1
	latestToolGroup, _ := latestToolGroupBounds(history)
	for i := len(history) - 1; i >= 0; i-- {
		if isUser(history[i]) {
			if lastUser < 0 {
				lastUser = i
			}
		}

	}
	for i := range history {
		if isUser(history[i]) {
			firstUser = i
			break
		}
	}
	kept := make([]schema.Message, 0, len(history))
	dropped := 0
	for i := 0; i < len(history); {
		if dropped > 0 {
			kept = append(kept, history[i:]...)
			break
		}
		end := i + 1
		if len(history[i].ToolCalls) > 0 {
			for end < len(history) && history[end].ToolCallID != "" {
				end++
			}
		}
		protectLatestToolGroup := i == latestToolGroup
		protectFirstUser := i == firstUser
		if i == lastUser || protectFirstUser || protectLatestToolGroup {
			kept = append(kept, history[i:end]...)
		} else {
			dropped++
		}
		i = end
	}
	return kept, dropped
}

type SummaryResult struct {
	History         []schema.Message
	DroppedGroups   int
	CachedTokens    int
	UnexpectedTools []string
	SummaryBytes    int
}

func Summarize(ctx context.Context, p provider.LLMProvider, system schema.Message, tools []schema.ToolDefinition, history []schema.Message) (result SummaryResult, err error) {
	if len(history) == 0 {
		return result, errors.New("当前会话没有可压缩的历史消息")
	}
	requestHistory := slices.Clone(history)
	nonOverflowRetries := 0
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		msgs := append([]schema.Message{system}, requestHistory...)
		msgs = append(msgs, schema.Message{Role: schema.RoleUser, Content: CompactPrompt})
		resp, err := p.Generate(ctx, msgs, tools)
		if errors.Is(err, provider.ErrContextWindowExceeded) {
			var dropped int
			requestHistory, dropped = trimSummaryRequestHistory(requestHistory)
			if dropped > 0 {
				result.DroppedGroups += dropped
				nonOverflowRetries = 0
				continue
			}
			return result, err
		}
		if err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			if nonOverflowRetries == 0 {
				nonOverflowRetries++
				continue
			}
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if resp.Usage != nil {
			result.CachedTokens = resp.Usage.CachedTokens
		}
		if len(resp.ToolCalls) > 0 {
			names := make([]string, 0, len(resp.ToolCalls))
			for _, c := range resp.ToolCalls {
				names = append(names, c.Name)
			}
			result.UnexpectedTools = names
			err = fmt.Errorf("%w: %s", ErrSummaryHasToolCalls, strings.Join(names, ", "))
			if nonOverflowRetries == 0 {
				nonOverflowRetries++
				continue
			}
			return result, err
		}
		summary := strings.TrimSpace(resp.Content)
		if summary == "" {
			err = errors.New("模型返回空摘要")
			if nonOverflowRetries == 0 {
				nonOverflowRetries++
				continue
			}
			return result, err
		}
		result.UnexpectedTools = nil
		result.SummaryBytes = len(summary)
		result.History = BuildCompactedHistory(requestHistory, summary)
		return result, nil
	}
}
