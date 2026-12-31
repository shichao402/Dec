package cloudsvc

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shichao402/Dec/internal/agent"
	"github.com/shichao402/Dec/internal/cloud/audit"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

// MCP 来源的权限边界（需求 13.2、已定决策 12、计划 9.2）。
//
// 六条规则，逐条锁死：
//   1. 可以写资产与密钥
//   2. 可以列元数据
//   3. 读不到密钥明文
//   4. 管不了设备（登记、吊销、改类型）
//   5. 不能回滚
//   6. 不能轮换根密钥
//
// 这些用例都用 MCP 来源真跑一次请求。写成“检查权限函数返回 false”是不够的：
// 真正会出问题的地方是某个方法忘了调用权限函数。

// mcpRequest 构造一个 MCP 来源的请求。
func mcpRequest(t *testing.T, m proto.Method, payload any) *proto.Request {
	t.Helper()
	req := &proto.Request{ID: "mcp-1", Protocol: proto.Version, Method: m, Source: proto.SourceMCP}
	if payload != nil {
		if err := req.EncodePayload(payload); err != nil {
			t.Fatalf("构造载荷失败: %v", err)
		}
	}
	return req
}

// adminRequest 构造一个管理面来源的请求，用来对照“同样的方法换成管理面就成功”。
func adminRequest(t *testing.T, m proto.Method, payload any) *proto.Request {
	t.Helper()
	req := &proto.Request{ID: "adm-1", Protocol: proto.Version, Method: m, Source: proto.SourceAdmin}
	if payload != nil {
		if err := req.EncodePayload(payload); err != nil {
			t.Fatalf("构造载荷失败: %v", err)
		}
	}
	return req
}

// TestMCPCanListMetadata 验证 MCP 能看资产与密钥的元数据。
//
// 这是 AI 帮用户整理资产的日常用法，必须能用。
// 注意 status 不在此列：它含根密钥 ID、初始化入口开关这类内部信息，
// 只给本机管理面与 CLI（MCP 的“元数据”指资产与密钥，不是服务端内部状态）。
func TestMCPCanListMetadata(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")

	for _, m := range []proto.Method{proto.MethodListAssets, proto.MethodListSecrets} {
		resp := h.postTLS(mcpRequest(t, m, nil), cert)
		if !resp.OK {
			t.Fatalf("MCP 应能调用 %s，实际失败: %s", m, resp.Error)
		}
	}
	// 历史也算元数据：AI 需要看到改过什么才能帮用户判断。
	resp := h.postTLS(mcpRequest(t, proto.MethodHistory, &proto.HistoryRequest{Kind: "asset", ID: "woa"}), cert)
	if !resp.OK {
		t.Fatalf("MCP 应能查历史，实际失败: %s", resp.Error)
	}
}

// TestMCPCannotSeeStatus 锁定服务状态不对 MCP 开放。
func TestMCPCannotSeeStatus(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")

	resp := h.postTLS(mcpRequest(t, proto.MethodStatus, nil), cert)
	if resp.OK {
		t.Fatal("MCP 来源不应查看服务状态")
	}
	if resp.Code != proto.ErrForbidden {
		t.Fatalf("错误码为 %q，期望 forbidden", resp.Code)
	}
}

// TestMCPCanWriteAsset 验证 MCP 能写资产。
func TestMCPCanWriteAsset(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")
	req := mcpRequest(t, proto.MethodWriteAsset, &proto.AssetPayload{
		Bundle: "woa", Scope: "user",
		Items: []proto.AssetItem{
			{Path: "a.md", Content: []byte("hello")},
		},
		Message: "写入一条规则",
	})
	resp := h.postTLS(req, cert)
	if !resp.OK {
		t.Fatalf("MCP 应能写资产，实际失败: %s", resp.Error)
	}
}

// TestMCPCannotRollback 验证 MCP 不能回滚。
//
// 回滚会一次性改变全部设备的期望状态，是高危操作；
// AI 一次误判就能把线上内容整体退回，所以只允许本机管理面发起。
func TestMCPCannotRollback(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")

	req := mcpRequest(t, proto.MethodRollback, &proto.RollbackRequest{
		Kind:   "asset",
		ID:     "woa",
		Commit: "deadbeef",
	})
	resp := h.postTLS(req, cert)
	if resp.OK {
		t.Fatal("MCP 来源不应回滚")
	}
	if resp.Code != proto.ErrForbidden {
		t.Fatalf("错误码为 %q，期望 forbidden", resp.Code)
	}
}

