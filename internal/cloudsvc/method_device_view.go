package cloudsvc

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shichao402/Dec/internal/cloud/audit"
	"github.com/shichao402/Dec/internal/cloud/render"
	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/proto"
)

func buildProjectInfo(p ssot.Project, deviceName string, localStates map[string]proto.LocalProjectState) proto.ProjectInfo {
	info := proto.ProjectInfo{
		ID:           p.ID,
		DeviceID:     p.DeviceID,
		DeviceName:   deviceName,
		Name:         p.Name,
		Path:         p.Path,
		Bundles:      p.Bundles,
		RegisteredAt: p.RegisteredAt.Format(time.RFC3339),
	}
	if p.Grant != nil {
		info.CloudGrant = &proto.ProjectGrantInfo{
			Mode:          p.Grant.Mode,
			ExternalScope: p.Grant.ExternalScope,
			UpdatedAt:     p.Grant.UpdatedAt,
			UpdatedBy:     p.Grant.UpdatedBy,
		}
	}
	if ps, ok := localStates[p.ID]; ok {
		cp := ps
		info.LocalState = &cp
	}
	return info
}

func (s *Server) buildDeviceInfo(d ssot.Device, seen map[string]time.Time, now time.Time) proto.DeviceInfo {
	info := proto.DeviceInfo{
		ID:              d.ID,
		Name:            d.Name,
		Kind:            string(d.Kind),
		OS:              d.OS,
		Arch:            d.Arch,
		Revoked:         d.Revoked,
		RegisteredAt:    d.RegisteredAt,
		LastSeen:        d.LastSeen,
		ReportedVersion: d.ReportedVersion,
		CertNotAfter:    d.CertNotAfter,
		UserBundles:     d.UserBundles,
		DisabledHosts:   d.DisabledHosts,
		NeedsReenroll:   d.NeedsReenroll,
	}
	if at, ok := seen[d.ID]; ok {
		info.Online = now.Sub(at) < onlineWindow
		t := at
		info.LastSeen = &t
	}
	if !d.Revoked {
		if home, herr := s.render.States().HomeDir(d.ID); herr == nil {
			info.HomeDir = home
		}
		if roots, rerr := s.render.States().Roots(d.ID); rerr == nil {
			info.Roots = roots
		}
		if want, rerr := s.render.RenderReported(d); rerr == nil {
			info.TooOld = want.TooOld()
			if slots, cerr := s.render.States().CredentialStatus(d.ID, want); cerr == nil {
				info.Credentials = slots
			}
			if drift, derr := s.render.States().Drift(d.ID, want); derr == nil {
				info.Drift = drift
			}
		}
	}
	return info
}

// mSetProjectGrant 从任意「我的设备」管理面远程授权或撤销某台设备的项目目录。
func (s *Server) mSetProjectGrant(req *proto.Request, payload any, dev ssot.Device) *proto.Response {
	in, ok := payload.(*proto.SetProjectGrantRequest)
	if !ok {
		return proto.Fail(req.ID, proto.ErrInvalid, "set_project_grant 载荷类型错误")
	}
	if err := requireMineDeviceAdmin(req.Source, dev); err != nil {
		return proto.Fail(req.ID, proto.ErrForbidden, err.Error())
	}
	saved, err := s.proj.SetGrant(strings.TrimSpace(in.ProjectID), ssot.ProjectGrant{
		Mode:          strings.TrimSpace(in.Mode),
		ExternalScope: in.ExternalScope,
	}, authorOf(req.Source, dev))
	if err != nil {
		return failFromError(req.ID, err)
	}
	s.NotifyChanged()
	detail := "设置远程项目授权：" + saved.Grant.Mode
	if saved.Grant.ExternalScope != "" {
		detail += "（" + string(saved.Grant.ExternalScope) + "）"
	}
	s.recordRevision(nil, audit.EventProject, dev, req, saved.ID, detail, s.store.Head(), true)

	deviceName := ""
	if targetDev, derr := s.reg.Device(saved.DeviceID); derr == nil {
		deviceName = targetDev.Name
	}
	localStates := map[string]proto.LocalProjectState{}
	if list, lerr := s.render.States().ProjectStates(saved.DeviceID); lerr == nil {
		for _, ps := range list {
			localStates[ps.ID] = ps
		}
	}
	return okPayload(req.ID, buildProjectInfo(saved, deviceName, localStates))
}

