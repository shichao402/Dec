package render_test

import (
	"path"
	"path/filepath"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestSkillMirrorNeverExpandsTemplatesOrFallsBackToUser(t *testing.T) {
	e := newTestEnv(t)
	const bundle = "example-mirror"
	const raw = "---\nname: demo\ndescription: demo skill\n---\n{{secret:does-not-exist}} {{device.name}}\n"
	const manifest = `name: example-mirror
mirror:
  repository: owner/repo
  directory: .
  skills: [demo]
  commit: 1234567890abcdef1234567890abcdef12345678
items:
  - kind: skill
    path: skills/demo
    name: demo
    planes: [project]
`
	_, err := e.store.Update(ssot.Author{Name: "test"}, func(tx *ssot.Tx) (string, error) {
		dir := ssot.AssetDir(bundle)
		if err := tx.WriteFile(path.Join(dir, ssot.FileManifest), []byte(manifest), 0o600); err != nil {
			return "", err
		}
		return "store mirror test fixture", tx.WriteFile(path.Join(dir, "skills/demo/SKILL.md"), []byte(raw), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	dev := ssot.Device{ID: "dev", Kind: ssot.DeviceMine, Name: "device name", UserBundles: []string{bundle}}
	e.registerDevice(t, ssot.Device{ID: dev.ID, Kind: dev.Kind})
	projects := render.NewProjectStore(e.store)
	if _, err := projects.SetSubscriptions(dev.ID, []string{bundle}, ssot.Author{Name: "test"}); err == nil {
		t.Fatal("user-plane subscription unexpectedly accepted a project-only mirror")
	}
	p, err := projects.Put(proto.PutProjectRequest{DeviceID: dev.ID, Name: "dec",
		Path: filepath.Join(e.home, "dec"), Bundles: []string{bundle}}, ssot.Author{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.render.RenderDevice(dev)
	if err != nil || len(r.Alerts) != 0 || len(r.Files) != 1 {
		t.Fatalf("render mirror: %+v, %v", r, err)
	}
	f := r.Files[0].File
	if f.Secret || f.Content != raw || len(f.Targets) == 0 {
		t.Fatalf("mirror should be unmodified and nonsecret: %+v", f)
	}
	for _, target := range f.Targets {
		if target.Plan != proto.PlanProject || target.ProjectID != p.ID {
			t.Fatalf("unexpected non-project target: %+v", target)
		}
	}
}
