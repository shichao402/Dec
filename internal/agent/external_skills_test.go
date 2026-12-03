package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/shichao402/Dec/internal/proto"
	"github.com/shichao402/Dec/internal/sysproc"
)

func externalTestDir(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExternalDocumentApprovalIsLocalAndScoped(t *testing.T) {
	home, outside := externalTestDir(t), externalTestDir(t)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	} else {
		t.Setenv("HOME", home)
	}
	p := Project{ID: "p", Path: outside}
	state := t.TempDir()
	if err := SaveProjects(state, []Project{p}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("registered without approval: %v", err)
	}
	if err := SaveProjects(state, []Project{{ID: "p", Path: filepath.Join(outside, "missing"), AllowExternalDocuments: true}}); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("registered a nonexistent directory: %v", err)
	}
	p.AllowExternalDocuments = true
	if err := SaveProjects(state, []Project{p}); err != nil {
		t.Fatal(err)
	}
	local, err := LoadProjects(state)
	if err != nil || len(local) != 1 || local[0] != p {
		t.Fatalf("local approval not preserved: %+v, %v", local, err)
	}
	if projected := LocalProjects(local); len(projected) != 1 || projected[0].ExternalDocuments != "" {
		t.Fatalf("local grant included in the generic projection: %+v", projected)
	}
	r := NewResolver(home, local)
	w := NewWriter(r, home)
	w.SetArchiveDir(state)
	target := proto.Target{Plan: proto.PlanProject, ProjectID: p.ID, ProjectPath: p.Path, Root: "with", Path: "rules/style.mdc"}
	file := proto.File{ID: "style", Format: proto.FormatWhole, Targets: []proto.Target{target}, Content: "literal rule"}
	legacy := Project{ID: p.ID, Path: p.Path, AllowExternalSkills: true}
	if _, err := NewResolver(home, []Project{legacy}).Resolve(target); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("old skill approval also granted Rules: %v", err)
	}
	moved := target
	moved.ProjectPath = filepath.Join(outside, "different")
	if _, err := r.Resolve(moved); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("cloud changed the local binding: %v", err)
	}
	for _, path := range []string{FileMCP, "env/test.env", "skills/demo/../outside.md", "skills/demo/tool.exe", "skills/demo/a.md:stream", "rules/style.json"} {
		unsafe := target
		unsafe.Path = path
		if _, err := r.Resolve(unsafe); !errors.Is(err, ErrNotAllowed) {
			t.Fatalf("unsafe external path %q accepted: %v", path, err)
		}
	}
	file.Secret = true
	if _, err := w.Apply(file); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("external secret accepted: %v", err)
	}
	file.Secret = false
	abs := filepath.Join(outside, ".with", filepath.FromSlash(target.Path))
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("manual"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(file); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("unmanaged file overwritten: %v", err)
	}
	if _, err := w.hashLanding(file.ID, abs, file.Format, ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unmanaged file hashed: %v", err)
	}
	fileDelete := file
	fileDelete.Targets = []proto.Target{{Plan: proto.PlanUser, Path: abs}}
	if _, err := w.Remove(fileDelete); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(abs); err != nil || string(got) != "manual" {
		t.Fatalf("unmanaged file lost: %q, %v", got, err)
	}
	if err := os.Remove(abs); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(file); err != nil {
		t.Fatal(err)
	}
	w = NewWriter(r, home) // Ownership survives a restart.
	w.SetArchiveDir(state)
	file.Content = "updated rule"
	if _, err := w.Apply(file); err != nil {
		t.Fatal(err)
	}
	if h, err := w.hashLanding(file.ID, abs, file.Format, ""); err != nil || h != hashOf([]byte(file.Content)) {
		t.Fatalf("owned file hash: %q, %v", h, err)
	}
	if _, err := w.hashLanding("wrong-id", abs, file.Format, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("another asset was allowed to hash this file: %v", err)
	}
	scope := &proto.ProjectDocuments{Projects: LocalProjects(local)}
	if err := os.WriteFile(abs, []byte("local edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if removed, err := w.reconcileExternalDocuments(scope); err != nil || len(removed) != 0 {
		t.Fatalf("cleanup of edited document: %v, %v", removed, err)
	}
	if got, err := os.ReadFile(abs); err != nil || string(got) != "local edit" {
		t.Fatalf("edited file lost: %q, %v", got, err)
	}
}

