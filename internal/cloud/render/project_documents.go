package render

import (
	"strings"

	"github.com/shichao402/Dec/internal/proto"
)

func isPlainDocument(f proto.File) bool {
	if f.Format != proto.FormatWhole || f.Secret || f.Key != "" || (f.Mode != 0 && f.Mode != 0o644) || len(f.Targets) == 0 {
		return false
	}
	t := f.Targets[0]
	return strings.HasPrefix(t.Path, DirSkills+"/") || strings.HasPrefix(t.Path, DirRules+"/")
}

// externalDocumentScope sends only logical target shapes for the external
// projects the device asked to reconcile. Credentials and other unsupported
// targets on those projects must not block delivery to the remaining targets.
func externalDocumentScope(want *Rendered, projects []proto.LocalProject) *proto.ProjectDocuments {
	byID := make(map[string]proto.LocalProject)
	scope := &proto.ProjectDocuments{}
	for _, p := range projects {
		if p.ExternalDocuments != proto.ProjectSkillsOnly && p.ExternalDocuments != proto.ProjectSkillsAndRules {
			continue
		}
		p.Path = normalizePath(p.Path)
		if p.ID != "" && validProjectPath(p.Path) {
			byID[p.ID] = p
			if path, exists := want.projectPaths[p.ID]; !exists || sameProjectPath(p.Path, path) {
				scope.Projects = append(scope.Projects, p)
			}
		}
	}
	if len(byID) == 0 {
		return nil
	}
	kept := want.Files[:0]
	for _, f := range want.Files {
		doc := proto.ProjectDocument{ID: f.File.ID}
		var targets []proto.Target
		for _, t := range f.File.Targets {
			if p, ok := byID[t.ProjectID]; ok && t.Plan == proto.PlanProject {
				if !isPlainDocument(f.File) || !sameProjectPath(p.Path, t.ProjectPath) ||
					(p.ExternalDocuments == proto.ProjectSkillsOnly && !strings.HasPrefix(t.Path, DirSkills+"/")) {
					continue
				}
				doc.Targets = append(doc.Targets, t)
			}
			targets = append(targets, t)
		}
		if len(doc.Targets) > 0 {
			scope.Files = append(scope.Files, doc)
		}
		if len(targets) > 0 {
			f.File.Targets = targets
			kept = append(kept, f)
		}
	}
	want.Files = kept
	for _, alert := range want.Alerts {
		scope.Keep = append(scope.Keep, alert.ID)
	}
	return scope
}

func sameProjectPath(a, b string) bool {
	if looksLikeWindowsAbs(a) && looksLikeWindowsAbs(b) {
		return strings.EqualFold(a, b)
	}
	return a == b
}
