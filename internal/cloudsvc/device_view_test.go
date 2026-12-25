package cloudsvc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func (h *harness) registerReceiver(id, name string) *tls.Certificate {
	h.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		h.t.Fatalf("生成设备密钥失败: %v", err)
	}
	issued, err := h.srv.boot.CurrentCA().SignDevice(id, &key.PublicKey, time.Now().Add(24*time.Hour))
	if err != nil {
		h.t.Fatalf("签发设备证书失败: %v", err)
	}
	dev := ssot.Device{
		ID:           id,
		Name:         name,
		Kind:         ssot.DeviceReceiver,
		OS:           "linux",
		Arch:         "amd64",
		CertSerial:   issued.Serial,
		CertNotAfter: issued.NotAfter,
	}
	author := ssot.Author{Name: "test", Email: "test@dec.local", Source: "admin"}
	if err := h.srv.reg.Add(dev, author); err != nil {
		h.t.Fatalf("登记设备失败: %v", err)
	}
	return &tls.Certificate{
		Certificate: [][]byte{mustParseDER(h.t, issued.CertPEM)},
		PrivateKey:  key,
	}
}

func TestRemoteProjectGrantAcrossDevices(t *testing.T) {
	h := newHarnessWithRootKey(t, "1.0.0")
	adminCert := h.registerDevice("dev-mac", "MacBook")
	_ = h.registerDevice("dev-win", "Windows")
	recvCert := h.registerReceiver("dev-pi", "Receiver")

	putProj := adminRequest(t, proto.MethodPutProject, &proto.PutProjectRequest{
		DeviceID: "dev-win",
		Name:     "demo",
		Path:     "D:/workspace/demo",
	})
	resp := h.postTLS(putProj, adminCert)
	if !resp.OK {
		t.Fatalf("新增远端项目失败: %s", resp.Error)
	}
	var created proto.ProjectInfo
	if err := json.Unmarshal(resp.Payload, &created); err != nil {
		t.Fatalf("解析项目失败: %v", err)
	}

	// 从 MacBook 管理面授权 Windows 的项目（主目录内）。
	grantReq := adminRequest(t, proto.MethodSetProjectGrant, &proto.SetProjectGrantRequest{
		ProjectID: created.ID,
		Mode:      proto.ProjectGrantAuthorized,
	})
	gResp := h.postTLS(grantReq, adminCert)
	if !gResp.OK {
		t.Fatalf("远程授权失败: %s", gResp.Error)
	}
	var granted proto.ProjectInfo
	if err := json.Unmarshal(gResp.Payload, &granted); err != nil {
		t.Fatalf("解析授权结果失败: %v", err)
	}
	if granted.CloudGrant == nil || granted.CloudGrant.Mode != proto.ProjectGrantAuthorized {
		t.Fatalf("cloud_grant 异常: %+v", granted.CloudGrant)
	}

	// 外部目录范围授权。
	extReq := adminRequest(t, proto.MethodSetProjectGrant, &proto.SetProjectGrantRequest{
		ProjectID:     created.ID,
		Mode:          proto.ProjectGrantAuthorized,
		ExternalScope: proto.ProjectSkillsAndRules,
	})
	eResp := h.postTLS(extReq, adminCert)
	if !eResp.OK {
		t.Fatalf("外部范围授权失败: %s", eResp.Error)
	}
	if err := json.Unmarshal(eResp.Payload, &granted); err != nil {
		t.Fatalf("解析授权结果失败: %v", err)
	}
	if granted.CloudGrant == nil || granted.CloudGrant.ExternalScope != proto.ProjectSkillsAndRules {
		t.Fatalf("external_scope 异常: %+v", granted.CloudGrant)
	}

	// MCP 和只接收设备不能执行远程授权。
	if r := h.postTLS(mcpRequest(t, proto.MethodSetProjectGrant, &proto.SetProjectGrantRequest{
		ProjectID: created.ID, Mode: proto.ProjectGrantAuthorized,
	}), adminCert); r.OK || r.Code != proto.ErrForbidden {
		t.Fatalf("MCP 不应能远程授权: %+v", r)
	}
	if r := h.postTLS(grantReq, recvCert); r.OK || r.Code != proto.ErrForbidden {
		t.Fatalf("只接收设备不应能远程授权: %+v", r)
	}

	// 撤销授权并确认 device_detail 与 projects 都反映最新状态。
	revReq := adminRequest(t, proto.MethodSetProjectGrant, &proto.SetProjectGrantRequest{
		ProjectID: created.ID,
		Mode:      proto.ProjectGrantRevoked,
	})
	if r := h.postTLS(revReq, adminCert); !r.OK {
		t.Fatalf("撤销远程授权失败: %s", r.Error)
	}
	detResp := h.postTLS(adminRequest(t, proto.MethodDeviceDetail, &proto.DeviceDetailRequest{DeviceID: "dev-win"}), adminCert)
	if !detResp.OK {
		t.Fatalf("查询 device_detail 失败: %s", detResp.Error)
	}
	var detail proto.DeviceDetailResponse
	if err := json.Unmarshal(detResp.Payload, &detail); err != nil {
		t.Fatalf("解析 device_detail 失败: %v", err)
	}
	if len(detail.Projects) != 1 || detail.Projects[0].CloudGrant == nil || detail.Projects[0].CloudGrant.Mode != proto.ProjectGrantRevoked {
		t.Fatalf("device_detail 项目授权状态不对: %+v", detail.Projects)
	}

	// 修改路径应清空旧的 CloudGrant，避免沿用到新目录。
	moveReq := adminRequest(t, proto.MethodPutProject, &proto.PutProjectRequest{
		ID:       created.ID,
		DeviceID: "dev-win",
		Name:     "demo",
		Path:     "D:/workspace/demo-new",
	})
	if r := h.postTLS(moveReq, adminCert); !r.OK {
		t.Fatalf("修改项目路径失败: %s", r.Error)
	}
	listResp := h.postTLS(adminRequest(t, proto.MethodProjects, nil), adminCert)
	var projects proto.ProjectsResponse
	if err := json.Unmarshal(listResp.Payload, &projects); err != nil {
		t.Fatalf("解析 projects 失败: %v", err)
	}
	if len(projects.Projects) != 1 || projects.Projects[0].CloudGrant != nil {
		t.Fatalf("路径变化后应清空旧 CloudGrant: %+v", projects.Projects)
	}
}