// mRenameDevice 修改任意设备的显示名称。
func (s *Server) mRenameDevice(req *proto.Request, payload any, dev ssot.Device) *proto.Response {
	in, ok := payload.(*proto.RenameDeviceRequest)
	if !ok {
		return proto.Fail(req.ID, proto.ErrInvalid, "rename_device 载荷类型错误")
	}
	if err := requireMineDeviceAdmin(req.Source, dev); err != nil {
		return proto.Fail(req.ID, proto.ErrForbidden, err.Error())
	}
	updated, err := s.reg.Rename(strings.TrimSpace(in.DeviceID), in.Name, authorOf(req.Source, dev))
	if err != nil {
		return failFromError(req.ID, err)
	}
	s.NotifyChanged()
	s.recordRevision(nil, audit.EventDeviceKind, dev, req, updated.ID,
		"设备改名为 "+updated.Name, s.store.Head(), true)
	seen := s.notify.Devices()
	info := s.buildDeviceInfo(updated, seen, time.Now())
	return okPayload(req.ID, &info)
}

// mSetDeviceHosts 设置某台设备显式关闭的内置 IDE 宿主列表（黑名单语义）。
func (s *Server) mSetDeviceHosts(req *proto.Request, payload any, dev ssot.Device) *proto.Response {
	in, ok := payload.(*proto.SetDeviceHostsRequest)
	if !ok {
		return proto.Fail(req.ID, proto.ErrInvalid, "set_device_hosts 载荷类型错误")
	}
	if err := requireMineDeviceAdmin(req.Source, dev); err != nil {
		return proto.Fail(req.ID, proto.ErrForbidden, err.Error())
	}
	disabled, err := render.NormalizeDisabledHosts(in.DisabledHosts)
	if err != nil {
		return failFromError(req.ID, err)
	}
	updated, err := s.reg.SetDisabledHosts(strings.TrimSpace(in.DeviceID), disabled, authorOf(req.Source, dev))
	if err != nil {
		return failFromError(req.ID, err)
	}
	s.NotifyChanged()
	detail := "启用全部内置 IDE"
	if len(disabled) > 0 {
		detail = "关闭内置 IDE：" + strings.Join(disabled, ", ")
	}
	s.recordRevision(nil, audit.EventDeviceKind, dev, req, updated.ID, detail, s.store.Head(), true)
	seen := s.notify.Devices()
	info := s.buildDeviceInfo(updated, seen, time.Now())
	return okPayload(req.ID, &info)
}