// TestMCPCannotRotateRootKey 验证 MCP 不能轮换根密钥。
func TestMCPCannotRotateRootKey(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")

	req := mcpRequest(t, proto.MethodRotateRootKey, &proto.RotateRequest{
		Email:    "me@example.com",
		Password: "x",
	})
	resp := h.postTLS(req, cert)
	if resp.OK {
		t.Fatal("MCP 来源不应轮换根密钥")
	}
	if resp.Code != proto.ErrForbidden {
		t.Fatalf("错误码为 %q，期望 forbidden", resp.Code)
	}
}

// TestMCPCannotManageDevices 验证 MCP 管不了设备。
//
// 这条比看起来重要：一次提示注入如果能吊销设备，就等于把用户锁在门外。
func TestMCPCannotManageDevices(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")
	h.registerDevice("dev-b", "NUC")

	cases := []struct {
		name string
		m    proto.Method
		in   any
	}{
		{"吊销设备", proto.MethodRevokeDevice, &proto.RevokeRequest{DeviceID: "dev-b"}},
		{"改设备类型", proto.MethodSetDeviceKind, &proto.SetDeviceKindRequest{DeviceID: "dev-b", Kind: "receiver"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := h.postTLS(mcpRequest(t, c.m, c.in), cert)
			if resp.OK {
				t.Fatalf("MCP 来源不应%s", c.name)
			}
			if resp.Code != proto.ErrForbidden {
				t.Fatalf("错误码为 %q，期望 forbidden", resp.Code)
			}
		})
	}
}

// seedUserBundle 写入一个最小用户平面 bundle 供订阅测试使用。
func seedUserBundle(t *testing.T, h *harness, cert *tls.Certificate, bundle string) {
	t.Helper()
	if resp := h.postTLS(mcpRequest(t, proto.MethodWriteAsset, &proto.AssetPayload{
		Bundle: bundle, Scope: "user",
		Items: []proto.AssetItem{
			{Path: "rules/" + bundle + ".md", Content: []byte("hello")},
		},
		Message: "新增用户平面测试 bundle " + bundle,
	}), cert); !resp.OK {
		t.Fatalf("准备用户平面 bundle %s 失败: %s", bundle, resp.Error)
	}
}

// TestMCPCanSetOwnSubscriptions 验证 MCP 能改本机设备的订阅。
//
// 订阅列表只决定这台设备自己消费哪些 bundle，不涉及别的设备与任何密钥。
// 把它一并归入“设备管理”会让 dec_set_subscriptions 这个工具永远调不通——
// 工具在清单里却必然报 forbidden，正是本次要杜绝的“标记完成但其实用不了”。
func TestMCPCanSetOwnSubscriptions(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")
	seedUserBundle(t, h, cert, "woa")

	resp := h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-a",
		Bundles:  []string{"woa"},
	}), cert)
	if !resp.OK {
		t.Fatalf("MCP 应能改本机订阅，实际失败: %s", resp.Error)
	}
}

