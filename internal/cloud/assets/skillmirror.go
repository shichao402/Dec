package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

var ErrReadOnlyMirror = errors.New("third-party skill mirror is read-only")

// ReadBundle reads the manifest and its files under one SSOT snapshot. In
// particular, a writer must never swap files between the provenance check and
// render, or third-party bytes could be processed as first-party templates.
func (w *Writer) ReadBundle(bundle string) (manifest ssot.BundleManifest, files []AssetFile, revision string, err error) {
	err = w.store.ReadSnapshot(func() error {
		revision = w.store.Head()
		manifest, err = w.ReadManifest(bundle)
		if err != nil {
			return err
		}
		files, err = w.ReadBundleFiles(bundle)
		return err
	})
	return
}

func ensureOwnBundle(tx *ssot.Tx, bundle string) error {
	m, err := ssot.ReadYAML[ssot.BundleManifest](tx.Store(), path.Join(ssot.AssetDir(bundle), ssot.FileManifest))
	if errors.Is(err, ssot.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if m.Mirror != nil {
		return ErrReadOnlyMirror
	}
	return nil
}

func mirrorOwnership(current, next ssot.BundleManifest) error {
	if current.Name == "" || current.Mirror == nil && next.Mirror == nil {
		return nil
	}
	if current.Mirror != nil && next.Mirror != nil && current.Mirror.Repository == next.Mirror.Repository {
		return nil
	}
	return fmt.Errorf("%w: bundle %q 已有不同的所有者，请另取 bundle 名称", ssot.ErrConflict, next.Name)
}

func (w *Writer) skillMirrorCandidate(ctx context.Context, in proto.SkillMirrorRequest, scope ssot.Plane) (ssot.BundleManifest, []AssetFile, string, error) {
	var m ssot.BundleManifest
	if err := ssot.ValidateBundle(in.Bundle); err != nil {
		return m, nil, "", err
	}
	s, err := normalizeMirrorSource(in.Source)
	if err != nil {
		return m, nil, "", err
	}
	s, files, err := fetchMirror(ctx, s)
	if err != nil {
		return m, nil, "", err
	}
	m = ssot.BundleManifest{Name: in.Bundle, Scope: scope, Mirror: &s}
	for _, name := range s.Skills {
		m.Items = append(m.Items, ssot.ManifestItem{Kind: ssot.KindSkill, Name: name, Path: "skills/" + name, Planes: []ssot.Plane{scope}})
	}
	if err := validateManifest(m, files); err != nil {
		return m, nil, "", err
	}
	// The canonical candidate fingerprint includes every byte, path, and the
	// selected source metadata, not just the ref or a list of file names.
	data, err := json.Marshal(struct {
		Manifest ssot.BundleManifest
		Files    []AssetFile
	}{m, files})
	if err != nil {
		return m, nil, "", err
	}
	return m, files, ssot.SumHex(data), nil
}

func mirrorScope(current ssot.BundleManifest, requested string) (ssot.Plane, error) {
	scope := ssot.Plane(requested)
	old := current.DistributionScope()
	if scope == "" && current.Mirror != nil {
		scope = old
	}
	if !scope.Valid() {
		return "", fmt.Errorf("%w: 导入镜像时必须选择项目平面或用户平面", ErrSchema)
	}
	if current.Mirror != nil && old != scope {
		return "", fmt.Errorf("%w: 更新来源不能切换分发平面，请使用分发平面变更", ssot.ErrConflict)
	}
	return scope, nil
}

func (w *Writer) PreviewSkillMirror(ctx context.Context, in proto.SkillMirrorRequest) (*proto.SkillMirrorPreview, error) {
	current, old, revision, err := w.ReadBundle(in.Bundle)
	if err != nil && !errors.Is(err, ssot.ErrNotFound) {
		return nil, err
	}
	scope, err := mirrorScope(current, in.Scope)
	if err != nil {
		return nil, err
	}
	m, files, digest, err := w.skillMirrorCandidate(ctx, in, scope)
	if err != nil {
		return nil, err
	}
	if err := mirrorOwnership(current, m); err != nil {
		return nil, err
	}
	return &proto.SkillMirrorPreview{Bundle: in.Bundle, Scope: string(scope), Source: *m.Mirror, Current: current.Mirror,
		Digest: digest, BaseRevision: revision, Changes: mirrorChanges(old, files)}, nil
}

func (w *Writer) PublishSkillMirror(ctx context.Context, in proto.SkillMirrorRequest, author ssot.Author) (*WriteAssetOutput, error) {
	if in.Source.Commit == "" || in.BaseRevision == "" || len(in.Digest) != len(ssot.Prefix)+64 {
		return nil, fmt.Errorf("%w: 必须先预览，再提交预览给出的 SHA、摘要及 base_revision", ErrSchema)
	}
	current, err := w.ReadManifest(in.Bundle)
	if err != nil && !errors.Is(err, ssot.ErrNotFound) {
		return nil, err
	}
	scope, err := mirrorScope(current, in.Scope)
	if err != nil {
		return nil, err
	}
	m, files, digest, err := w.skillMirrorCandidate(ctx, in, scope)
	if err != nil {
		return nil, err
	}
	if digest != in.Digest {
		return nil, fmt.Errorf("%w: 内容与预览不符，请重新预览", ssot.ErrConflict)
	}
	revision, err := w.store.Update(author, func(tx *ssot.Tx) (string, error) {
		if err := tx.EnsureRevision(in.BaseRevision); err != nil {
			return "", err
		}
		current, err := w.ReadManifest(in.Bundle)
		if err != nil && !errors.Is(err, ssot.ErrNotFound) {
			return "", err
		}
		if err := mirrorOwnership(current, m); err != nil {
			return "", err
		}
		if _, err := mirrorScope(current, string(scope)); err != nil {
			return "", err
		}
		m.LandingEpoch = current.LandingEpoch
		if err := checkEntryConflicts(tx, in.Bundle, m); err != nil {
			return "", err
		}
		if err := replaceBundle(tx, in.Bundle, files, m); err != nil {
			return "", err
		}
		return fmt.Sprintf("发布第三方 Skill %s：%s@%s", in.Bundle, m.Mirror.Repository, m.Mirror.Commit), nil
	})
	if err != nil {
		return nil, err
	}
	return &WriteAssetOutput{Bundle: in.Bundle, Revision: revision, Manifest: m}, nil
}

func mirrorChanges(before, after []AssetFile) []proto.SkillMirrorChange {
	old := map[string][]byte{}
	for _, f := range before {
		if f.Path != ssot.FileManifest {
			old[f.Path] = f.Content
		}
	}
	changes := make([]proto.SkillMirrorChange, 0)
	for _, f := range after {
		previous, ok := old[f.Path]
		delete(old, f.Path)
		if ok && bytes.Equal(previous, f.Content) {
			continue
		}
		text := string(f.Content)
		c := proto.SkillMirrorChange{Path: f.Path, After: &text}
		if ok {
			prev := string(previous)
			c.Before = &prev
		}
		changes = append(changes, c)
	}
	for p, content := range old {
		text := string(content)
		changes = append(changes, proto.SkillMirrorChange{Path: p, Before: &text})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes
}
