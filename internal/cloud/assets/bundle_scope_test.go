package assets

import (
	"errors"
	"path"
	"slices"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestBundleScopeRequiresSinglePlaneAndCannotBeEditedInPlace(t *testing.T) {
	w, _ := newTestWriter(t)
	in := WriteAssetInput{Bundle: "scope", Files: skillFiles(), Author: author()}
	if _, err := w.WriteAsset(in); !errors.Is(err, ErrSchema) {
		t.Fatalf("implicit new scope should fail: %v", err)
	}
	in.Manifest = manifestFor(in.Bundle, ssot.PlaneProject, ssot.PlaneUser)
	if _, err := w.WriteAsset(in); !errors.Is(err, ErrSchema) {
		t.Fatalf("new mixed bundle should fail: %v", err)
	}
	in.Manifest = nil
	in.Scope = ssot.PlaneProject
	first, err := w.WriteAsset(in)
	if err != nil || first.Manifest.Scope != ssot.PlaneProject || first.Manifest.Items[0].Planes[0] != ssot.PlaneProject {
		t.Fatalf("new scope: %+v, %v", first, err)
	}
	in.Scope = ssot.PlaneUser
	if _, err := w.WriteAsset(in); !errors.Is(err, ssot.ErrConflict) {
		t.Fatalf("ordinary writes must not change installed scope: %v", err)
	}
	in.Scope = ""
	if _, err := w.WriteAsset(in); err != nil {
		t.Fatalf("inferred item structure should inherit the current plane: %v", err)
	}
	change := proto.BundleScopeRequest{Bundle: in.Bundle, Scope: "user"}
	preview, err := w.PreviewBundleScope(change)
	if err != nil {
		t.Fatal(err)
	}
	change.BaseRevision = preview.BaseRevision
	if _, err := w.MoveBundleScope(change, author()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RollbackAsset(RollbackInput{ID: in.Bundle, Commit: first.Revision, Author: author()}); !errors.Is(err, ssot.ErrConflict) {
		t.Fatalf("rollback must not restore old scope or subscriptions: %v", err)
	}
}

func TestMoveBundleScopeAtomicSubscriptions(t *testing.T) {
	w, _ := newTestWriter(t)
	bundle := "scope"
	devices := ssot.DeviceTable{Devices: []ssot.Device{
		{ID: "d1", Name: "one", UserBundles: []string{"unchanged"}}, {ID: "d2", Name: "two"}, {ID: "d3", Revoked: true},
	}}
	projects := ssot.ProjectTable{Projects: []ssot.Project{
		{ID: "p1", DeviceID: "d1", Bundles: []string{bundle, "unchanged"}}, {ID: "p2", DeviceID: "d2", Bundles: []string{bundle}},
	}}
	if _, err := w.store.Update(author(), func(tx *ssot.Tx) (string, error) {
		if err := tx.WriteJSON(ssot.FileDevices, devices); err != nil {
			return "", err
		}
		return "seed subscriptions", tx.WriteJSON(ssot.FileProjects, projects)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAsset(WriteAssetInput{Bundle: bundle, Scope: ssot.PlaneProject, Files: skillFiles(), Author: author()}); err != nil {
		t.Fatal(err)
	}
	move := proto.BundleScopeRequest{Bundle: bundle, Scope: "user"}
	preview, err := w.PreviewBundleScope(move)
	if err != nil || len(preview.Remove) != 2 || len(preview.Targets) != 2 || preview.Current != "project" {
		t.Fatalf("bad preview: %+v, %v", preview, err)
	}
	move.BaseRevision = preview.BaseRevision
	move.Targets = []string{"d3"}
	if _, err := w.MoveBundleScope(move, author()); !errors.Is(err, ErrSchema) || w.store.Head() != preview.BaseRevision {
		t.Fatalf("invalid target must not change the store: %v", err)
	}
	if _, err := w.EditFile(EditFileInput{Bundle: bundle, Path: "demo/SKILL.md", OldString: "Demo", NewString: "Example", Author: author()}); err != nil {
		t.Fatal(err)
	}
	move.Targets = []string{"d1"}
	if _, err := w.MoveBundleScope(move, author()); !errors.Is(err, ssot.ErrRevisionMismatch) {
		t.Fatalf("stale preview: %v", err)
	}
	preview, err = w.PreviewBundleScope(move)
	if err != nil {
		t.Fatal(err)
	}
	move.BaseRevision = preview.BaseRevision
	if _, err := w.MoveBundleScope(move, author()); err != nil {
		t.Fatal(err)
	}
	m, err := w.ReadManifest(bundle)
	if err != nil || m.Scope != ssot.PlaneUser || m.LandingEpoch == "" {
		t.Fatalf("new plane: %+v, %v", m, err)
	}
	d, err := ssot.ReadJSON[ssot.DeviceTable](w.store, ssot.FileDevices)
	if err != nil || !slices.Equal(d.Devices[0].UserBundles, []string{"unchanged", bundle}) || len(d.Devices[1].UserBundles) != 0 {
		t.Fatalf("devices after move: %+v, %v", d, err)
	}
	p, err := ssot.ReadJSON[ssot.ProjectTable](w.store, ssot.FileProjects)
	if err != nil || !slices.Equal(p.Projects[0].Bundles, []string{"unchanged"}) || len(p.Projects[1].Bundles) != 0 {
		t.Fatalf("projects after move: %+v, %v", p, err)
	}
}

func TestLegacyMixedBundleNeedsExplicitScope(t *testing.T) {
	w, _ := newTestWriter(t)
	bundle := "scope"
	manifest := manifestFor(bundle, ssot.PlaneUser, ssot.PlaneProject)
	if _, err := w.store.Update(author(), func(tx *ssot.Tx) (string, error) {
		dir := ssot.AssetDir(bundle)
		files := append(skillFiles(), AssetFile{Path: ssot.FileManifest, Content: manifest})
		for _, f := range files {
			if err := tx.WriteFile(path.Join(dir, f.Path), f.Content, 0o600); err != nil {
				return "", err
			}
		}
		return "seed historical bundle", nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAsset(WriteAssetInput{Bundle: bundle, Manifest: manifest, Files: skillFiles(), Author: author()}); err != nil {
		t.Fatalf("existing mixed bundle should still allow updates that retain the scope: %v", err)
	}
	change := proto.BundleScopeRequest{Bundle: bundle, Scope: "project"}
	preview, err := w.PreviewBundleScope(change)
	if err != nil || preview.Current != "" {
		t.Fatalf("legacy scope: %+v, %v", preview, err)
	}
	change.BaseRevision = preview.BaseRevision
	if _, err := w.MoveBundleScope(change, author()); err != nil {
		t.Fatal(err)
	}
}
