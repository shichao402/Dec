package render

import (
	"path"
	"testing"

	"github.com/shichao402/Dec/internal/cloud/assets"
	"github.com/shichao402/Dec/internal/cloud/ssot"
)

// Seed a legacy mixed bundle directly because new imports are single-plane.
func seedLegacyBundle(t *testing.T, store *ssot.Store, bundle string, files []assets.AssetFile, manifest string) {
	t.Helper()
	_, err := store.Update(ssot.Author{Name: "test"}, func(tx *ssot.Tx) (string, error) {
		dir := ssot.AssetDir(bundle)
		for _, f := range files {
			if err := tx.WriteFile(path.Join(dir, f.Path), f.Content, 0o600); err != nil {
				return "", err
			}
		}
		return "seed historical bundle", tx.WriteFile(path.Join(dir, ssot.FileManifest), []byte(manifest), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}
