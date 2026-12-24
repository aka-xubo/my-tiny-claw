package feishu

import (
	"context"
	"fmt"
	cctx "github.com/aka-xubo/my-tiny-claw/internal/context"
	"github.com/aka-xubo/my-tiny-claw/internal/engine"
	"github.com/aka-xubo/my-tiny-claw/internal/schema"
	"github.com/aka-xubo/my-tiny-claw/internal/tools"
	lark "github.com/larksuite/oapi-sdk-go/v3"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type approvalProvider struct {
	task     string
	reporter *FeishuReporter
	result   chan bool
}

func (p *approvalProvider) Generate(ctx context.Context, msgs []schema.Message, _ []schema.ToolDefinition) (*schema.Message, error) {
	last := msgs[len(msgs)-1]
	if last.Content == "first" {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		allowed, _ := GlobalApprovalMgr.WaitForApproval(ctx, p.task, "tool", "{}", p.reporter)
		p.result <- allowed
	}
	return &schema.Message{Role: schema.RoleAssistant, Content: "done " + last.Content}, nil
}

type recordingClient struct{ notice, queued chan struct{} }

func (c recordingClient) Do(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	if strings.Contains(string(body), "高危操作审批请求") {
		close(c.notice)
	}
	if strings.Contains(string(body), "本条消息已排队") {
		close(c.queued)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":0,"tenant_access_token":"test","expire":7200}`)), Request: r}, nil
}

func TestQueuedMessageWaitsWhileApprovalBypassesRunLock(t *testing.T) {
	for _, decision := range []string{"approve", "reject"} {
		t.Run(decision, func(t *testing.T) {
			work := t.TempDir()
			chat := fmt.Sprintf("%s-%d", decision, time.Now().UnixNano())
			httpClient := recordingClient{make(chan struct{}), make(chan struct{})}
			client := lark.NewClient("app", "secret", lark.WithHttpClient(httpClient))
			p := &approvalProvider{task: chat, reporter: &FeishuReporter{client: client, chatId: chat}, result: make(chan bool, 1)}
			eng, err := engine.NewAgentEngine(p, tools.NewRegistry(), false, false, 16_000)
			if err != nil {
				t.Fatal(err)
			}
			b := &FeishuBot{client: client, engine: eng, workDir: work}
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatal("等待飞书事件超时")
				}
			}
			first, second := make(chan struct{}), make(chan struct{})
			go func() { b.handleAgentRun(chat, "first"); close(first) }()
			wait(httpClient.notice)
			go func() { b.handleAgentRun(chat, "second"); close(second) }()
			wait(httpClient.queued)
			sess := cctx.GlobalSessionMgr.GetOrCreate("feishu:"+chat, work)
			if got := sess.Snapshot(); len(got) != 1 || got[0].Content != "first" {
				t.Fatal(got)
			}
			b.handleMessage(chat, decision+" "+chat)
			wait(first)
			wait(second)
			if allowed := <-p.result; allowed != (decision == "approve") {
				t.Fatal(allowed)
			}
			got := sess.Snapshot()
			if len(got) != 4 || got[1].Content != "done first" || got[2].Content != "second" || got[3].Content != "done second" {
				t.Fatal(got)
			}
		})
	}
}