func TestRenameDevicePermissions(t *testing.T) {
	h := newHarness(t, "1.0.0")
	adminCert := h.registerDevice("dev-mac", "MacBook")
	_ = h.registerDevice("dev-win", "OldWin")
	recvCert := h.registerReceiver("dev-pi", "Receiver")

	req := adminRequest(t, proto.MethodRenameDevice, &proto.RenameDeviceRequest{
		DeviceID: "dev-win",
		Name:     "主力 Windows",
	})
	resp := h.postTLS(req, adminCert)
	if !resp.OK {
		t.Fatalf("重命名设备失败: %s", resp.Error)
	}
	var info proto.DeviceInfo
	if err := json.Unmarshal(resp.Payload, &info); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if info.Name != "主力 Windows" {
		t.Fatalf("新名称不对: %q", info.Name)
	}

	if r := h.postTLS(mcpRequest(t, proto.MethodRenameDevice, &proto.RenameDeviceRequest{
		DeviceID: "dev-win", Name: "evil",
	}), adminCert); r.OK || r.Code != proto.ErrForbidden {
		t.Fatalf("MCP 不应能重命名设备: %+v", r)
	}
	if r := h.postTLS(req, recvCert); r.OK || r.Code != proto.ErrForbidden {
		t.Fatalf("只接收设备不应能重命名设备: %+v", r)
	}
}

