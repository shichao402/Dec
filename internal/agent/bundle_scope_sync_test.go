package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/assets"
	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestBundleScopeSyncRetiresManagedCopiesBothWays(t *testing.T) {
	store, err := ssot.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	author := ssot.Author{Name: "test"}
	dev := ssot.Device{ID: "dev-1", Name: "test", Kind: ssot.DeviceMine}
	const bundle = "obsidian-skills"
	const skill = "skills/obsidian-markdown/SKILL.md"
	const raw = "---\nname: obsidian-markdown\ndescription: Obsidian Markdown fixture\n---\n{{secret:literal}} {{device:id}}\n"
	const manifest = `name: obsidian-skills
mirror:
  repository: obsidianmd/obsidian-skills
  directory: plugins/obsidian/skills
  skills: [obsidian-markdown]
  commit: 1234567890abcdef1234567890abcdef12345678
items:
  - kind: skill
    path: skills/obsidian-markdown
    name: obsidian-markdown
    planes: [project]
`
	if _, err := store.Update(author, func(tx *ssot.Tx) (string, error) {
		if err := tx.WriteJSON(ssot.FileDevices, ssot.DeviceTable{Devices: []ssot.Device{dev}}); err != nil {
			return "", err
		}
		dir := ssot.AssetDir(bundle)
		if err := tx.WriteFile(path.Join(dir, ssot.FileManifest), []byte(manifest), 0o600); err != nil {
			return "", err
		}
		return "seed legacy project mirror", tx.WriteFile(path.Join(dir, skill), []byte(raw), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	r, err := render.New(render.Options{Store: store, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in proto.Request
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload any
		var err error
		switch in.Method {
		case proto.MethodSync:
			var body proto.SyncRequest
			if err = json.Unmarshal(in.Payload, &body); err == nil {
				payload, err = r.Sync(dev, body) // Deliberately stale device from authentication.
			}
		case proto.MethodAck:
			var body proto.AckRequest
			if err = json.Unmarshal(in.Payload, &body); err == nil {
				err = r.States().RecordAck(dev.ID, body.Revision, body.Results)
			}
			payload = proto.AckResponse{}
		default:
			http.Error(w, "unexpected method", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(proto.Response{ID: in.ID, OK: true, Payload: mustJSON(t, payload)})
	}))
	defer srv.Close()
	s, home := newTestSyncer(t, srv, nil)
	projectStore := render.NewProjectStore(store)
	add := func(root string, subscribe bool) Project {
		t.Helper()
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		in := proto.PutProjectRequest{DeviceID: dev.ID, Path: root, Name: filepath.Base(root)}
		if subscribe {
			in.Bundles = []string{bundle}
		}
		p, err := projectStore.Put(in, author)
		if err != nil {
			t.Fatal(err)
		}
		return Project{ID: p.ID, Path: root, AllowExternalSkills: true}
	}
	inside := add(filepath.Join(home, "project"), true)
	outside := add(externalTestDir(t), true)
	unrelated := add(filepath.Join(home, "other"), false)
	s.SetProjects([]Project{inside, outside, unrelated})
	sync := func() {
		t.Helper()
		for i := 0; i < 2; i++ {
			if err := s.syncOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	file := func(root, host string) string { return filepath.Join(root, host, filepath.FromSlash(skill)) }
	check := func(file, want string) {
		t.Helper()
		got, err := os.ReadFile(file)
		if (want == "" && !os.IsNotExist(err)) || (want != "" && (err != nil || string(got) != want)) {
			t.Fatalf("%s: got %q, %v; want %q", file, got, err, want)
		}
	}
	move := func(scope, target string) {
		t.Helper()
		w := assets.NewWriter(store)
		in := proto.BundleScopeRequest{Bundle: bundle, Scope: scope}
		p, err := w.PreviewBundleScope(in)
		if err != nil {
			t.Fatal(err)
		}
		in.BaseRevision, in.Targets = p.BaseRevision, []string{target}
		if _, err := w.MoveBundleScope(in, author); err != nil {
			t.Fatal(err)
		}
	}
	user := hosts["with"].userDir
	sync()
	check(file(inside.Path, ".agent"), raw)
	check(file(outside.Path, ".agent"), raw)
	check(file(unrelated.Path, ".agent"), "")
	check(file(home, user), "")
	local := file(inside.Path, ".cursor")
	if err := os.WriteFile(local, []byte("local project edits"), 0o600); err != nil {
		t.Fatal(err)
	}
	move("user", dev.ID)
	oldClient, err := r.Sync(dev, proto.SyncRequest{})
	if err != nil || oldClient.Batch == nil || len(oldClient.Batch.Deletes) != 0 {
		t.Fatalf("an older agent must not receive unguarded migration deletes: %+v, %v", oldClient, err)
	}
	sync()
	check(file(home, user), raw)
	check(file(inside.Path, ".agent"), "")
	check(file(outside.Path, ".agent"), "")
	check(local, "local project edits")
	if _, err := projectStore.Put(proto.PutProjectRequest{ID: unrelated.ID, DeviceID: dev.ID, Path: unrelated.Path, Bundles: []string{bundle}}, author); err == nil {
		t.Fatal("project must not subscribe to a user-plane bundle")
	}
	local = file(home, ".cursor")
	if err := os.WriteFile(local, []byte("local global edits"), 0o600); err != nil {
		t.Fatal(err)
	}
	move("project", outside.ID)
	sync()
	check(file(home, user), "")
	check(local, "local global edits")
	check(file(inside.Path, ".agent"), "")
	check(file(outside.Path, ".agent"), raw)
	check(file(unrelated.Path, ".agent"), "")
	if _, err := projectStore.SetSubscriptions(dev.ID, []string{bundle}, author); err == nil {
		t.Fatal("device must not subscribe to a project-plane bundle")
	}
}
