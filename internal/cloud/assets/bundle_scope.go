package assets

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
	"gopkg.in/yaml.v3"
)

// bindScope checks ordinary writes and rollbacks. Only the scope migration may
// change a bundle's plane or the landing generation assigned by the server.
func bindScope(current ssot.BundleManifest, next *ssot.BundleManifest, requested ssot.Plane, inferred bool) error {
	errMove := fmt.Errorf("%w: 请先在资产管理面预览并确认分发平面变更", ssot.ErrConflict)
	if requested != "" && (!requested.Valid() || (next.Scope != "" && next.Scope != requested)) {
		return fmt.Errorf("%w: scope 必须是 user 或 project，并与 manifest 一致", ErrSchema)
	}
	if next.LandingEpoch != "" && next.LandingEpoch != current.LandingEpoch {
		return errMove
	}
	next.LandingEpoch = current.LandingEpoch
	if next.Scope == "" {
		next.Scope = requested
	}
	old := current.DistributionScope()
	if current.Name != "" && old == "" && len(current.Items) != 0 {
		if next.Scope != "" || next.DistributionScope() != "" {
			return errMove
		}
		for _, item := range next.Items {
			if !slices.ContainsFunc(current.Items, func(old ssot.ManifestItem) bool {
				return item.Path == old.Path && slices.Equal(item.Planes, old.Planes)
			}) {
				return errMove
			}
		}
		return nil // Grandfather existing mixed bundles, not new ones.
	}
	if next.Scope == "" {
		if inferred && old.Valid() {
			next.Scope = old
			for i := range next.Items {
				next.Items[i].Planes = nil
			}
		} else if len(next.Items) == 0 {
			next.Scope = old
		} else if !inferred {
			next.Scope = next.DistributionScope() // explicit legacy item declarations
		}
	}
	if !next.Scope.Valid() {
		return fmt.Errorf("%w: 导入 bundle 时必须指定唯一的 scope（user 或 project）", ErrSchema)
	}
	if old.Valid() && old != next.Scope {
		return errMove
	}
	for i := range next.Items {
		if len(next.Items[i].Planes) == 0 {
			next.Items[i].Planes = []ssot.Plane{next.Scope}
		}
	}
	return nil
}

func (w *Writer) scopePlan(bundle string, scope ssot.Plane) (*proto.BundleScopePreview, ssot.BundleManifest, ssot.DeviceTable, ssot.ProjectTable, error) {
	var current ssot.BundleManifest
	var devices ssot.DeviceTable
	var projects ssot.ProjectTable
	if err := ssot.ValidateBundle(bundle); err != nil {
		return nil, current, devices, projects, err
	}
	if !scope.Valid() {
		return nil, current, devices, projects, fmt.Errorf("%w: 请选择用户平面或项目平面", ErrSchema)
	}
	current, err := w.ReadManifest(bundle)
	if err != nil {
		return nil, current, devices, projects, err
	}
	if current.DistributionScope() == scope {
		return nil, current, devices, projects, fmt.Errorf("%w: bundle 已在所选平面", ErrSchema)
	}
	files, err := w.ReadBundleFiles(bundle)
	if err != nil {
		return nil, current, devices, projects, err
	}
	old := current.DistributionScope()
	for i := range current.Items {
		current.Items[i].Planes = []ssot.Plane{scope}
	}
	current.Scope = scope
	if err := validateManifest(current, files); err != nil {
		return nil, current, devices, projects, err
	}
	devices, err = ssot.ReadJSON[ssot.DeviceTable](w.store, ssot.FileDevices)
	if err != nil && !errors.Is(err, ssot.ErrNotFound) {
		return nil, current, devices, projects, err
	}
	projects, err = ssot.ReadJSON[ssot.ProjectTable](w.store, ssot.FileProjects)
	if err != nil && !errors.Is(err, ssot.ErrNotFound) {
		return nil, current, devices, projects, err
	}
	out := &proto.BundleScopePreview{Bundle: bundle, Current: string(old), Scope: string(scope), BaseRevision: w.store.Head(),
		Remove: []proto.BundleScopeTarget{}, Targets: []proto.BundleScopeTarget{}}
	byID := make(map[string]ssot.Device, len(devices.Devices))
	for _, d := range devices.Devices {
		byID[d.ID] = d
		t := proto.BundleScopeTarget{ID: d.ID, Name: d.Name, Subscribed: slices.Contains(d.UserBundles, bundle)}
		if scope == ssot.PlaneUser && !d.Revoked {
			out.Targets = append(out.Targets, t)
		} else if t.Subscribed {
			out.Remove = append(out.Remove, t)
		}
	}
	for _, p := range projects.Projects {
		d, exists := byID[p.DeviceID]
		t := proto.BundleScopeTarget{ID: p.ID, Name: p.Name, Device: d.Name, Path: p.Path, Subscribed: slices.Contains(p.Bundles, bundle)}
		if scope == ssot.PlaneProject && exists && !d.Revoked {
			out.Targets = append(out.Targets, t)
		} else if t.Subscribed {
			out.Remove = append(out.Remove, t)
		}
	}
	return out, current, devices, projects, nil
}