func TestDeviceDetailAggregationAndNoPlaintextLeak(t *testing.T) {
	h := newHarnessWithRootKey(t, "1.0.0")
	adminCert := h.registerDevice("dev-mac", "MacBook")
	_ = h.registerDevice("dev-win", "Windows")

	const secretVal = "super-secret-value-123456"
	if r := h.postTLS(adminRequest(t, proto.MethodPutSecret, &proto.SecretPayload{
		Name:  "api-token",
		Value: secretVal,
		Notes: "测试密钥",
	}), adminCert); !r.OK {
		t.Fatalf("写入密钥失败: %s", r.Error)
	}

	manifest := "name: core-env\nscope: user\nitems:\n  - kind: env\n    path: env/api.env\n    name: api.env\n    planes: [user]\n"
	if r := h.postTLS(adminRequest(t, proto.MethodWriteAsset, &proto.AssetPayload{
		Bundle:   "core-env",
		Scope:    "user",
		Manifest: []byte(manifest),
		Items:    []proto.AssetItem{{Path: "env/api.env", Content: []byte("TOKEN={{secret:api-token}}\n")}},
	}), adminCert); !r.OK {
		t.Fatalf("写入资产失败: %s", r.Error)
	}

	// 只给 dev-win 订阅 core-env。
	if r := h.postTLS(adminRequest(t, proto.MethodSetSubscriptions, &proto.SetSubscriptionsRequest{
		DeviceID: "dev-win",
		Bundles:  []string{"core-env"},
	}), adminCert); !r.OK {
		t.Fatalf("设置订阅失败: %s", r.Error)
	}

	// 写入一条 dev-win 覆盖记录，验证 device_detail 返回目标设备自己的记录。
	if err := h.srv.render.States().AddOverrides("dev-win", []proto.Override{{
		ID: "asset:core-env:env/api.env", Hash: "sha256:abc", Paths: []string{"/home/win/.dec/env/api.env"},
	}}); err != nil {
		t.Fatalf("写入覆盖记录失败: %v", err)
	}

	// MCP 不应调用 device_detail。
	if r := h.postTLS(mcpRequest(t, proto.MethodDeviceDetail, &proto.DeviceDetailRequest{DeviceID: "dev-win"}), adminCert); r.OK || r.Code != proto.ErrForbidden {
		t.Fatalf("MCP 不应访问 device_detail: %+v", r)
	}

	detResp := h.postTLS(adminRequest(t, proto.MethodDeviceDetail, &proto.DeviceDetailRequest{DeviceID: "dev-win"}), adminCert)
	if !detResp.OK {
		t.Fatalf("查询 device_detail 失败: %s", detResp.Error)
	}
	if strings.Contains(string(detResp.Payload), secretVal) {
		t.Fatal("device_detail 绝不能泄露密钥明文")
	}

	var detail proto.DeviceDetailResponse
	if err := json.Unmarshal(detResp.Payload, &detail); err != nil {
		t.Fatalf("解析 device_detail 失败: %v", err)
	}
	if detail.Device.ID != "dev-win" {
		t.Fatalf("目标设备 ID 不对: %q", detail.Device.ID)
	}
	if len(detail.UserBundles) != 1 || !detail.UserBundles[0].Subscribed || len(detail.UserBundles[0].SecretNames) != 1 {
		t.Fatalf("user_bundles 聚合异常: %+v", detail.UserBundles)
	}
	if len(detail.Items) != 1 || !detail.Items[0].Secret {
		t.Fatalf("items 聚合异常: %+v", detail.Items)
	}
	if len(detail.Secrets) != 1 || !detail.Secrets[0].UsedByDevice || detail.Secrets[0].Name != "api-token" {
		t.Fatalf("secrets 聚合异常: %+v", detail.Secrets)
	}
	if len(detail.Overrides) != 1 || detail.Overrides[0].Paths[0] != "/home/win/.dec/env/api.env" {
		t.Fatalf("overrides 聚合异常: %+v", detail.Overrides)
	}
}

func TestHasPendingGrantWork(t *testing.T) {
	directives := []proto.ProjectGrantDirective{{
		ProjectID:     "prj-1",
		Path:          "D:/work/app",
		Mode:          proto.ProjectGrantAuthorized,
		ExternalScope: proto.ProjectSkillsOnly,
	}}
	// 未应用且未报错：立即唤醒。
	if !hasPendingGrantWork(nil, nil, directives) {
		t.Fatal("未应用且无错误的授权指令应返回 true")
	}
	// 已上报错误：不再忙循环立即唤醒。
	if hasPendingGrantWork(nil, []proto.LocalProjectState{{ID: "prj-1", Error: "目录不存在"}}, directives) {
		t.Fatal("已上报错误的授权指令不应立即重复唤醒")
	}
	// 已匹配路径和范围：无待办。
	if hasPendingGrantWork([]proto.LocalProject{{
		ID: "prj-1", Path: `d:\work\app`, ExternalDocuments: proto.ProjectSkillsOnly,
	}}, nil, directives) {
		t.Fatal("已一致的授权指令不应再返回 true")
	}
	// 撤销时只要本机仍有该项目就要唤醒。
	revoke := []proto.ProjectGrantDirective{{ProjectID: "prj-1", Mode: proto.ProjectGrantRevoked}}
	if !hasPendingGrantWork([]proto.LocalProject{{ID: "prj-1", Path: "D:/work/app"}}, nil, revoke) {
		t.Fatal("尚未撤销的项目应返回 true")
	}
	if hasPendingGrantWork(nil, nil, revoke) {
		t.Fatal("已撤销且本机不存在的项目不应返回 true")
	}
}

