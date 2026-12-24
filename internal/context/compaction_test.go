package context

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aka-xubo/my-tiny-claw/internal/provider"
	"github.com/aka-xubo/my-tiny-claw/internal/schema"
)

type summaryProvider func([]schema.Message, []schema.ToolDefinition) (*schema.Message, error)

func (p summaryProvider) Generate(_ context.Context, msgs []schema.Message, defs []schema.ToolDefinition) (*schema.Message, error) {
	return p(msgs, defs)
}

func TestBuildCompactedHistory(t *testing.T) {
	old := strings.Repeat("甲🙂", 12000)
	history := []schema.Message{
		{Role: schema.RoleUser, Content: "过早"},
		{Role: schema.RoleUser, Content: old},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "r"}}},
		{Role: schema.RoleUser, Kind: schema.MessageKindSkillBody, ToolCallID: "r"},
		{Role: schema.RoleUser, Kind: schema.MessageKindReminder},
		{Role: schema.RoleUser, Kind: schema.MessageKindCompactionSummary},
		{Role: schema.RoleUser, Content: "最新需求"},
	}
	got := BuildCompactedHistory(history, "新摘要")
	if len(got) != 5 || !strings.HasPrefix(got[0].Content, "甲🙂") || !utf8.ValidString(got[0].Content) || (EstimateTokens(got[0])+EstimateTokens(got[3])) > userTokenBudget || got[3].Content != "最新需求" || !reflect.DeepEqual(got[1:3], history[2:4]) || got[4].Kind != schema.MessageKindCompactionSummary || !strings.HasSuffix(got[4].Content, "新摘要") {
		t.Fatal("用户消息预算、顺序或摘要错误")
	}
}

func TestBuildCompactedHistoryKeepsOnlyLatestCompleteToolGroup(t *testing.T) {
	history := []schema.Message{
		{Role: schema.RoleUser, Content: "需求"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "old", Name: "read"}}},
		{Role: schema.RoleUser, ToolCallID: "old", Content: "旧结果"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "new-a", Name: "read"}, {ID: "new-b", Name: "bash"}}},
		{Role: schema.RoleUser, ToolCallID: "new-a", Content: "新结果 A"},
		{Role: schema.RoleUser, ToolCallID: "new-b", Content: "新结果 B"},
	}
	// 后续一组虽然结果数相同，但重复的结果 ID 无法配齐两个调用。
	history = append(history,
		schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "x"}, {ID: "y"}}},
		schema.Message{Role: schema.RoleUser, ToolCallID: "x"},
		schema.Message{Role: schema.RoleUser, ToolCallID: "x"})
	got := BuildCompactedHistory(history, "摘要")
	if len(got) != 5 || got[0].Content != "需求" || len(got[1].ToolCalls) != 2 || got[2].ToolCallID != "new-a" || got[3].ToolCallID != "new-b" || got[4].Kind != schema.MessageKindCompactionSummary {
		t.Fatalf("最新工具组没有完整保留: %+v", got)
	}
}

func TestSummaryOverflowRetriesOnCompleteGroups(t *testing.T) {
	sys := schema.Message{Role: schema.RoleSystem, Content: "system"}
	defs := []schema.ToolDefinition{{Name: "读"}}
	history := []schema.Message{
		{Role: schema.RoleUser, Content: "old"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: schema.RoleUser, ToolCallID: "a"},
		{Role: schema.RoleUser, ToolCallID: "b"},
		{Role: schema.RoleUser, Content: "latest"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "latest-call"}}},
		{Role: schema.RoleUser, ToolCallID: "latest-call", Content: "新结果"},
	}
	calls := 0
	p := summaryProvider(func(msgs []schema.Message, tools []schema.ToolDefinition) (*schema.Message, error) {
		wantHistory := history
		if calls == 1 {
			wantHistory = append([]schema.Message{history[0]}, history[4:]...)
		}
		if msgs[0].Content != sys.Content || msgs[len(msgs)-1].Content != CompactPrompt || !reflect.DeepEqual(tools, defs) || !reflect.DeepEqual(msgs[1:len(msgs)-1], wantHistory) {
			t.Fatalf("摘要请求 %d 错误: %+v", calls, msgs)
		}
		calls++
		if calls == 1 {
			return nil, provider.ErrContextWindowExceeded
		}
		return &schema.Message{Content: "交接", Usage: &schema.Usage{CachedTokens: 42}}, nil
	})
	result, err := Summarize(context.Background(), p, sys, defs, history)
	if err != nil || calls != 2 || result.DroppedGroups != 1 || result.CachedTokens != 42 || len(result.History) != 5 || !reflect.DeepEqual(result.History[2:4], history[5:]) || result.History[0].Content != "old" || result.History[1].Content != "latest" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestSummaryFailuresLeaveHistoryAlone(t *testing.T) {
	for _, tc := range []struct {
		name              string
		msg               *schema.Message
		providerErr, want error
	}{
		{"overflow", nil, provider.ErrContextWindowExceeded, provider.ErrContextWindowExceeded},
		{"empty", &schema.Message{Content: "  "}, nil, nil},
		{"tool", &schema.Message{Content: "有内容", ToolCalls: []schema.ToolCall{{Name: "bash"}}}, nil, ErrSummaryHasToolCalls},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p := summaryProvider(func([]schema.Message, []schema.ToolDefinition) (*schema.Message, error) {
				calls++
				return tc.msg, tc.providerErr
			})
			history := []schema.Message{{Role: schema.RoleUser, Content: "唯一用户消息"}}
			res, err := Summarize(context.Background(), p, schema.Message{}, nil, history)
			wantCalls := 2
			if errors.Is(tc.providerErr, provider.ErrContextWindowExceeded) {
				wantCalls = 1
			}
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || calls != wantCalls || len(res.History) != 0 || history[0].Content != "唯一用户消息" {
				t.Fatalf("result=%+v err=%v calls=%d", res, err, calls)
			}
		})
	}
}
