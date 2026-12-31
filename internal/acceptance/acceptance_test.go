package acceptance

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shichao402/Dec/internal/agent"
	"github.com/shichao402/Dec/internal/proto"
)

func newMCPTestRunner(t *testing.T, deviceID string, srv *mcp.Server) *runner {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "acceptance-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return &runner{
		opts:     Options{Log: io.Discard},
		res:      &Result{},
		session:  session,
		deviceID: deviceID,
	}
}

func TestCheckListSubscriptionsPasses(t *testing.T) {
	raw, err := json.Marshal(struct {
		Devices []proto.DeviceInfo `json:"devices"`
	}{
		Devices: []proto.DeviceInfo{
			{ID: "dev-a", Name: "MacBook", UserBundles: []string{"a"}},
			{ID: "dev-b", Name: "Linux", UserBundles: nil},
			{ID: "dev-c", Name: "Old", Revoked: true, UserBundles: []string{"stale"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.NewMCPServer(agent.MCPServer{
		Status: func() agent.Status {
			return agent.Status{DeviceID: "dev-b", Version: "1.0.0", Aligned: true}
		},
		Call: func(_ context.Context, m proto.Method, _ json.RawMessage) (json.RawMessage, error) {
			if m != proto.MethodDevices {
				t.Fatalf("期望调用 %s，实际 %s", proto.MethodDevices, m)
			}
			return raw, nil
		},
	})
	r := newMCPTestRunner(t, "dev-b", srv)
	if err := r.checkListSubscriptions(t.Context()); err != nil {
		t.Fatalf("checkListSubscriptions 应通过: %v", err)
	}
	if len(r.res.Steps) != 1 || !r.res.Steps[0].Passed {
		t.Fatalf("期望记录 1 条通过步骤，实际 %+v", r.res.Steps)
	}
}

func TestCheckListSubscriptionsRejectsLegacyProjectsPayload(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "legacy-mock", Version: "1.0.0"}, nil)
	srv.AddTool(&mcp.Tool{
		Name:        "dec_list_subscriptions",
		Description: "legacy mock",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: `{"projects":[]}`}},
		}, nil
	})
	r := newMCPTestRunner(t, "dev-a", srv)
	if err := r.checkListSubscriptions(t.Context()); err == nil {
		t.Fatal("旧版 projects 返回结构应校验失败")
	}
	if len(r.res.Steps) != 1 || r.res.Steps[0].Passed {
		t.Fatalf("期望记录 1 条失败步骤，实际 %+v", r.res.Steps)
	}
}

func TestCheckListSubscriptionsRejectsMissingCurrentDevice(t *testing.T) {
	raw, err := json.Marshal(struct {
		Devices []proto.DeviceInfo `json:"devices"`
	}{
		Devices: []proto.DeviceInfo{
			{ID: "dev-a", Name: "MacBook", UserBundles: []string{"a"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := agent.NewMCPServer(agent.MCPServer{
		Status: func() agent.Status {
			return agent.Status{DeviceID: "dev-missing", Version: "1.0.0", Aligned: true}
		},
		Call: func(context.Context, proto.Method, json.RawMessage) (json.RawMessage, error) {
			return raw, nil
		},
	})
	r := newMCPTestRunner(t, "dev-missing", srv)
	if err := r.checkListSubscriptions(t.Context()); err == nil {
		t.Fatal("设备列表缺少本机时应校验失败")
	}
	if len(r.res.Steps) != 1 || r.res.Steps[0].Passed {
		t.Fatalf("期望记录 1 条失败步骤，实际 %+v", r.res.Steps)
	}
}
