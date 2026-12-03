package cloudsvc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shichao402/Dec/internal/agent"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestMCPCannotManageSkillMirror(t *testing.T) {
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "test")
	for _, digest := range []string{"", "publish-digest"} {
		resp := h.postTLS(mcpRequest(t, proto.MethodSkillMirror, &proto.SkillMirrorRequest{Digest: digest}), cert)
		if resp.OK || resp.Code != proto.ErrForbidden {
			t.Fatalf("MCP can manage a source: %+v", resp)
		}
	}
}

func TestSkillMirrorObsidianProjectMCP(t *testing.T) {
	commit := os.Getenv("DEC_TEST_OBSIDIAN_COMMIT")
	if commit == "" {
		t.Skip("set DEC_TEST_OBSIDIAN_COMMIT to a full reviewed SHA")
	}
	h := newHarness(t, "1.0.0")
	cert := h.registerDevice("dev-a", "test")
	in := &proto.SkillMirrorRequest{Bundle: "obsidian-skills", Scope: "project", Source: proto.SkillMirrorSource{
		Repository: "obsidianmd/obsidian-skills", Directory: "plugins/obsidian/skills",
		Skills: []string{"obsidian-markdown", "obsidian-bases", "json-canvas"}, Commit: commit,
	}}
	resp := h.postTLS(adminRequest(t, proto.MethodSkillMirror, in), cert)
	if !resp.OK {
		t.Fatalf("preview via cloud admin: %s", resp.Error)
	}
	var preview proto.SkillMirrorPreview
	if err := json.Unmarshal(resp.Payload, &preview); err != nil || len(preview.Changes) < 3 {
		t.Fatalf("bad preview: %+v %v", preview, err)
	}
	in.Source, in.BaseRevision, in.Digest = preview.Source, preview.BaseRevision, preview.Digest
	if resp := h.postTLS(adminRequest(t, proto.MethodSkillMirror, in), cert); !resp.OK {
		t.Fatalf("publish via cloud admin: %s", resp.Error)
	}

	server := agent.NewMCPServer(agent.MCPServer{Call: func(_ context.Context, method proto.Method, payload json.RawMessage) (json.RawMessage, error) {
		r := h.postTLS(&proto.Request{Protocol: proto.Version, Method: method, Source: proto.SourceMCP, Payload: payload}, cert)
		if !r.OK {
			return nil, fmt.Errorf("MCP cloud request %s: %s", method, r.Error)
		}
		return r.Payload, nil
	}})
	a, b := mcp.NewInMemoryTransports()
	session, err := server.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "skill-mirror-test", Version: "1"}, nil)
	conn, err := client.Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	invoke := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		out, err := conn.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError {
			t.Fatalf("%s: %+v, %v", name, out, err)
		}
		return out
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	project := filepath.Join(root, "dec")
	other := filepath.Join(root, "other")
	for _, dir := range []string{project, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	invoke("dec_list_assets", nil)
	read := invoke("dec_read_asset", map[string]any{"bundle": in.Bundle})
	var snapshot struct {
		Mirror *proto.SkillMirrorSource         `json:"mirror"`
		Files  []struct{ Path, Content string } `json:"files"`
	}
	if err := json.Unmarshal([]byte(read.Content[0].(*mcp.TextContent).Text), &snapshot); err != nil || snapshot.Mirror == nil || snapshot.Mirror.Commit != commit {
		t.Fatalf("MCP did not expose locked mirror source: %v", err)
	}
	registered := invoke("dec_put_project", map[string]any{"device_id": "dev-a", "name": "dec", "path": project})
	var base proto.ProjectInfo
	if err := json.Unmarshal([]byte(registered.Content[0].(*mcp.TextContent).Text), &base); err != nil || base.ID == "" {
		t.Fatalf("MCP project registration: %+v, %v", base, err)
	}
	invoke("dec_put_project", map[string]any{"id": base.ID, "device_id": "dev-a", "name": "dec", "path": project, "bundles": []string{in.Bundle}})
	invoke("dec_put_project", map[string]any{"device_id": "dev-a", "name": "other", "path": other})
	invoke("dec_list_projects", nil)
	projects, err := h.srv.proj.OfDevice("dev-a")
	if err != nil || len(projects) != 2 {
		t.Fatalf("project registration was not persisted: %+v, %v", projects, err)
	}
	var local []agent.Project
	for _, p := range projects {
		local = append(local, agent.Project{ID: p.ID, Path: p.Path, AllowExternalDocuments: p.ID == base.ID})
	}
	dev := ssot.Device{ID: "dev-a", Kind: ssot.DeviceMine, UserBundles: []string{in.Bundle}}
	result, err := h.srv.Renderer().RenderDevice(dev)
	if err != nil || len(result.Alerts) > 0 {
		t.Fatalf("render project mirror: %+v, %v", result, err)
	}
	writer := agent.NewWriter(agent.NewResolver(home, local), home)
	writer.SetArchiveDir(t.TempDir())
	for _, f := range result.Files {
		for _, target := range f.File.Targets {
			if target.Plan != proto.PlanProject || target.ProjectID != projects[0].ID {
				t.Fatalf("unexpected mirror target: %+v", target)
			}
		}
		if _, err := writer.Apply(f.File); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range snapshot.Files {
		landed, err := os.ReadFile(filepath.Join(project, ".with", filepath.FromSlash(f.Path)))
		if filepath.ToSlash(f.Path) == "upstream/LICENSE" {
			if !os.IsNotExist(err) {
				t.Fatalf("repository license metadata should not land as a Skill: %v", err)
			}
		} else if len(f.Path) >= len("skills/") && f.Path[:len("skills/")] == "skills/" {
			if err != nil || string(landed) != f.Content {
				t.Fatalf("project file %s did not land in original form: %v", f.Path, err)
			}
		}
	}
	for _, dir := range []string{filepath.Join(other, ".with"), filepath.Join(home, ".bg-agent")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("unexpected writes outside the subscribed project: %s: %v", dir, err)
		}
	}
}
