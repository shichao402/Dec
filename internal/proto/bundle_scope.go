package proto

const MethodBundleScope Method = "bundle_scope"

// BundleScopeRequest previews a move when BaseRevision is empty. Applying it
// requires the reviewed revision and explicit opt-in targets on the new plane.
type BundleScopeRequest struct {
	Bundle       string   `json:"bundle"`
	Scope        string   `json:"scope"`
	BaseRevision string   `json:"base_revision,omitempty"`
	Targets      []string `json:"targets,omitempty"`
}

type BundleScopeTarget struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Device     string `json:"device,omitempty"`
	Path       string `json:"path,omitempty"`
	Subscribed bool   `json:"subscribed,omitempty"`
}

type BundleScopePreview struct {
	Bundle       string              `json:"bundle"`
	Current      string              `json:"current,omitempty"`
	Scope        string              `json:"scope"`
	BaseRevision string              `json:"base_revision"`
	Remove       []BundleScopeTarget `json:"remove"`
	Targets      []BundleScopeTarget `json:"targets"`
}