// mDeviceDetail 返回单台设备的聚合视角数据：设备元数据、项目与授权状态、
// 用户/项目平面 bundle、逐条目落盘明细、密钥引用与下发状态（绝不含明文）、覆盖记录和渲染告警。
func (s *Server) mDeviceDetail(req *proto.Request, payload any, dev ssot.Device) *proto.Response {
	in, ok := payload.(*proto.DeviceDetailRequest)
	if !ok {
		return proto.Fail(req.ID, proto.ErrInvalid, "device_detail 载荷类型错误")
	}
	if err := requireDeviceAdmin(req.Source); err != nil {
		return proto.Fail(req.ID, proto.ErrForbidden, err.Error())
	}
	targetID := strings.TrimSpace(in.DeviceID)
	if targetID == "" {
		targetID = dev.ID
	}
	target, err := s.reg.Device(targetID)
	if err != nil {
		return failFromError(req.ID, err)
	}
	seen := s.notify.Devices()
	info := s.buildDeviceInfo(target, seen, time.Now())

	projList, err := s.render.ProjectsOf(target.ID)
	if err != nil {
		return failFromError(req.ID, err)
	}
	localStateList, err := s.render.States().ProjectStates(target.ID)
	if err != nil {
		return failFromError(req.ID, err)
	}
	localStateMap := make(map[string]proto.LocalProjectState, len(localStateList))
	for _, ps := range localStateList {
		localStateMap[ps.ID] = ps
	}
	projects := make([]proto.ProjectInfo, 0, len(projList))
	projSubscribed := map[string]bool{}
	for _, p := range projList {
		projects = append(projects, buildProjectInfo(p, target.Name, localStateMap))
		for _, b := range p.Bundles {
			projSubscribed[b] = true
		}
	}
	userSubscribed := map[string]bool{}
	for _, b := range target.UserBundles {
		userSubscribed[b] = true
	}

	bundles, err := s.assets.ListBundles()
	if err != nil {
		return failFromError(req.ID, err)
	}
	scannedBySecret, scannedByBundle, err := s.assets.ScanSecretRefs()
	if err != nil {
		return failFromError(req.ID, err)
	}
	userBundles := make([]proto.BundleSummary, 0)
	projectBundles := make([]proto.BundleSummary, 0)
	for _, name := range bundles {
		m, merr := s.assets.ReadManifest(name)
		if merr != nil {
			continue
		}
		kinds := map[string]bool{}
		for _, it := range m.Items {
			kinds[string(it.Kind)] = true
		}
		scope := string(m.DistributionScope())
		summary := proto.BundleSummary{
			Name:        name,
			Scope:       scope,
			Items:       len(m.Items),
			Kinds:       sortedKeys(kinds),
			Mirror:      m.Mirror,
			SecretNames: scannedByBundle[name],
		}
		if scope == string(ssot.PlaneProject) {
			summary.Subscribed = projSubscribed[name]
			projectBundles = append(projectBundles, summary)
		} else if scope == string(ssot.PlaneUser) {
			summary.Subscribed = userSubscribed[name]
			userBundles = append(userBundles, summary)
		} else {
			if userSubscribed[name] {
				u := summary
				u.Subscribed = true
				userBundles = append(userBundles, u)
			}
			if projSubscribed[name] {
				p := summary
				p.Subscribed = true
				projectBundles = append(projectBundles, p)
			}
		}
	}

	items := []proto.DeviceAssetItem{}
	renderAlerts := []string{}
	if !target.Revoked {
		if want, rerr := s.render.RenderReported(target); rerr != nil {
			renderAlerts = append(renderAlerts, "渲染期望状态失败："+rerr.Error())
		} else {
			if list, ierr := s.render.States().DeviceAssetItems(target.ID, want, localStateList); ierr == nil {
				items = list
			}
			for _, a := range want.Alerts {
				renderAlerts = append(renderAlerts, fmt.Sprintf("%s：%s", a.ID, a.Reason))
			}
		}
	}

	metas, err := s.assets.ListSecrets()
	if err != nil {
		return failFromError(req.ID, err)
	}
	secrets := buildDeviceSecrets(target, metas, scannedBySecret, userSubscribed, projSubscribed, items)

	overrides, err := s.render.States().Overrides(target.ID)
	if err != nil {
		return failFromError(req.ID, err)
	}
	if overrides == nil {
		overrides = []proto.Override{}
	}

	return okPayload(req.ID, &proto.DeviceDetailResponse{
		Device:          info,
		RequiredVersion: s.cfg.RequiredVersion,
		SupportedHosts:  render.SupportedHosts(),
		Projects:        projects,
		UserBundles:     userBundles,
		ProjectBundles:  projectBundles,
		Items:           items,
		Secrets:         secrets,
		Overrides:       overrides,
		RenderAlerts:    renderAlerts,
	})
}

