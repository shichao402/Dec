package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/shichao402/Dec/internal/cloud/assets"
	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestRemoteProjectGrantSyncEndToEnd(t *testing.T) {
	dir := t.TempDir()
	store, err := ssot.Open(filepath.Join(dir, "ssot"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := render.New(render.Options{Store: store, StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	dev := ssot.Device{ID: "dev-1", Kind: ssot.DeviceMine, Name: "TestDev"}
	author := ssot.Author{Name: "dev-admin", Source: "admin"}

	_, err = assets.NewWriter(store).WriteAsset(assets.WriteAssetInput{
		Bundle: "proj-docs",
		Scope:  ssot.PlaneProject,
		Author: author,
		Files: []assets.AssetFile{
			{Path: "skills/hello/SKILL.md", Content: []byte("---\nname: hello\ndescription: Hello Skill\n---\n# Hello\n")},
			{Path: "rules/guide.mdc", Content: []byte("---\ndescription: Project guide\n---\n# Guide\n")},
		},
		Manifest: []byte(`name: proj-docs
scope: project
items:
  - kind: skill
    path: skills/hello
    name: hello
    planes: [project]
    host: [claude]
  - kind: rule
    path: rules/guide.mdc
    name: guide
    planes: [project]
    host: [claude]
`),
	})
	if err != nil {
		t.Fatal(err)
	}

	projects := render.NewProjectStore(store)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in proto.Request
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var response any
		var callErr error
		switch in.Method {
		case proto.MethodSync:
			var payload proto.SyncRequest
			if callErr = json.Unmarshal(in.Payload, &payload); callErr == nil {
				response, callErr = r.Sync(dev, payload)
			}
		case proto.MethodAck:
			var payload proto.AckRequest
			if callErr = json.Unmarshal(in.Payload, &payload); callErr == nil {
				callErr = r.States().RecordAck(dev.ID, payload.Revision, payload.Results)
			}
			response = proto.AckResponse{}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
			return
		}
		if callErr != nil {
			http.Error(w, callErr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(proto.Response{ID: in.ID, OK: true, Payload: mustJSON(t, response)})
	}))
	defer srv.Close()

	stateDir := t.TempDir()
	s, home := newTestSyncer(t, srv, nil)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	} else {
		t.Setenv("HOME", home)
	}
	s.opts.StateDir = stateDir
	s.opts.ReadProjects = func() ([]Project, error) { return LoadProjects(stateDir) }
	s.opts.SaveProjects = func(ps []Project) error { return SaveProjects(stateDir, ps) }
	s.writer.SetArchiveDir(stateDir)

	// 1. 主目录内项目：远程授权后自动写入 projects.json 并落地文件。
	insideProj := filepath.Join(home, "work-app")
	if err := os.MkdirAll(insideProj, 0o700); err != nil {
		t.Fatal(err)
	}
	pInside, err := projects.Put(proto.PutProjectRequest{
		DeviceID: dev.ID, Name: "work-app", Path: insideProj, Bundles: []string{"proj-docs"},
	}, author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projects.SetGrant(pInside.ID, ssot.ProjectGrant{Mode: ssot.ProjectGrantAuthorized}, author); err != nil {
		t.Fatal(err)
	}

	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(insideProj, ".claude", "skills", "hello", "SKILL.md")); err != nil {
		t.Fatalf("主目录内项目应已落地 SKILL.md: %v", err)
	}
	if gotHome, _ := r.States().HomeDir(dev.ID); gotHome != home {
		t.Fatalf("云端记录的 home_dir = %q，期望 %q", gotHome, home)
	}

	// 2. 主目录外项目未指定范围：代理应拒绝并把错误上报给云端。
	externalProj := filepath.Join(externalTestDir(t), "ext-app")
	if err := os.MkdirAll(externalProj, 0o700); err != nil {
		t.Fatal(err)
	}
	pExt, err := projects.Put(proto.PutProjectRequest{
		DeviceID: dev.ID, Name: "ext-app", Path: externalProj, Bundles: []string{"proj-docs"},
	}, author)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projects.SetGrant(pExt.ID, ssot.ProjectGrant{Mode: ssot.ProjectGrantAuthorized}, author); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	saved, _ := LoadProjects(stateDir)
	for _, p := range saved {
		if p.ID == pExt.ID {
			t.Fatal("未指定外部范围的项目不应被授权保存")
		}
	}
	states, _ := r.States().ProjectStates(dev.ID)
	var extErr string
	for _, st := range states {
		if st.ID == pExt.ID {
			extErr = st.Error
		}
	}
	if extErr == "" {
		t.Fatalf("云端应收到外部项目未选范围的错误原因，实际 states=%+v", states)
	}

	// 3. 补上外部授权范围（skills-and-rules）：授权生效并落地 skill 与 rule。
	time.Sleep(5 * time.Millisecond)
	if _, err := projects.SetGrant(pExt.ID, ssot.ProjectGrant{
		Mode: ssot.ProjectGrantAuthorized, ExternalScope: proto.ProjectSkillsAndRules,
	}, author); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".claude/skills/hello/SKILL.md", ".claude/rules/guide.mdc"} {
		if _, err := os.Stat(filepath.Join(externalProj, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("外部项目应已落地 %s: %v", rel, err)
		}
	}

	// 4. 同一时间戳已应用过后，本机手动撤销不应被旧指令反复覆盖。
	if err := s.SaveProjects([]Project{{ID: pInside.ID, Path: insideProj}}); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	afterLocal, _ := LoadProjects(stateDir)
	for _, p := range afterLocal {
		if p.ID == pExt.ID {
			t.Fatal("已应用过的旧授权时间戳不应覆盖本机手动撤销")
		}
	}

	// 5. 远程撤销：移除本机授权记录。
	time.Sleep(5 * time.Millisecond)
	if _, err := projects.SetGrant(pInside.ID, ssot.ProjectGrant{Mode: ssot.ProjectGrantRevoked}, author); err != nil {
		t.Fatal(err)
	}
	if err := s.syncOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	afterRevoke, _ := LoadProjects(stateDir)
	if len(afterRevoke) != 0 {
		t.Fatalf("远程撤销后本机 projects.json 应为空，实际 %+v", afterRevoke)
	}
}
