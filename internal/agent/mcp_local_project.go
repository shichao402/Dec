package agent

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP can prepare a registration, but only the device's management page or
// CLI can change its filesystem authority. The link carries a proposal only.
func addLocalProjectTool(srv *mcp.Server, opts MCPServer) {
	srv.AddTool(&mcp.Tool{
		Name: "dec_prepare_local_project",
		Description: "预检这台设备上的项目 ID 和绝对路径。只读，无副作用。" +
			"返回当前登记与可用范围；尚未登记会给出本机管理页确认链接，打开链接不会自动登记或授权。" +
			"登记确认后，再用 dec_put_project 调整云端订阅，不会把项目资产装到全局。",
		InputSchema: objectSchema(map[string]any{
			"id":   strProp("云端项目 ID，可从 dec_list_projects 或 dec_put_project 得到"),
			"path": strProp("项目在这台设备上的实际绝对路径"),
		}, "id", "path"),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if opts.LocalProjects == nil || opts.Status == nil {
			return toolError("代理未配置本机项目登记入口"), nil
		}
		var in Project
		if err := json.Unmarshal(req.Params.Arguments, &in); err != nil ||
			strings.ContainsFunc(in.ID+in.Path, unicode.IsControl) || len(in.ID) > 128 || len(in.Path) > 4096 {
			return toolError("项目 ID 或路径无效"), nil
		}
		clean, err := normalizeProjects([]Project{{ID: in.ID, Path: in.Path}})
		if err != nil {
			return toolError(err.Error()), nil
		}
		p := clean[0]
		home, err := HomeDir()
		if err != nil {
			return toolError("无法读取本机用户目录"), nil
		}
		external := !isWithin(home, p.Path)
		if external {
			err = validateExternalProject(p.Path)
		} else {
			err = checkProjectRoot(home, p.Path)
		}
		if err != nil {
			return toolError(err.Error()), nil
		}
		projects, err := opts.LocalProjects()
		if err != nil {
			return toolError("无法读取本机项目登记：" + err.Error()), nil
		}
		out := map[string]any{"id": p.ID, "path": p.Path, "outside_home": external}
		state := opts.Status()
		out["device_id"] = state.DeviceID
		for _, existing := range projects {
			if existing.ID != p.ID {
				continue
			}
			if rel, err := filepath.Rel(existing.Path, p.Path); err != nil || rel != "." {
				return toolError("该项目 ID 已登记到另一目录。请先在本机管理页核对现有登记，不会自动覆盖。"), nil
			}
			if !external || existing.externalScope() != "" {
				out["registered"] = true
				if external {
					out["external_scope"] = existing.externalScope()
				}
				data, _ := json.Marshal(out)
				return toolResult(data), nil
			}
			break
		}
		base := ""
		if opts.LocalAdminURL != nil {
			base = opts.LocalAdminURL()
		}
		if base == "" {
			return toolError("本机管理页未启动"), nil
		}
		q := url.Values{"project_id": {p.ID}, "project_path": {p.Path}}
		// Keep local paths out of HTTP access logs and referrer URLs.
		out["registered"] = false
		out["confirmation_url"] = base + "#" + q.Encode()
		data, _ := json.Marshal(out)
		return toolResult(data), nil
	})
}