func buildDeviceSecrets(
	target ssot.Device,
	metas []proto.SecretMeta,
	scannedBySecret map[string][]proto.SecretRef,
	userSubscribed map[string]bool,
	projSubscribed map[string]bool,
	items []proto.DeviceAssetItem,
) []proto.DeviceSecretUsage {
	landedByRef := map[string]bool{}
	for _, it := range items {
		if it.Status == proto.SlotLanded && it.Bundle != "" && it.Path != "" {
			landedByRef[it.Bundle+"\x00"+it.Path] = true
		}
	}
	allSubscribed := map[string]bool{}
	for b := range userSubscribed {
		allSubscribed[b] = true
	}
	for b := range projSubscribed {
		allSubscribed[b] = true
	}

	metaMap := make(map[string]proto.SecretMeta, len(metas))
	namesSet := map[string]bool{}
	for _, m := range metas {
		metaMap[m.Name] = m
		namesSet[m.Name] = true
	}
	for name := range scannedBySecret {
		namesSet[name] = true
	}

	out := make([]proto.DeviceSecretUsage, 0, len(namesSet))
	for name := range namesSet {
		m, exists := metaMap[name]
		allRefs := mergeSecretRefs(scannedBySecret[name], m.Refs)
		var devRefs []proto.SecretRef
		delivered := false
		for _, r := range allRefs {
			if allSubscribed[r.Bundle] {
				devRefs = append(devRefs, r)
				if landedByRef[r.Bundle+"\x00"+r.Item] {
					delivered = true
				}
			}
		}
		if exists && slices.Contains(m.Devices, target.ID) {
			delivered = true
		}
		needsRotation := exists && target.Revoked && target.RevokedAt != nil &&
			slices.Contains(m.Devices, target.ID) && !m.UpdatedAt.After(*target.RevokedAt)
		usage := proto.DeviceSecretUsage{
			Name:          name,
			Notes:         m.Notes,
			UpdatedAt:     m.UpdatedAt,
			UsedByDevice:  len(devRefs) > 0,
			DeviceRefs:    devRefs,
			AllRefs:       allRefs,
			Delivered:     delivered,
			Missing:       !exists && len(devRefs) > 0,
			NeedsRotation: needsRotation,
		}
		if !exists && len(devRefs) == 0 {
			continue
		}
		out = append(out, usage)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Missing != out[j].Missing {
			return out[i].Missing
		}
		if out[i].UsedByDevice != out[j].UsedByDevice {
			return out[i].UsedByDevice
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func mergeSecretRefs(a, b []proto.SecretRef) []proto.SecretRef {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := map[proto.SecretRef]bool{}
	var out []proto.SecretRef
	for _, list := range [][]proto.SecretRef{a, b} {
		for _, r := range list {
			if r.Bundle == "" && r.Item == "" {
				continue
			}
			if seen[r] {
				continue
			}
			seen[r] = true
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bundle != out[j].Bundle {
			return out[i].Bundle < out[j].Bundle
		}
		return out[i].Item < out[j].Item
	})
	return out
}

// hasPendingGrantWork 判断是否有尚未被目标设备应用且未报错的远程授权指令。
// 对已上报 Error 的项目不再立即唤醒，避免路径无效时陷入长轮询忙循环。
func hasPendingGrantWork(projects []proto.LocalProject, states []proto.LocalProjectState, directives []proto.ProjectGrantDirective) bool {
	if len(directives) == 0 {
		return false
	}
	localByID := make(map[string]proto.LocalProject, len(projects))
	for _, p := range projects {
		localByID[p.ID] = p
	}
	errByID := make(map[string]string, len(states))
	for _, st := range states {
		if st.Error != "" {
			errByID[st.ID] = st.Error
		}
	}
	for _, d := range directives {
		lp, exists := localByID[d.ProjectID]
		switch d.Mode {
		case proto.ProjectGrantAuthorized:
			if exists && sameGrantPath(lp.Path, d.Path) && lp.ExternalDocuments == d.ExternalScope {
				continue
			}
			if errByID[d.ProjectID] != "" {
				continue
			}
			return true
		case proto.ProjectGrantRevoked:
			if exists {
				return true
			}
		}
	}
	return false
}

func normalizeGrantPath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) &&
		p[1] == ':' && (p[2] == '/' || p[2] == '\\') {
		return strings.ToLower(p[:2] + path.Clean(strings.ReplaceAll(p[2:], "\\", "/")))
	}
	return path.Clean(p)
}

func sameGrantPath(a, b string) bool {
	return normalizeGrantPath(a) == normalizeGrantPath(b)
}
