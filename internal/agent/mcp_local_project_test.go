package agent

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shichao402/Dec/internal/proto"
)

func TestMCPPrepareLocalProjectIsReadOnly(t *testing.T) {
	home, external := externalTestDir(t), filepath.Join(externalTestDir(t), "Project + notes")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(external, 0o700); err != nil {
		t.Fatal(err)
	}
	const id = "prj-obsidian"
	var existing []Project
	cloud := &fakeCloud{}
	const admin = "http://127.0.0.1:12345/admin"
	s := newTestSession(t, MCPServer{
		Call: cloud.call, Status: func() Status { return Status{DeviceID: "dev-a"} },
		LocalAdminURL: func() string { return admin },
		LocalProjects: func() ([]Project, error) { return append([]Project(nil), existing...), nil },
	})
	check := func(path string) *mcp.CallToolResult {
		t.Helper()
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "dec_prepare_local_project", Arguments: map[string]string{"id": id, "path": path},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	type result struct {
		DeviceID string                     `json:"device_id"`
		Outside  bool                       `json:"outside_home"`
		Ready    bool                       `json:"registered"`
		Link     string                     `json:"confirmation_url"`
		Scope    proto.ProjectDocumentScope `json:"external_scope"`
	}
	decode := func(res *mcp.CallToolResult) result {
		t.Helper()
		var out result
		if res.IsError || json.Unmarshal([]byte(contentText(res)), &out) != nil {
			t.Fatalf("unexpected result: %s", contentText(res))
		}
		return out
	}
	out := decode(check(external))
	if out.Ready || !out.Outside || out.DeviceID != "dev-a" || out.Scope != "" || len(existing) != 0 {
		t.Fatalf("unexpected unapproved result: %+v", out)
	}
	u, err := url.Parse(out.Link)
	if err != nil || u.Host != "127.0.0.1:12345" || u.Path != "/admin" || u.RawQuery != "" {
		t.Fatalf("unexpected local link: %q, %v", out.Link, err)
	}
	q, err := url.ParseQuery(u.RawFragment)
	if err != nil || q.Get("project_path") != external || q.Get("project_id") != id || len(q) != 2 {
		t.Fatalf("unexpected link arguments: %v, %v", q, err)
	}
	existing = []Project{{ID: id, Path: external, AllowExternalSkills: true}}
	if out = decode(check(external)); !out.Ready || out.Scope != proto.ProjectSkillsOnly || out.Link != "" {
		t.Fatalf("unexpected approved result: %+v", out)
	}
	if res := check(filepath.Dir(external)); !res.IsError {
		t.Fatal("the tool accepted moving an authorized ID to a new path")
	}
	if len(cloud.recorded()) != 0 {
		t.Fatalf("local preflight unexpectedly contacted the cloud: %+v", cloud.recorded())
	}
}