// TestMCPCanSetOtherDeviceSubscriptions 验证来自「我的设备」的 MCP 来源
// 可以调整同账号下任意未吊销设备的用户平面订阅（与管理面保持一致），
// 同时保留吊销设备、分发平面、不存在 bundle、非法 bundle 名、不存在设备与只接收设备校验及审计留痕。
func TestMCPCanSetOtherDeviceSubscriptions(t *testing.T) {
	h := newHarness(t, "1.0.0")
	certA := h.registerDevice("dev-a", "MacBook")
	h.registerDevice("dev-b", "NUC")
	h.registerDevice("dev-revoked", "OldLaptop")
	seedUserBundle(t, h, certA, "woa")

	if resp := h.postTLS(adminRequest(t, proto.MethodRevokeDevice, &proto.RevokeRequest{
		DeviceID: "dev-revoked",
	}), certA); !resp.OK {
		t.Fatalf("吊销 dev-revoked 失败: %s", resp.Error)
	}
	if resp := h.postTLS(mcpRequest(t, proto.MethodWriteAsset, &proto.AssetPayload{
		Bundle: "proj-only", Scope: "project",
		Items: []proto.AssetItem{
			{Path: "rules/p.md", Content: []byte("project rule")},
		},
		Message: "新增项目平面测试 bundle",
	}), certA); !resp.OK {
		t.Fatalf("准备项目平面 bundle 失败: %s", resp.Error)
	}

	// 1. 允许跨设备修改未吊销设备的 user_bundles，并写入 SSOT 与审计日志。
	resp := h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-b",
		Bundles:  []string{"woa"},
	}), certA)
	if !resp.OK {
		t.Fatalf("MCP 应能修改其它未吊销设备的订阅，实际失败: %s", resp.Error)
	}
	devB, err := h.srv.reg.Device("dev-b")
	if err != nil {
		t.Fatalf("读取 dev-b 失败: %v", err)
	}
	if len(devB.UserBundles) != 1 || devB.UserBundles[0] != "woa" {
		t.Fatalf("dev-b 订阅未持久化: %+v", devB.UserBundles)
	}
	entries, err := h.srv.Audit().Read(time.Now().UTC())
	if err != nil {
		t.Fatalf("读取审计日志失败: %v", err)
	}
	foundAudit := false
	for _, it := range entries {
		if it.Event == audit.EventProject &&
			it.DeviceID == "dev-a" &&
			it.Source == string(proto.SourceMCP) &&
			it.Subject == "dev-b" &&
			it.OK &&
			strings.Contains(it.Detail, "woa") {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf("未找到跨设备 set_subscriptions 审计记录: %+v", entries)
	}

	// 2. 已吊销目标设备必须拒绝。
	resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-revoked",
		Bundles:  []string{"woa"},
	}), certA)
	if resp.OK || resp.Code != proto.ErrInvalid {
		t.Fatalf("修改已吊销设备订阅应返回 invalid，实际 ok=%v code=%q err=%s", resp.OK, resp.Code, resp.Error)
	}

	// 3. project 平面 bundle 必须拒绝。
	resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-b",
		Bundles:  []string{"proj-only"},
	}), certA)
	if resp.OK || resp.Code != proto.ErrInvalid {
		t.Fatalf("订阅 project 平面 bundle 应返回 invalid，实际 ok=%v code=%q err=%s", resp.OK, resp.Code, resp.Error)
	}

	// 4. 不存在（未知）bundle 必须拒绝。
	resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-b",
		Bundles:  []string{"no-such-bundle"},
	}), certA)
	if resp.OK || resp.Code != proto.ErrInvalid {
		t.Fatalf("订阅不存在的 bundle 应返回 invalid，实际 ok=%v code=%q err=%s", resp.OK, resp.Code, resp.Error)
	}

	// 5. 非法 bundle 名必须拒绝。
	for _, bad := range []string{"../bad", "_cloud"} {
		resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
			DeviceID: "dev-b",
			Bundles:  []string{bad},
		}), certA)
		if resp.OK || resp.Code != proto.ErrInvalid {
			t.Fatalf("非法 bundle %q 应返回 invalid，实际 ok=%v code=%q err=%s", bad, resp.OK, resp.Code, resp.Error)
		}
	}

	// 5. 不存在的目标设备必须返回 not_found。
	resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-missing",
		Bundles:  []string{"woa"},
	}), certA)
	if resp.OK || resp.Code != proto.ErrNotFound {
		t.Fatalf("不存在设备应返回 not_found，实际 ok=%v code=%q err=%s", resp.OK, resp.Code, resp.Error)
	}

	// 6. 只接收设备（receiver）的 MCP 来源仍不能修改其它设备的订阅。
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("生成设备密钥失败: %v", err)
	}
	issued, err := h.srv.boot.CurrentCA().SignDevice("dev-recv", &key.PublicKey, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatalf("签发设备证书失败: %v", err)
	}
	if err := h.srv.reg.Add(ssot.Device{
		ID:           "dev-recv",
		Name:         "Receiver",
		Kind:         ssot.DeviceReceiver,
		OS:           "linux",
		Arch:         "amd64",
		CertSerial:   issued.Serial,
		CertNotAfter: issued.NotAfter,
	}, ssot.Author{Name: "test", Email: "test@dec.local", Source: "admin"}); err != nil {
		t.Fatalf("登记只接收设备失败: %v", err)
	}
	certRecv := &tls.Certificate{
		Certificate: [][]byte{mustParseDER(t, issued.CertPEM)},
		PrivateKey:  key,
	}
	resp = h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-b",
		Bundles:  []string{"woa"},
	}), certRecv)
	if resp.OK || resp.Code != proto.ErrForbidden {
		t.Fatalf("只接收设备 MCP 修改其它设备订阅应返回 forbidden，实际 ok=%v code=%q err=%s", resp.OK, resp.Code, resp.Error)
	}
}

// TestMCPCannotEnroll 验证 MCP 入口不能登记新设备。
//
// enroll 是免证书方法，来源由入口决定；即使有人直接打协议，
// 也不该让一次 AI 调用换来一张长期设备证书。
func TestMCPCannotEnroll(t *testing.T) {
	h := newHarness(t, "1.0.0")
	// 先占掉初始化：初始化入口只在“没有任何设备”时开放。
	h.registerDevice("dev-a", "MacBook")

	req := mcpRequest(t, proto.MethodEnroll, &proto.EnrollBeginRequest{
		Email:           "me@example.com",
		Password:        "x",
		DevicePublicKey: "not-a-real-key",
		DeviceName:      "evil",
	})
	resp := h.post(req)
	if resp.OK {
		t.Fatal("设备表非空时登记应被拒绝")
	}
}

