package context

import (
	"testing"

	"github.com/aka-xubo/my-tiny-claw/internal/schema"
)

func TestSessionContextTokensAreEstimatedFromCurrentHistory(t *testing.T) {
	s := NewSession("s", "")
	sys := schema.Message{Role: schema.RoleSystem, Content: "系统"}
	defs := []schema.ToolDefinition{{Name: "read"}}
	s.Append(schema.Message{Role: schema.RoleUser, Content: "abc"})
	want := EstimateTokens(sys) + EstimateTools(defs) + EstimateTokens(s.Snapshot()[0])
	if got := s.ContextTokens(sys, defs); got != want {
		t.Fatalf("tokens=%d want=%d", got, want)
	}
	s.Append(schema.Message{Role: schema.RoleUser, Content: "附加"})
	want = EstimateTokens(sys) + EstimateTools(defs) + estimateHistory(s.Snapshot())
	if got := s.ContextTokens(sys, defs); got != want {
		t.Fatalf("tokens=%d want=%d", got, want)
	}

	snapshot := s.Snapshot()
	snapshot[0].Content = "副本"
	if s.Snapshot()[0].Content != "abc" {
		t.Fatal("快照修改了历史")
	}
	s.ReplaceHistory(len(snapshot), []schema.Message{{Role: schema.RoleUser, Content: "摘要后的消息"}})
	if got := s.Snapshot(); len(got) != 1 || got[0].Content != "摘要后的消息" {
		t.Fatal(got)
	}
}
