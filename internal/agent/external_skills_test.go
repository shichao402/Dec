package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shichao402/Dec/internal/proto"
)

func TestExternalSkillApprovalIsLocalAndScoped(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	p := Project{ID: "p", Path: outside}
	target := proto.Target{Plan: proto.PlanProject, ProjectID: p.ID, Root: "with", Path: "skills/demo/SKILL.md"}
	file := proto.File{ID: "demo", Format: proto.FormatWhole, Targets: []proto.Target{target}, Content: "literal skill"}
	if _, err := NewWriter(NewResolver(home, []Project{p}), home).Apply(file); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("unapproved project wrote a Skill: %v", err)
	}
	p.AllowExternalSkills = true
	state := t.TempDir()
	if err := SaveProjects(state, []Project{p}); err != nil {
		t.Fatal(err)
	}
	local, err := LoadProjects(state)
	if err != nil || len(local) != 1 || local[0] != p {
		t.Fatalf("local opt-in not preserved: %+v, %v", local, err)
	}
	if projected := LocalProjects(local); len(projected) != 1 || projected[0].ID != p.ID || projected[0].Path != p.Path {
		t.Fatalf("unexpected protocol projection: %+v", projected)
	}
	r := NewResolver(home, local)
	w := NewWriter(r, home)
	for _, path := range []string{"rules/not-a-skill.md", FileMCP, "skills/demo/../outside.md", "skills/demo/tool.exe", "skills/demo/a.md:stream"} {
		modified := target
		modified.Path = path
		if _, err := r.Resolve(modified); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("invalid external path %q accepted: %v", path, err)
		}
	}
	file.Secret = true
	if _, err := w.Apply(file); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("external secret was accepted: %v", err)
	}
	file.Secret = false
	res, err := w.Apply(file)
	if err != nil || len(res.Paths) != 1 {
		t.Fatalf("external skill was not applied: %+v, %v", res, err)
	}
	file.Content = "updated skill"
	if res, err = w.Apply(file); err != nil {
		t.Fatalf("external skill update failed: %v", err)
	}
	abs := filepath.Join(outside, ".with", "skills", "demo", "SKILL.md")
	if h, err := r.hashLanding(abs, proto.FormatWhole, ""); err != nil || h != hashOf([]byte(file.Content)) {
		t.Fatalf("external skill hash: %s, %v", h, err)
	}
	unrelated := filepath.Join(outside, "do-not-delete.md")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	file.Targets = []proto.Target{{Plan: proto.PlanUser, Path: unrelated}, {Plan: proto.PlanUser, Path: abs}}
	if res, err := w.Remove(file); err != nil || len(res.Paths) != 1 || res.Paths[0] != abs {
		t.Fatalf("external cleanup: %+v, %v", res, err)
	}
	if _, err := os.Stat(abs); !os.IsNotExist(err) {
		t.Fatalf("skill was not removed: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("external cleanup removed a non-Skill: %v", err)
	}
}

func TestExternalSkillDoesNotFollowHostLinks(t *testing.T) {
	home, outside, other := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.Symlink(other, filepath.Join(outside, ".with")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	p := Project{ID: "p", Path: outside, AllowExternalSkills: true}
	file := proto.File{Format: proto.FormatWhole, Targets: []proto.Target{
		{Plan: proto.PlanProject, ProjectID: p.ID, Root: "with", Path: "skills/demo/SKILL.md"},
	}, Content: "must not escape"}
	if _, err := NewWriter(NewResolver(home, []Project{p}), home).Apply(file); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("link was not blocked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "skills")); !os.IsNotExist(err) {
		t.Fatalf("external write escaped to a link target: %v", err)
	}
}
