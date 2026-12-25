package render_test

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/shichao402/Dec/internal/agent"
	"github.com/shichao402/Dec/internal/cloud/assets"
	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

// TestSupportedHostsMatchesAgentWhitelist 锁住云端内置 IDE 清单与代理白名单严格一致。
func TestSupportedHostsMatchesAgentWhitelist(t *testing.T) {
	var want []string
	for _, name := range agent.HostNames() {
		if name == agent.RootDec {
			continue
		}
		want = append(want, name)
	}
	sort.Strings(want)

	supported := render.SupportedHosts()
	got := make([]string, 0, len(supported))
	for _, h := range supported {
		if h.Label == "" {
			t.Fatalf("宿主 %s 缺少展示名", h.Name)
		}
		got = append(got, h.Name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SupportedHosts 与 agent.HostNames 不一致: got=%v want=%v", got, want)
	}
}

func writeDevice(t *testing.T, store *ssot.Store, dev ssot.Device) {
	t.Helper()
	author := ssot.Author{Name: "test", Source: "admin"}
	if _, err := store.Update(author, func(tx *ssot.Tx) (string, error) {
		table := ssot.DeviceTable{SchemaVersion: ssot.SchemaVersion, Devices: []ssot.Device{dev}}
		return "update device", tx.WriteJSON(ssot.FileDevices, table)
	}); err != nil {
		t.Fatalf("写入设备表失败: %v", err)
	}
}

func applyBatchForTest(t *testing.T, writer *agent.Writer, resolver *agent.Resolver, b *proto.Batch) ([]proto.AckResult, []string) {
	t.Helper()
	var results []proto.AckResult
	var warnings []string
	active := map[string]bool{}
	for _, f := range b.Files {
		for _, target := range f.Targets {
			if full, err := resolver.Resolve(target); err == nil {
				key := ""
				if f.Format == proto.FormatJSONKey {
					key = f.Key
				}
				active[full+"\x00"+key] = true
			}
		}
		res, err := writer.Apply(f)
		if err != nil {
			t.Fatalf("Apply %s 失败: %v", f.ID, err)
		}
		results = append(results, proto.AckResult{ID: res.ID, OK: true, Hash: res.Hash, Paths: res.Paths, Notes: res.Warnings})
		warnings = append(warnings, res.Warnings...)
	}
	for _, f := range b.Deletes {
		if f.DeleteHash != "" {
			var retired []proto.Target
			for _, target := range f.Targets {
				if full, err := resolver.Resolve(target); err == nil {
					key := ""
					if f.Format == proto.FormatJSONKey {
						key = f.Key
					}
					if !active[full+"\x00"+key] {
						retired = append(retired, target)
					}
				}
			}
			f.Targets = retired
		}
		res, err := writer.Remove(f)
		if err != nil {
			t.Fatalf("Remove %s 失败: %v", f.ID, err)
		}
		results = append(results, proto.AckResult{ID: res.ID, OK: true, Notes: res.Warnings})
		warnings = append(warnings, res.Warnings...)
	}
	return results, warnings
}

func manifestFromChecks(t *testing.T, checks []proto.ManifestEntry) []proto.ManifestEntry {
	t.Helper()
	out := make([]proto.ManifestEntry, 0, len(checks))
	for _, c := range checks {
		var h string
		for _, p := range c.Paths {
			got, err := agent.HashFile(p, c.Format, c.Key)
			if err != nil {
				t.Fatalf("HashFile %s: %v", p, err)
			}
			if h == "" {
				h = got
			} else if h != got {
				h = ""
				break
			}
		}
		out = append(out, proto.ManifestEntry{ID: c.ID, Hash: h, Paths: c.Paths, Format: c.Format, Key: c.Key})
	}
	return out
}

func TestDisableHostGuardedCleanupAndReenable(t *testing.T) {
	e := newTestEnv(t)
	author := ssot.Author{Name: "test", Source: "admin"}
	if _, err := e.assets.WriteAsset(assets.WriteAssetInput{
		Bundle: "demo",
		Scope:  ssot.PlaneUser,
		Author: author,
		Files: []assets.AssetFile{
			{Path: "skills/hello/SKILL.md", Content: []byte("---\nname: hello\ndescription: hi\n---\n# Hello\n")},
			{Path: "rules/style.mdc", Content: []byte("---\ndescription: style\n---\n# Style\n")},
			{Path: "mcp/tool.json", Content: []byte(`{"url":"http://127.0.0.1:9999/mcp"}`)},
			{Path: "env/demo.env", Content: []byte("FOO=bar\n")},
		},
		Manifest: []byte(`name: demo
scope: user
items:
  - kind: skill
    path: skills/hello
    name: hello
    planes: [user]
  - kind: rule
    path: rules/style.mdc
    name: style
    planes: [user]
  - kind: mcp
    path: mcp/tool.json
    name: tool
    planes: [user]
  - kind: env
    path: env/demo.env
    name: demo.env
    planes: [user]
`),
	}); err != nil {
		t.Fatalf("WriteAsset 失败: %v", err)
	}

	// 在 Cursor mcp.json 中预先放置用户自己的条目，验证清理时原样保留。
	cursorMCP := filepath.Join(e.home, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(cursorMCP), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cursorMCP, []byte(`{"mcpServers":{"mine":{"url":"https://user.example/mcp"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	dev := ssot.Device{ID: "dev-1", Kind: ssot.DeviceMine, Name: "Mac", UserBundles: []string{"demo"}}
	writeDevice(t, e.store, dev)

	resolver := agent.NewResolver(e.home, nil)
	writer := agent.NewWriter(resolver, e.home)

	// 1. 首次全量同步。
	first, err := e.render.Sync(dev, proto.SyncRequest{GuardedDeletes: true})
	if err != nil {
		t.Fatalf("首次 Sync 失败: %v", err)
	}
	res1, _ := applyBatchForTest(t, writer, resolver, first.Batch)
	if err := e.render.States().RecordAck(dev.ID, first.Batch.Revision, res1); err != nil {
		t.Fatalf("RecordAck 失败: %v", err)
	}

	cursorSkill := filepath.Join(e.home, ".cursor", "skills", "hello", "SKILL.md")
	cursorRule := filepath.Join(e.home, ".cursor", "rules", "style.mdc")
	claudeSkill := filepath.Join(e.home, ".claude", "skills", "hello", "SKILL.md")
	for _, p := range []string{cursorSkill, cursorRule, claudeSkill} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("首次同步后缺少 %s: %v", p, err)
		}
	}

	// 用户修改 Cursor 的 rule：禁用时应保留该文件并产生告警。
	if err := os.WriteFile(cursorRule, []byte("# user modified rule\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. 关闭 Cursor。
	dev.DisabledHosts = []string{"cursor"}
	writeDevice(t, e.store, dev)

	second, err := e.render.Sync(dev, proto.SyncRequest{
		Manifest:       manifestFromChecks(t, first.Checks),
		GuardedDeletes: true,
	})
	if err != nil {
		t.Fatalf("禁用 cursor 后 Sync 失败: %v", err)
	}
	if second.DisabledHosts == nil || !slices.Equal(*second.DisabledHosts, []string{"cursor"}) {
		t.Fatalf("SyncResponse.DisabledHosts 异常: %v", second.DisabledHosts)
	}
	if second.Batch == nil || len(second.Batch.Deletes) == 0 {
		t.Fatalf("禁用 cursor 后应下发差量删除，实际 batch=%+v", second.Batch)
	}
	res2, warns2 := applyBatchForTest(t, writer, resolver, second.Batch)
	if err := e.render.States().RecordAck(dev.ID, second.Batch.Revision, res2); err != nil {
		t.Fatalf("RecordAck(2) 失败: %v", err)
	}

	if _, err := os.Stat(cursorSkill); !os.IsNotExist(err) {
		t.Fatalf("未改动的 Cursor skill 应被删除: %v", err)
	}
	if _, err := os.Stat(cursorRule); err != nil {
		t.Fatalf("被用户修改的 Cursor rule 应被保留: %v", err)
	}
	if !strings.Contains(strings.Join(warns2, "\n"), "不是未改动的 Dec 托管副本") {
		t.Fatalf("保留被改文件时应给出告警，实际 %v", warns2)
	}
	mcpBytes, err := os.ReadFile(cursorMCP)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mcpBytes), "dec-tool") || !strings.Contains(string(mcpBytes), `"mine"`) {
		t.Fatalf("Cursor mcp.json 应移除 dec-tool 且保留 mine，实际:\n%s", mcpBytes)
	}
	if _, err := os.Stat(claudeSkill); err != nil {
		t.Fatalf("未禁用的 Claude skill 不应受影响: %v", err)
	}

	// 3. 用回执中的新路径更新核对清单（与真实代理 applyBatch 后行为一致），再次对账应一轮收敛。
	nextChecks := append([]proto.ManifestEntry(nil), second.Checks...)
	ackByID := map[string]proto.AckResult{}
	for _, r := range res2 {
		if r.OK && r.Hash != "" && len(r.Paths) > 0 {
			ackByID[r.ID] = r
		}
	}
	for i := range nextChecks {
		if r, ok := ackByID[nextChecks[i].ID]; ok {
			nextChecks[i].Paths = r.Paths
			nextChecks[i].Hash = r.Hash
		}
	}
	third, err := e.render.Sync(dev, proto.SyncRequest{
		Manifest:       manifestFromChecks(t, nextChecks),
		GuardedDeletes: true,
	})
	if err != nil {
		t.Fatalf("第三次 Sync 失败: %v", err)
	}
	if third.Batch != nil {
		t.Fatalf("禁用生效后再次 Sync 应无变更，实际 batch=%+v", third.Batch)
	}
	want, err := e.render.RenderDevice(dev)
	if err != nil {
		t.Fatal(err)
	}
	if drift, err := e.render.States().Drift(dev.ID, want); err != nil || drift != 0 {
		t.Fatalf("禁用收敛后 drift=%d err=%v", drift, err)
	}

	// 4. 全部禁用：env 条目仍保留，IDE 条目全走 gone 删除。
	dev.DisabledHosts = []string{"antigravity", "claude", "codebuddy", "codex", "cursor", "with"}
	writeDevice(t, e.store, dev)
	allOff, err := e.render.RenderDevice(dev)
	if err != nil {
		t.Fatal(err)
	}
	if len(allOff.Files) != 1 || !strings.HasSuffix(allOff.Files[0].File.ID, "env/demo.env") {
		t.Fatalf("全部禁用 IDE 后应只保留 env 条目，实际 %+v", allOff.Files)
	}

	// 5. 重新启用 Cursor：skill 恢复落盘。
	dev.DisabledHosts = nil
	writeDevice(t, e.store, dev)
	reenable, err := e.render.Sync(dev, proto.SyncRequest{
		Manifest:       manifestFromChecks(t, third.Checks),
		GuardedDeletes: true,
	})
	if err != nil {
		t.Fatalf("重新启用后 Sync 失败: %v", err)
	}
	if reenable.DisabledHosts == nil || len(*reenable.DisabledHosts) != 0 {
		t.Fatalf("重新启用后 DisabledHosts 应为非 nil 空切片，实际 %v", reenable.DisabledHosts)
	}
	if reenable.Batch == nil || len(reenable.Batch.Files) == 0 {
		t.Fatalf("重新启用后应重新下发 files")
	}
	res4, _ := applyBatchForTest(t, writer, resolver, reenable.Batch)
	if err := e.render.States().RecordAck(dev.ID, reenable.Batch.Revision, res4); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cursorSkill); err != nil {
		t.Fatalf("重新启用后 Cursor skill 应恢复落盘: %v", err)
	}
}
