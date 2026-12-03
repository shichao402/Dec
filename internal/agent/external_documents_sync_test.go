package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/assets"
	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestExternalDocumentsCloudAgentSync(t *testing.T) {
	dir := t.TempDir()
	store, err := ssot.Open(filepath.Join(dir, "ssot"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := render.New(render.Options{Store: store, StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	d := ssot.Device{ID: "dev-1", Kind: ssot.DeviceMine, UserBundles: []string{"docs"}}
	author := ssot.Author{Name: "test"}
	const rule = "---\ndescription: Test project guideline\n---\n# Rule\n"
	const skill = "---\nname: demo\ndescription: Test Skill\n---\n# Skill\n"
	_, err = assets.NewWriter(store).WriteAsset(assets.WriteAssetInput{
		Bundle: "docs", Author: author,
		Files: []assets.AssetFile{
			{Path: "skills/demo/SKILL.md", Content: []byte(skill)},
			{Path: "rules/style.mdc", Content: []byte(rule)},
		},
		Manifest: []byte(`name: docs
items:
  - kind: skill
    path: skills/demo
    name: demo
    planes: [project]
    host: [with]
  - kind: rule
    path: rules/style.mdc
    name: style
    planes: [project]
    host: [with]
`),
	})
	if err != nil {
		t.Fatal(err)
	}
	projects := render.NewProjectStore(store)
	projectDir := func() string {
		if parent := os.Getenv("DEC_TEST_EXTERNAL_DOCUMENT_PARENT"); parent != "" {
			dir, err := os.MkdirTemp(parent, "dec-project-sync-test-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return dir
		}
		return externalTestDir(t)
	}
	a, b := projectDir(), projectDir()
	put := func(id, p string, subscribe bool) ssot.Project {
		t.Helper()
		in := proto.PutProjectRequest{ID: id, DeviceID: d.ID, Path: p, Name: filepath.Base(p)}
		if subscribe {
			in.Bundles = []string{"docs"}
		}
		out, err := projects.Put(in, author)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	aProject := put("", a, true)
	bProject := put("", b, false)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in proto.Request
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var response any
		var err error
		switch in.Method {
		case proto.MethodSync:
			var payload proto.SyncRequest
			if err = json.Unmarshal(in.Payload, &payload); err == nil {
				response, err = r.Sync(d, payload)
			}
		case proto.MethodAck:
			var payload proto.AckRequest
			if err = json.Unmarshal(in.Payload, &payload); err == nil {
				err = r.States().RecordAck(d.ID, payload.Revision, payload.Results)
			}
			response = proto.AckResponse{}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(proto.Response{ID: in.ID, OK: true, Payload: mustJSON(t, response)})
	}))
	defer srv.Close()
	s, home := newTestSyncer(t, srv, nil)
	s.SetProjects([]Project{
		{ID: aProject.ID, Path: a, AllowExternalDocuments: true},
		{ID: bProject.ID, Path: b, AllowExternalDocuments: true},
	})
	sync := func() {
		t.Helper()
		if err := s.syncOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(p string, want bool) {
		t.Helper()
		for _, file := range []string{".agent/skills/demo/SKILL.md", ".with/rules/style.mdc"} {
			name := filepath.Join(p, filepath.FromSlash(file))
			_, err := os.Stat(name)
			if want && err != nil || !want && !os.IsNotExist(err) {
				t.Fatalf("%s should exist=%v: %v", name, want, err)
			}
		}
	}
	sync()
	sync() // Fetch the checks from the acknowledged write.
	check(a, true)
	check(b, false)
	check(home, false)
	bProject = put(bProject.ID, b, true)
	sync() // A matching content hash for A must not suppress a new target for B.
	sync()
	check(a, true)
	check(b, true)
	put(aProject.ID, a, false)
	sync()
	sync()
	check(a, false)
	check(b, true)
	checks, _ := s.Checks()
	if len(checks) != 2 {
		t.Fatalf("expected two acknowledged documents for B: %+v", checks)
	}
	for _, c := range checks {
		if len(c.Paths) != 1 || !isWithin(b, c.Paths[0]) {
			t.Fatalf("retired project still in checks: %+v", c)
		}
	}
	moved := projectDir()
	put(bProject.ID, moved, true)
	sync()
	check(b, true) // Path disagreement must also not delete the old directory's files.
	check(moved, false)
}
