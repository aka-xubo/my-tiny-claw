package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	cctx "github.com/aka-xubo/my-tiny-claw/internal/context"
	"github.com/aka-xubo/my-tiny-claw/internal/observability"
	"github.com/aka-xubo/my-tiny-claw/internal/schema"
	"github.com/aka-xubo/my-tiny-claw/internal/tools"
)

type testGenerate func([]schema.Message, []schema.ToolDefinition) (*schema.Message, error)

func (p testGenerate) Generate(_ context.Context, msgs []schema.Message, defs []schema.ToolDefinition) (*schema.Message, error) {
	return p(msgs, defs)
}

type resultRegistry struct {
	tools.Registry
	name, output string
	executions   int
	failed       bool
}

func (r *resultRegistry) GetAvailableTools() []schema.ToolDefinition {
	return []schema.ToolDefinition{{Name: r.name}}
}
func (r *resultRegistry) Execute(_ context.Context, call schema.ToolCall) schema.ToolResult {
	r.executions++
	return schema.ToolResult{ToolCallID: call.ID, Output: r.output, IsError: r.failed}
}

func TestThinkingUsesCompleteHistory(t *testing.T) {
	s := cctx.NewSession("s", t.TempDir())
	reg := &resultRegistry{name: "read"}
	sys := cctx.NewPromptComposer(s.WorkDir, false).Build()
	old := strings.Repeat("a", 3000)
	thought := strings.Repeat("思", 500)
	s.Append(schema.Message{Role: schema.RoleAssistant, Content: old}, schema.Message{Role: schema.RoleUser, Content: "最新"})
	tokens := s.ContextTokens(sys, reg.GetAvailableTools())
	p := testGenerate(func(msgs []schema.Message, defs []schema.ToolDefinition) (*schema.Message, error) {
		if defs == nil {
			if len(msgs) != 3 || msgs[1].Content != old {
				t.Fatal("Thinking 缺少历史")
			}
			return &schema.Message{Role: schema.RoleAssistant, Content: thought}, nil
		}
		if len(msgs) != 4 || msgs[1].Content != old || msgs[2].Content != "最新" || msgs[3].Content != thought {
			t.Fatal("Action 未使用完整历史")
		}
		return &schema.Message{Content: "完成", Usage: &schema.Usage{PromptTokens: 43}}, nil
	})
	eng, err := NewAgentEngine(observability.NewCostTracker(p, "m", s), reg, false, true, tokens*12/10)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Run(context.Background(), s, nil); err != nil {
		t.Fatal(err)
	}
	hist := s.Snapshot()
	if hist[0].Content != old || s.TotalPromptTokens != 43 || s.ContextTokens(sys, reg.GetAvailableTools()) != tokens+cctx.EstimateTokens(hist[2]) {
		t.Fatal("裁剪后的 Usage 或历史错误")
	}
}

func TestCanceledSummaryPreservesHistory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := testGenerate(func([]schema.Message, []schema.ToolDefinition) (*schema.Message, error) {
		cancel()
		return &schema.Message{Content: "过期摘要"}, nil
	})
	eng, err := NewAgentEngine(p, tools.NewRegistry(), false, false, 1)
	if err != nil {
		t.Fatal(err)
	}
	s := cctx.NewSession("s", t.TempDir())
	s.Append(schema.Message{Role: schema.RoleUser, Content: "原文"})
	if err := eng.Run(ctx, s, nil); !errors.Is(err, context.Canceled) || len(s.Snapshot()) != 1 {
		t.Fatal(err, s.Snapshot())
	}
	if _, err := NewAgentEngine(p, tools.NewRegistry(), false, false, 0); err == nil {
		t.Fatal("应拒绝零窗口")
	}
}

func TestReminderStateSurvivesRunAndIsSessionScoped(t *testing.T) {
	failed := &resultRegistry{name: "read", output: "失败", failed: true}
	callCount := 0
	p := testGenerate(func(msgs []schema.Message, _ []schema.ToolDefinition) (*schema.Message, error) {
		callCount++
		if callCount%2 == 1 {
			return &schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{{ID: "same", Name: "read"}}}, nil
		}
		return &schema.Message{Role: schema.RoleAssistant, Content: "继续"}, nil
	})
	eng, err := NewAgentEngine(p, failed, false, false, 100_000)
	if err != nil {
		t.Fatal(err)
	}
	first := cctx.NewSession("first", t.TempDir())
	second := cctx.NewSession("second", t.TempDir())
	for i := 0; i < 3; i++ {
		if err := eng.Run(context.Background(), first, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !hasReminder(first.Snapshot()) {
		t.Fatal("跨 Run 未触发提醒")
	}
	if hasReminder(second.Snapshot()) {
		t.Fatal("不同 Session 不应共享提醒状态")
	}
}

func hasReminder(history []schema.Message) bool {
	for _, message := range history {
		if message.Kind == schema.MessageKindReminder {
			return true
		}
	}
	return false
}