func TestSetDeviceHostsPermissionsAndValidation(t *testing.T) {
	h := newHarnessWithRootKey(t, "1.0.0")
	adminCert := h.registerDevice("dev-mac", "MacBook")
	recvCert := h.registerReceiver("dev-recv", "Recv")

	// 1. 只接收设备无权修改。
	if resp := h.postTLS(adminRequest(t, proto.MethodSetDeviceHosts, &proto.SetDeviceHostsRequest{
		DeviceID: "dev-recv", DisabledHosts: []string{"cursor"},
	}), recvCert); resp.OK || resp.Code != proto.ErrForbidden {
		t.Fatalf("只接收设备调用 set_device_hosts 应拒绝，实际 %+v", resp)
	}

	// 2. MCP 来源无权修改。
	if resp := h.postTLS(mcpRequest(t, proto.MethodSetDeviceHosts, &proto.SetDeviceHostsRequest{
		DeviceID: "dev-recv", DisabledHosts: []string{"cursor"},
	}), adminCert); resp.OK || resp.Code != proto.ErrForbidden {
		t.Fatalf("MCP 来源调用 set_device_hosts 应拒绝，实际 %+v", resp)
	}

	// 3. 拒绝未知宿主与非 IDE 根。
	for _, bad := range []string{"unknown", "dec", "ssh", "files", "secrets"} {
		if resp := h.postTLS(adminRequest(t, proto.MethodSetDeviceHosts, &proto.SetDeviceHostsRequest{
			DeviceID: "dev-recv", DisabledHosts: []string{bad},
		}), adminCert); resp.OK || resp.Code != proto.ErrInvalid {
			t.Fatalf("应拒绝非法宿主 %q，实际 %+v", bad, resp)
		}
	}

	// 4. 我的设备管理面可正常设置，并自动规范化大小写、去重与排序。
	resp := h.postTLS(adminRequest(t, proto.MethodSetDeviceHosts, &proto.SetDeviceHostsRequest{
		DeviceID: "dev-recv", DisabledHosts: []string{"Cursor", " codex ", "cursor"},
	}), adminCert)
	if !resp.OK {
		t.Fatalf("set_device_hosts 失败: %+v", resp)
	}
	var updated proto.DeviceInfo
	if err := json.Unmarshal(resp.Payload, &updated); err != nil {
		t.Fatalf("解析 DeviceInfo 失败: %v", err)
	}
	if len(updated.DisabledHosts) != 2 || updated.DisabledHosts[0] != "codex" || updated.DisabledHosts[1] != "cursor" {
		t.Fatalf("DisabledHosts 规范化异常: %+v", updated.DisabledHosts)
	}

	// 5. device_detail 返回 supported_hosts 与 disabled_hosts。
	detResp := h.postTLS(adminRequest(t, proto.MethodDeviceDetail, &proto.DeviceDetailRequest{DeviceID: "dev-recv"}), adminCert)
	if !detResp.OK {
		t.Fatalf("device_detail 失败: %+v", detResp)
	}
	var detail proto.DeviceDetailResponse
	if err := json.Unmarshal(detResp.Payload, &detail); err != nil {
		t.Fatalf("解析 device_detail 失败: %v", err)
	}
	if len(detail.SupportedHosts) != 6 {
		t.Fatalf("supported_hosts 数量应为 6，实际 %+v", detail.SupportedHosts)
	}
	if len(detail.Device.DisabledHosts) != 2 {
		t.Fatalf("detail.Device.DisabledHosts 异常: %+v", detail.Device.DisabledHosts)
	}

	// 6. mSync 在无 Batch 时也返回 DisabledHosts 且不 panic。
	syncReq, err := proto.WithPayload(proto.MethodSync, proto.SourceAgent, &proto.SyncRequest{WaitSeconds: 0})
	if err != nil {
		t.Fatal(err)
	}
	syncReq.Protocol = proto.Version
	syncReq.RequestedVersion = "1.0.0"
	syncResp := h.postTLS(syncReq, recvCert)
	if !syncResp.OK {
		t.Fatalf("sync 失败: %+v", syncResp)
	}
	var sr proto.SyncResponse
	if err := json.Unmarshal(syncResp.Payload, &sr); err != nil {
		t.Fatalf("解析 SyncResponse 失败: %v", err)
	}
	if sr.DisabledHosts == nil || len(*sr.DisabledHosts) != 2 {
		t.Fatalf("SyncResponse.DisabledHosts 异常: %v", sr.DisabledHosts)
	}

	// 7. hasPendingHostWork 判定。
	empty := []string{}
	cur := []string{"codex", "cursor"}
	if !hasPendingHostWork(nil, &cur) {
		t.Fatal("未上报过时应返回 true")
	}
	if hasPendingHostWork(&cur, &cur) {
		t.Fatal("已一致时应返回 false")
	}
	if !hasPendingHostWork(&cur, &empty) {
		t.Fatal("清空禁用列表时应返回 true")
	}
}
