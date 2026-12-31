package render_test

import (
	"errors"
	"path"
	"path/filepath"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func TestSubscriptionsRequireExistingBundle(t *testing.T) {
	e := newTestEnv(t)
	author := ssot.Author{Name: "test", Source: "admin"}

	writeBundle := func(name, scope string) {
		t.Helper()
		manifest := "name: " + name + "\nscope: " + scope + "\nitems:\n  - kind: rule\n    path: rules/a.md\n    name: a\n    planes: [" + scope + "]\n"
		if _, err := e.store.Update(author, func(tx *ssot.Tx) (string, error) {
			dir := ssot.AssetDir(name)
			if err := tx.WriteFile(path.Join(dir, ssot.FileManifest), []byte(manifest), 0o600); err != nil {
				return "", err
			}
			return "seed bundle " + name, tx.WriteFile(path.Join(dir, "rules/a.md"), []byte("hello\n"), 0o600)
		}); err != nil {
			t.Fatal(err)
		}
	}

	writeBundle("user-b", "user")
	writeBundle("proj-b", "project")

	e.registerDevice(t, ssot.Device{
		ID:          "dev-a",
		Kind:        ssot.DeviceMine,
		UserBundles: []string{"legacy-gone"},
	})
	e.registerDevice(t, ssot.Device{
		ID:      "dev-revoked",
		Kind:    ssot.DeviceMine,
		Revoked: true,
	})

	projects := render.NewProjectStore(e.store)

	if _, err := projects.SetSubscriptions("dev-a", []string{"missing-b"}, author); !errors.Is(err, render.ErrBadProject) {
		t.Fatalf("订阅不存在的 bundle 应返回 ErrBadProject，实际: %v", err)
	}
	if _, err := projects.SetSubscriptions("dev-a", []string{"legacy-gone", "user-b"}, author); err != nil {
		t.Fatalf("保留存量引用并新增已存在 user bundle 应成功，实际: %v", err)
	}
	if _, err := projects.SetSubscriptions("dev-a", []string{"user-b"}, author); err != nil {
		t.Fatalf("移除存量不存在引用应成功，实际: %v", err)
	}
	if _, err := projects.SetSubscriptions("dev-revoked", []string{"user-b"}, author); !errors.Is(err, render.ErrBadProject) {
		t.Fatalf("修改已吊销设备订阅应返回 ErrBadProject，实际: %v", err)
	}

	appPath := filepath.Join(e.home, "app")
	if _, err := projects.Put(proto.PutProjectRequest{
		DeviceID: "dev-a",
		Name:     "app",
		Path:     appPath,
		Bundles:  []string{"missing-b"},
	}, author); !errors.Is(err, render.ErrBadProject) {
		t.Fatalf("新建项目订阅不存在的 bundle 应返回 ErrBadProject，实际: %v", err)
	}
	saved, err := projects.Put(proto.PutProjectRequest{
		DeviceID: "dev-a",
		Name:     "app",
		Path:     appPath,
		Bundles:  []string{"proj-b"},
	}, author)
	if err != nil {
		t.Fatalf("新建项目订阅已存在 project bundle 应成功，实际: %v", err)
	}
	if _, err := projects.Put(proto.PutProjectRequest{
		ID:       saved.ID,
		DeviceID: "dev-a",
		Name:     "app",
		Path:     appPath,
		Bundles:  []string{"proj-b", "missing-b"},
	}, author); !errors.Is(err, render.ErrBadProject) {
		t.Fatalf("修改项目新增不存在的 bundle 应返回 ErrBadProject，实际: %v", err)
	}
}
