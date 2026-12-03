package assets

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

const testSkill = "---\nname: demo\ndescription: demo skill\n---\n{{secret:literal}} {{device:id}}\n"

type mirrorRoundTrip func(*http.Request) (*http.Response, error)

func (f mirrorRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type zipEntry struct {
	path string
	body string
	mode fs.FileMode
}

func mirrorZip(t *testing.T, src proto.SkillMirrorSource, entries ...zipEntry) []byte {
	t.Helper()
	_, repo, _ := strings.Cut(src.Repository, "/")
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, entry := range entries {
		h := &zip.FileHeader{Name: repo + "-" + src.Commit + "/" + entry.path, Method: zip.Deflate}
		h.SetMode(entry.mode)
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSkillMirrorPreviewPublishAndRollback(t *testing.T) {
	w, _ := newTestWriter(t)
	source := proto.SkillMirrorSource{Repository: "owner/repo", Directory: "plugin/skills", Skills: []string{"demo"}, Commit: strings.Repeat("a", 40)}
	entry := zipEntry{"plugin/skills/demo/SKILL.md", testSkill, 0o644}
	archive := mirrorZip(t, source, entry, zipEntry{"LICENSE", "test license", 0o644}, zipEntry{"plugin/skills/ignored/run.sh", "not selected", 0o755})
	originalHTTP := mirrorHTTP
	t.Cleanup(func() { mirrorHTTP = originalHTTP })
	mirrorHTTP = &http.Client{Transport: mirrorRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected upstream request: %s", r.URL)
		}
		var data []byte
		switch r.URL.Host {
		case "api.github.com":
			data = []byte(`{"sha":"` + source.Commit + `"}`)
		case "codeload.github.com":
			if r.URL.Path != "/owner/repo/zip/"+source.Commit {
				t.Fatalf("expected exact original commit: %s", r.URL)
			}
			data = archive
		default:
			t.Fatalf("unexpected host: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	in := proto.SkillMirrorRequest{Bundle: "mirror", Scope: "project", Source: source}
	in.Source.Commit = ""
	head := w.CurrentRevision()
	p, err := w.PreviewSkillMirror(t.Context(), in)
	if err != nil || p.Source.Commit != source.Commit || len(p.Changes) != 2 || p.Current != nil || head != w.CurrentRevision() {
		t.Fatalf("preview=%+v err=%v", p, err)
	}
	in.Source, in.Digest, in.BaseRevision = p.Source, p.Digest, p.BaseRevision
	archive = mirrorZip(t, source, zipEntry{entry.path, testSkill + "changed\n", 0o644})
	if _, err := w.PublishSkillMirror(t.Context(), in, author()); !errors.Is(err, ssot.ErrConflict) {
		t.Fatalf("mismatched review was not blocked: %v", err)
	}
	archive = mirrorZip(t, source, entry, zipEntry{"LICENSE", "test license", 0o644})
	first, err := w.PublishSkillMirror(t.Context(), in, author())
	if err != nil || first.Revision == head {
		t.Fatalf("publish=%+v err=%v", first, err)
	}
	if _, err := w.PublishSkillMirror(t.Context(), in, author()); !errors.Is(err, ssot.ErrRevisionMismatch) {
		t.Fatalf("stale review was not blocked: %v", err)
	}
	for _, mutate := range []func() error{
		func() error {
			_, err := w.EditFile(EditFileInput{Bundle: "mirror", Path: "skills/demo/SKILL.md", OldString: "literal", NewString: "something", Author: author()})
			return err
		},
		func() error {
			_, err := w.DeleteAsset(DeleteAssetInput{Bundle: "mirror", Path: "skills/demo"})
			return err
		},
		func() error { _, err := w.DeleteBundle(DeleteBundleInput{Bundle: "mirror"}); return err },
		func() error {
			_, err := w.WriteAsset(WriteAssetInput{Bundle: "mirror", Files: []AssetFile{{Path: "ordinary.md", Content: []byte("ordinary")}}})
			return err
		},
	} {
		if err := mutate(); !errors.Is(err, ErrReadOnlyMirror) {
			t.Fatalf("ordinary write did not reject mirror: %v", err)
		}
	}
	if refs, err := w.findAssetRefs("literal"); err != nil || len(refs) != 0 {
		t.Fatalf("mirror placeholders must not reference vault secrets: %v, %v", refs, err)
	}

	source.Commit = strings.Repeat("b", 40)
	archive = mirrorZip(t, source, zipEntry{entry.path, testSkill + "updated\n", 0o644})
	p, err = w.PreviewSkillMirror(t.Context(), proto.SkillMirrorRequest{Bundle: "mirror", Source: source})
	if err != nil || len(p.Changes) != 2 || p.Changes[0].Before == nil || p.Changes[0].After == nil || p.Changes[1].After != nil {
		t.Fatalf("update diff=%+v err=%v", p, err)
	}
	in.Source, in.Digest, in.BaseRevision = p.Source, p.Digest, p.BaseRevision
	if _, err := w.PublishSkillMirror(t.Context(), in, author()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RollbackAsset(RollbackInput{ID: "mirror", Commit: first.Revision, Author: author()}); err != nil {
		t.Fatal(err)
	}
	m, files, _, err := w.ReadBundle("mirror")
	if err != nil || m.Mirror.Commit == source.Commit || len(files) != 3 || string(files[1].Content) != testSkill {
		t.Fatalf("bad rollback state: %+v, %v", m, err)
	}
	if _, err := w.WriteAsset(WriteAssetInput{Bundle: "forged", Files: files, Manifest: files[0].Content}); !errors.Is(err, ErrReadOnlyMirror) {
		t.Fatalf("ordinary write accepted forged provenance: %v", err)
	}
}

func TestSkillMirrorRejectsUnsafeArchiveEntries(t *testing.T) {
	s := proto.SkillMirrorSource{Repository: "owner/repo", Directory: "skills", Skills: []string{"demo"}, Commit: strings.Repeat("a", 40)}
	for _, name := range []string{"tools/run.sh", "../steal.md", "references/CON.md", "references/read.md:stream", ".git/config.md"} {
		t.Run(name, func(t *testing.T) {
			archive := mirrorZip(t, s, zipEntry{"skills/demo/" + name, "text", 0o644})
			if _, err := readMirrorArchive(archive, s); err == nil {
				t.Fatal("invalid path accepted")
			}
		})
	}
	for _, mode := range []fs.FileMode{0o755, fs.ModeSymlink | 0o644} {
		archive := mirrorZip(t, s, zipEntry{"skills/demo/SKILL.md", testSkill, mode})
		if _, err := readMirrorArchive(archive, s); err == nil {
			t.Fatal("executable or symlink accepted")
		}
	}
}

func TestSkillMirrorRejectsHostExecutionFeatures(t *testing.T) {
	m := ssot.BundleManifest{Name: "mirror", Mirror: &proto.SkillMirrorSource{Repository: "owner/repo", Directory: ".", Skills: []string{"demo"}, Commit: strings.Repeat("a", 40)},
		Items: []ssot.ManifestItem{{Kind: ssot.KindSkill, Path: "skills/demo", Name: "demo", Planes: []ssot.Plane{ssot.PlaneProject}}}}
	for _, f := range []AssetFile{
		{Path: "skills/demo/SKILL.md", Content: []byte(strings.Replace(testSkill, "description:", "allowed-tools: Bash\ndescription:", 1))},
		{Path: "skills/demo/SKILL.md", Content: []byte(testSkill + "!`echo executable`\n")},
		{Path: "skills/demo/references/SKILL.md", Content: []byte(testSkill)},
	} {
		if err := validateMirror(m, []AssetFile{f}); !errors.Is(err, ErrSchema) {
			t.Fatalf("execution feature was not rejected: %q %v", f.Path, err)
		}
	}
}

// Optional network smoke test. Use an explicitly reviewed upstream commit.
func TestSkillMirrorOfficialObsidian(t *testing.T) {
	commit := os.Getenv("DEC_TEST_OBSIDIAN_COMMIT")
	if commit == "" {
		t.Skip("set DEC_TEST_OBSIDIAN_COMMIT to a full reviewed SHA")
	}
	w, _ := newTestWriter(t)
	in := proto.SkillMirrorRequest{Bundle: "obsidian-skills", Scope: "user", Source: proto.SkillMirrorSource{
		Repository: "obsidianmd/obsidian-skills", Directory: "plugins/obsidian/skills",
		Skills: []string{"obsidian-markdown", "obsidian-bases", "json-canvas"}, Commit: commit,
	}}
	p, err := w.PreviewSkillMirror(t.Context(), in)
	if err != nil || len(p.Changes) < 3 {
		t.Fatalf("official preview: %+v, %v", p, err)
	}
	in.Digest, in.BaseRevision = p.Digest, p.BaseRevision
	saved, err := w.PublishSkillMirror(t.Context(), in, author())
	if err != nil || len(saved.Manifest.Items) != 3 || saved.Manifest.Scope != ssot.PlaneUser {
		t.Fatalf("official snapshot was not published to the user plane in test SSOT: %+v, %v", saved, err)
	}
}
