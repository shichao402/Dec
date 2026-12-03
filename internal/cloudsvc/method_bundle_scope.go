package cloudsvc

import (
	"github.com/shichao402/Dec/internal/cloud/audit"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func (s *Server) mBundleScope(req *proto.Request, in *proto.BundleScopeRequest, dev ssot.Device) *proto.Response {
	if (req.Source != proto.SourceAdmin && req.Source != proto.SourceHostCLI) || dev.Kind != ssot.DeviceMine {
		return proto.Fail(req.ID, proto.ErrForbidden, "仅本人设备的管理入口能更改 bundle 分发平面")
	}
	if in.BaseRevision == "" {
		out, err := s.assets.PreviewBundleScope(*in)
		if err != nil {
			return failFromError(req.ID, err)
		}
		return okPayload(req.ID, out)
	}
	rev, err := s.assets.MoveBundleScope(*in, authorOf(req.Source, dev))
	if err != nil {
		return failFromError(req.ID, err)
	}
	s.NotifyChanged()
	s.recordRevision(nil, audit.EventAssetWrite, dev, req, in.Bundle, "切换分发平面为 "+in.Scope, rev, true)
	return okPayload(req.ID, &proto.AssetResult{Bundle: in.Bundle, Revision: rev, Pushed: true})
}
