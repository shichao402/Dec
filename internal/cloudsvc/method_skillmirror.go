package cloudsvc

import (
	"net/http"

	"github.com/shichao402/Dec/internal/cloud/audit"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

// Manage sources only from the administration UI or host CLI. MCP can read
// published mirror metadata and reuse ordinary project subscription tools.
func (s *Server) mSkillMirror(r *http.Request, req *proto.Request, in *proto.SkillMirrorRequest, dev ssot.Device) *proto.Response {
	if (req.Source != proto.SourceAdmin && req.Source != proto.SourceHostCLI) || dev.Kind != ssot.DeviceMine {
		return proto.Fail(req.ID, proto.ErrForbidden, "仅本人设备的管理入口能预览或发布第三方 Skill 来源")
	}
	if in.Digest == "" {
		out, err := s.assets.PreviewSkillMirror(r.Context(), *in)
		if err != nil {
			return failFromError(req.ID, err)
		}
		return okPayload(req.ID, out)
	}
	out, err := s.assets.PublishSkillMirror(r.Context(), *in, authorOf(req.Source, dev))
	if err != nil {
		return failFromError(req.ID, err)
	}
	s.NotifyChanged()
	s.recordRevision(nil, audit.EventAssetWrite, dev, req, in.Bundle,
		"发布第三方 Skill："+out.Manifest.Mirror.Repository+"@"+out.Manifest.Mirror.Commit, out.Revision, true)
	return okPayload(req.ID, &proto.AssetResult{Bundle: out.Bundle, Revision: out.Revision, Pushed: true})
}