func TestExternalDocumentRetirementAndRevocation(t *testing.T) {
	home, a, b := externalTestDir(t), externalTestDir(t), externalTestDir(t)
	projects := []Project{{ID: "a", Path: a, AllowExternalDocuments: true}, {ID: "b", Path: b, AllowExternalDocuments: true}}
	state := t.TempDir()
	w := NewWriter(NewResolver(home, projects), home)
	w.SetArchiveDir(state)
	f := proto.File{ID: "asset:obsidian:skills/demo/SKILL.md", Format: proto.FormatWhole, Content: "original"}
	for _, p := range projects {
		f.Targets = append(f.Targets, proto.Target{Plan: proto.PlanProject, ProjectID: p.ID, ProjectPath: p.Path, Root: "with", Path: "skills/demo/SKILL.md"})
	}
	if _, err := w.Apply(f); err != nil {
		t.Fatal(err)
	}
	scope := &proto.ProjectDocuments{Projects: LocalProjects(projects), Files: []proto.ProjectDocument{{ID: f.ID, Targets: f.Targets[1:]}}}
	absA := filepath.Join(a, ".agent", "skills", "demo", "SKILL.md")
	absB := filepath.Join(b, ".agent", "skills", "demo", "SKILL.md")
	w.SetArchiveDir(state)
	if removed, err := w.reconcileExternalDocuments(scope); err != nil || len(removed) != 1 || removed[0] != absA {
		t.Fatalf("unsubscribing only A: %+v %v", removed, err)
	}
	if _, err := os.Stat(absA); !os.IsNotExist(err) {
		t.Fatalf("A still exists: %v", err)
	}
	w = NewWriter(NewResolver(home, projects[:1]), home)
	w.SetArchiveDir(state)
	if _, err := w.hashLanding(f.ID, absB, f.Format, ""); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("revoked directory remained readable: %v", err)
	}
	scope.Files = nil // Even a stale response after revocation cannot delete B.
	if removed, err := w.reconcileExternalDocuments(scope); len(removed) != 0 || err != nil {
		t.Fatalf("revoked scope was accessed: %v, %v", removed, err)
	}
	if got, err := os.ReadFile(absB); err != nil || string(got) != f.Content {
		t.Fatalf("revoked file lost: %q, %v", got, err)
	}
}

func TestExternalWithSkillMigration(t *testing.T) {
	for _, tc := range []struct {
		name, oldContent string
		wantRemoved      bool
	}{{"unchanged", "original", true}, {"edited", "local edit", false}} {
		t.Run(tc.name, func(t *testing.T) {
			home, outside := externalTestDir(t), externalTestDir(t)
			p := Project{ID: "p", Path: outside, AllowExternalDocuments: true}
			w := NewWriter(NewResolver(home, []Project{p}), home)
			w.SetArchiveDir(t.TempDir())
			target := proto.Target{Plan: proto.PlanProject, ProjectID: p.ID, ProjectPath: p.Path, Root: "with", Path: "skills/demo/SKILL.md"}
			f := proto.File{ID: "demo", Format: proto.FormatWhole, Targets: []proto.Target{target}, Content: "original"}
			previous := filepath.Join(outside, ".with", filepath.FromSlash(target.Path))
			if err := writeFileAtomic(previous, []byte(tc.oldContent), 0o600); err != nil {
				t.Fatal(err)
			}
			data, err := jsonMarshalIndent(externalReceipt{ID: f.ID, Path: previous, Hash: hashOf([]byte(f.Content)), Target: target})
			if err != nil {
				t.Fatal(err)
			}
			if err := writeFileAtomic(w.receiptPath(previous), data, 0o600); err != nil {
				t.Fatal(err)
			}
			scope := &proto.ProjectDocuments{Projects: LocalProjects([]Project{p}), Files: []proto.ProjectDocument{{ID: f.ID, Targets: f.Targets}}}
			if removed, err := w.reconcileExternalDocuments(scope); err != nil || len(removed) != 0 {
				t.Fatalf("previous skill retired before new landing: %v, %v", removed, err)
			}
			if _, err := w.Apply(f); err != nil {
				t.Fatal(err)
			}
			current := filepath.Join(outside, ".agent", filepath.FromSlash(target.Path))
			if got, err := os.ReadFile(current); err != nil || string(got) != f.Content {
				t.Fatalf("new landing: %q, %v", got, err)
			}
			if removed, err := w.reconcileExternalDocuments(scope); err != nil || (len(removed) == 1) != tc.wantRemoved {
				t.Fatalf("reconciling old skill: %v, %v", removed, err)
			}
			if got, err := os.ReadFile(previous); tc.wantRemoved && !os.IsNotExist(err) || !tc.wantRemoved && (err != nil || string(got) != tc.oldContent) {
				t.Fatalf("old landing: %q, %v", got, err)
			}
		})
	}
}

func TestExternalDocumentRejectsLinkedHost(t *testing.T) {
	home, outside, other := externalTestDir(t), externalTestDir(t), externalTestDir(t)
	link := filepath.Join(outside, ".agent")
	if runtime.GOOS == "windows" {
		if output, err := sysproc.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, other).CombinedOutput(); err != nil {
			t.Fatalf("creating test junction: %v %s", err, output)
		}
		t.Cleanup(func() { _ = os.Remove(link) })
	} else if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	p := Project{ID: "p", Path: outside, AllowExternalDocuments: true}
	f := proto.File{ID: "demo", Format: proto.FormatWhole, Content: "cannot escape", Targets: []proto.Target{
		{Plan: proto.PlanProject, ProjectID: p.ID, ProjectPath: p.Path, Root: "with", Path: "skills/demo/SKILL.md"},
	}}
	w := NewWriter(NewResolver(home, []Project{p}), home)
	w.SetArchiveDir(t.TempDir())
	if _, err := w.Apply(f); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("host junction was not blocked: %v", err)
	}
	if err := validateExternalProject(link); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("project junction was not blocked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(other, "skills")); !os.IsNotExist(err) {
		t.Fatalf("external write escaped: %v", err)
	}
}
