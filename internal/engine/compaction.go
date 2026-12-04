package engine

import (
	"context"
	"log"

	cctx "github.com/aka-xubo/my-tiny-claw/internal/context"
	"github.com/aka-xubo/my-tiny-claw/internal/observability"
	"github.com/aka-xubo/my-tiny-claw/internal/schema"
)

func (e *AgentEngine) Compact(ctx context.Context, session *cctx.Session, reporter Reporter) error {
	session.LockRun()
	defer session.UnlockRun()
	return e.compactLocked(ctx, session, reporter)
}

func (e *AgentEngine) compactLocked(ctx context.Context, session *cctx.Session, reporter Reporter) error {
	system := cctx.NewPromptComposerWithSandbox(session.WorkDir, e.PlanMode, e.SandboxDescription).Build()
	defs := e.registry.GetAvailableTools()
	_, err := e.compact(ctx, session, system, defs, reporter, "manual", "Agent", session.ContextTokens(system, defs))
	return err
}

func (e *AgentEngine) maybeCompact(ctx context.Context, session *cctx.Session, system schema.Message, defs []schema.ToolDefinition, reporter Reporter, source string) (int, error) {
	tokens := session.ContextTokens(system, defs)
	limit := e.ContextWindow * 90 / 100
	if tokens < limit {
		return tokens, ctx.Err()
	}
	after, err := e.compact(ctx, session, system, defs, reporter, "auto", source, tokens)
	if err != nil {
		return tokens, err
	}
	return after, nil
}

func (e *AgentEngine) compact(ctx context.Context, session *cctx.Session, system schema.Message, defs []schema.ToolDefinition, reporter Reporter, trigger, source string, before int) (int, error) {
	ctx, span := observability.StartSpan(ctx, "Context.Compact")
	defer span.EndSpan()
	snapshot := session.Snapshot()
	result, err := cctx.Summarize(ctx, e.provider, system, defs, snapshot)
	after := before
	span.AddAttribute("trigger", trigger)
	span.AddAttribute("tokens_before", before)
	span.AddAttribute("dropped_groups_on_overflow", result.DroppedGroups)
	span.AddAttribute("cached_tokens", result.CachedTokens)
	if err != nil {
		span.AddAttribute("error", err.Error())
		if len(result.UnexpectedTools) > 0 {
			span.AddAttribute("unexpected_tool_calls", result.UnexpectedTools)
		}
		log.Printf("[Context.Compact] %v", err)
	} else {
		session.ReplaceHistory(len(snapshot), result.History)
		after = session.ContextTokens(system, defs)
		span.AddAttribute("tokens_after_estimate", after)
		retainedUsers := 0
		for _, m := range result.History {
			if m.Role == schema.RoleUser && m.ToolCallID == "" && m.Kind == "" {
				retainedUsers++
			}
		}
		span.AddAttribute("retained_user_msgs", retainedUsers)
		span.AddAttribute("summary_bytes", result.SummaryBytes)
	}
	if r, ok := reporter.(NamedCompactionReporter); ok {
		r.OnCompactionFrom(ctx, source, before, after, err)
	} else if r, ok := reporter.(CompactionReporter); ok {
		r.OnCompaction(ctx, before, after, err)
	}
	return after, err
}

func (e *AgentEngine) requestMessages(system schema.Message, history []schema.Message, thinking *schema.Message) []schema.Message {
	msgs := append([]schema.Message{system}, history...)
	if thinking != nil {
		msgs = append(msgs, *thinking)
	}
	return msgs
}

func toolHistoryContent(output string) string {
	return cctx.TruncateMiddle(output, cctx.ToolOutputMaxBytes)
}
