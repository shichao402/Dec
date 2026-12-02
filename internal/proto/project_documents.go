package proto

// ProjectDocumentScope is a requested sync projection, not a device grant.
type ProjectDocumentScope string

const (
	ProjectSkillsOnly     ProjectDocumentScope = "skills"
	ProjectSkillsAndRules ProjectDocumentScope = "skills-and-rules"
)

// ProjectDocuments is the complete desired document set for the listed
// external projects only. An absent project is not permission to clean it.
type ProjectDocuments struct {
	Projects []LocalProject    `json:"projects"`
	Files    []ProjectDocument `json:"files,omitempty"`
	// Keep identifies files whose rendering failed; leave their local copy alone.
	Keep []string `json:"keep,omitempty"`
}

type ProjectDocument struct {
	ID      string   `json:"id"`
	Targets []Target `json:"targets"`
}