func (w *Writer) PreviewBundleScope(in proto.BundleScopeRequest) (out *proto.BundleScopePreview, err error) {
	err = w.store.ReadSnapshot(func() error {
		out, _, _, _, err = w.scopePlan(in.Bundle, ssot.Plane(in.Scope))
		return err
	})
	return
}

func (w *Writer) MoveBundleScope(in proto.BundleScopeRequest, author ssot.Author) (string, error) {
	if in.BaseRevision == "" {
		return "", fmt.Errorf("%w: 必须先预览分发平面变更", ErrSchema)
	}
	return w.store.Update(author, func(tx *ssot.Tx) (string, error) {
		if err := tx.EnsureRevision(in.BaseRevision); err != nil {
			return "", err
		}
		scope := ssot.Plane(in.Scope)
		plan, manifest, devices, projects, err := w.scopePlan(in.Bundle, scope)
		if err != nil {
			return "", err
		}
		selected := make(map[string]bool, len(in.Targets))
		for _, id := range in.Targets {
			if !slices.ContainsFunc(plan.Targets, func(t proto.BundleScopeTarget) bool { return t.ID == id }) {
				return "", fmt.Errorf("%w: %q 不是新平面的有效订阅目标", ErrSchema, id)
			}
			selected[id] = true
		}
		set := func(list []string, on bool) ([]string, bool) {
			if slices.Contains(list, in.Bundle) == on {
				return list, false
			}
			if on {
				return append(list, in.Bundle), true
			}
			return slices.DeleteFunc(list, func(b string) bool { return b == in.Bundle }), true
		}
		deviceChanged, projectChanged := false, false
		for i, d := range devices.Devices {
			bundles, changed := set(d.UserBundles, scope == ssot.PlaneUser && selected[d.ID])
			devices.Devices[i].UserBundles = bundles
			deviceChanged = deviceChanged || changed
		}
		for i, p := range projects.Projects {
			bundles, changed := set(p.Bundles, scope == ssot.PlaneProject && selected[p.ID])
			projects.Projects[i].Bundles = bundles
			projectChanged = projectChanged || changed
		}
		if deviceChanged {
			if err := tx.WriteJSON(ssot.FileDevices, devices); err != nil {
				return "", err
			}
		}
		if projectChanged {
			if err := tx.WriteJSON(ssot.FileProjects, projects); err != nil {
				return "", err
			}
		}
		// New landing identities let reconciliation retire the old generation
		// even if the same device receives the same bytes on the other plane.
		manifest.LandingEpoch = strings.TrimPrefix(plan.BaseRevision, ssot.Prefix)
		data, err := yaml.Marshal(manifest)
		if err != nil {
			return "", err
		}
		if err := tx.WriteFile(path.Join(ssot.AssetDir(in.Bundle), ssot.FileManifest), data, 0o600); err != nil {
			return "", err
		}
		// Keep the marker after deleting a bundle: an offline older agent may
		// still have its pre-migration ID and cannot safely retire it yet.
		marker := ssot.BundleMigrationFile(in.Bundle)
		if _, err := tx.ReadFile(marker); errors.Is(err, ssot.ErrNotFound) {
			if err := tx.WriteFile(marker, []byte("1\n"), 0o600); err != nil {
				return "", err
			}
		} else if err != nil {
			return "", err
		}
		return fmt.Sprintf("切换 bundle %s 的分发平面为 %s", in.Bundle, scope), nil
	})
}