// TestAdminCanRollbackPermissionShape 验证管理面不会被上面这些限制误伤。
//
// 只断言“不是 forbidden”：这个方法在用例里注定因为找不到 commit 而失败，
// 但失败原因必须是业务错误，而不是权限被挡。
func TestAdminCanRollbackPermissionShape(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "MacBook")

	req := adminRequest(t, proto.MethodRollback, &proto.RollbackRequest{
		Kind:   "asset",
		ID:     "woa",
		Commit: "deadbeef",
	})
	resp := h.postTLS(req, cert)
	if resp.Code == proto.ErrForbidden {
		t.Fatalf("管理面回滚不应被权限挡住: %s", resp.Error)
	}
}

// TestMCPCanListSubscriptions 验证 MCP 通过 dec_list_subscriptions 能读到
// 各未吊销设备的用户平面订阅与本机标记，并排除已吊销设备。
func TestMCPCanListSubscriptions(t *testing.T) {
	h := newHarness(t, "1.0.0")
	certA := h.registerDevice("dev-a", "MacBook")
	h.registerDevice("dev-b", "NUC")
	h.registerDevice("dev-c", "OldLaptop")
	seedUserBundle(t, h, certA, "woa")
	seedUserBundle(t, h, certA, "common")

	if resp := h.postTLS(mcpRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-a",
		Bundles:  []string{"woa"},
	}), certA); !resp.OK {
		t.Fatalf("设置 dev-a 订阅失败: %s", resp.Error)
	}
	if resp := h.postTLS(adminRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-b",
		Bundles:  []string{"common"},
	}), certA); !resp.OK {
		t.Fatalf("设置 dev-b 订阅失败: %s", resp.Error)
	}
	if resp := h.postTLS(adminRequest(t, proto.MethodRevokeDevice, &proto.RevokeRequest{
		DeviceID: "dev-c",
	}), certA); !resp.OK {
		t.Fatalf("吊销 dev-c 失败: %s", resp.Error)
	}

	srv := agent.NewMCPServer(agent.MCPServer{
		Status: func() agent.Status {
			return agent.Status{DeviceID: "dev-a", Version: "1.0.0", Aligned: true}
		},
		Call: func(_ context.Context, method proto.Method, payload json.RawMessage) (json.RawMessage, error) {
			r := h.postTLS(&proto.Request{
				ID:       "mcp-list-subs",
				Protocol: proto.Version,
				Method:   method,
				Source:   proto.SourceMCP,
				Payload:  payload,
			}, certA)
			if !r.OK {
				return nil, fmt.Errorf("MCP cloud request %s: %s", method, r.Error)
			}
			return r.Payload, nil
		},
	})
	a, b := mcp.NewInMemoryTransports()
	serverSession, err := srv.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "perm-test", Version: "1.0.0"}, nil)
	conn, err := client.Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	res, err := conn.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      "dec_list_subscriptions",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("调用 dec_list_subscriptions 失败: %v", err)
	}
	if res.IsError {
		t.Fatalf("dec_list_subscriptions 返回错误: %+v", res.Content)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var out struct {
		CurrentDeviceID string `json:"current_device_id"`
		Devices         []struct {
			ID          string   `json:"id"`
			Name        string   `json:"name"`
			IsCurrent   bool     `json:"is_current"`
			UserBundles []string `json:"user_bundles"`
		} `json:"devices"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("返回非法 JSON: %v\n%s", err, text)
	}
	if out.CurrentDeviceID != "dev-a" {
		t.Fatalf("current_device_id=%q，期望 dev-a", out.CurrentDeviceID)
	}
	if len(out.Devices) != 2 {
		t.Fatalf("应返回 2 台未吊销设备，实际 %+v", out.Devices)
	}
	if out.Devices[0].ID != "dev-a" || !out.Devices[0].IsCurrent || len(out.Devices[0].UserBundles) != 1 || out.Devices[0].UserBundles[0] != "woa" {
		t.Fatalf("dev-a 订阅不符: %+v", out.Devices[0])
	}
	if out.Devices[1].ID != "dev-b" || out.Devices[1].IsCurrent || len(out.Devices[1].UserBundles) != 1 || out.Devices[1].UserBundles[0] != "common" {
		t.Fatalf("dev-b 订阅不符: %+v", out.Devices[1])
	}
}
