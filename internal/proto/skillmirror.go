package proto

const MethodSkillMirror Method = "skill_mirror"

// SkillMirrorSource records the exact upstream snapshot in the SSOT manifest.
// Repository is a public GitHub owner/repo, Directory contains the selected Skills.
type SkillMirrorSource struct {
	Repository string   `json:"repository" yaml:"repository"`
	Directory  string   `json:"directory" yaml:"directory"`
	Skills     []string `json:"skills" yaml:"skills"`
	Commit     string   `json:"commit" yaml:"commit"`
}

// A preview never writes. Publish requires the exact source, digest and SSOT
// revision returned by preview, so changed bytes or a stale review are rejected.
type SkillMirrorRequest struct {
	Scope        string            `json:"scope,omitempty"`
	Bundle       string            `json:"bundle"`
	Source       SkillMirrorSource `json:"source"`
	Digest       string            `json:"digest,omitempty"`
	BaseRevision string            `json:"base_revision,omitempty"`
}

type SkillMirrorChange struct {
	Path   string  `json:"path"`
	Before *string `json:"before,omitempty"`
	After  *string `json:"after,omitempty"`
}

type SkillMirrorPreview struct {
	Scope        string              `json:"scope"`
	Bundle       string              `json:"bundle"`
	Source       SkillMirrorSource   `json:"source"`
	Current      *SkillMirrorSource  `json:"current,omitempty"`
	Digest       string              `json:"digest"`
	BaseRevision string              `json:"base_revision"`
	Changes      []SkillMirrorChange `json:"changes"`
}
