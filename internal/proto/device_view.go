package proto

import "time"

// 项目远程授权指令模式。
const (
	ProjectGrantAuthorized = "authorized"
	ProjectGrantRevoked    = "revoked"
)

// ProjectGrantInfo 是管理面看到的云端项目授权状态。
type ProjectGrantInfo struct {
	Mode          string               `json:"mode"`
	ExternalScope ProjectDocumentScope `json:"external_scope,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
	UpdatedBy     string               `json:"updated_by,omitempty"`
}

// ProjectGrantDirective 由云端在 SyncResponse 中下发给目标设备代理，
// 代理在本地校验目录合法性后更新 projects.json。
type ProjectGrantDirective struct {
	ProjectID     string               `json:"project_id"`
	Path          string               `json:"path"`
	Mode          string               `json:"mode"`
	ExternalScope ProjectDocumentScope `json:"external_scope,omitempty"`
	UpdatedAt     time.Time            `json:"updated_at,omitempty"`
}

// LocalProjectState 由目标设备代理在 SyncRequest 中上报，
// 用于在任意设备的管理面上展示真实本机授权结果与校验错误。
type LocalProjectState struct {
	ID            string               `json:"id"`
	Path          string               `json:"path"`
	Authorized    bool                 `json:"authorized"`
	OutsideHome   bool                 `json:"outside_home,omitempty"`
	ExternalScope ProjectDocumentScope `json:"external_scope,omitempty"`
	Error         string               `json:"error,omitempty"`
}

// SetProjectGrantRequest 从任意「我的设备」管理面设置或撤销项目目录授权。
type SetProjectGrantRequest struct {
	ProjectID     string               `json:"project_id"`
	Mode          string               `json:"mode"`
	ExternalScope ProjectDocumentScope `json:"external_scope,omitempty"`
}

// RenameDeviceRequest 修改设备显示名称。
type RenameDeviceRequest struct {
	DeviceID string `json:"device_id"`
	Name     string `json:"name"`
}

// HostInfo 描述一个内置支持的 IDE 宿主。
type HostInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// SetDeviceHostsRequest 设置某台设备显式关闭的内置 IDE 宿主列表（黑名单语义）。
type SetDeviceHostsRequest struct {
	DeviceID      string   `json:"device_id"`
	DisabledHosts []string `json:"disabled_hosts"`
}

// DeviceDetailRequest 查询单台设备的聚合视角数据。
type DeviceDetailRequest struct {
	DeviceID string `json:"device_id,omitempty"`
}

// DeviceAssetItem 描述一条资产在指定设备上的渲染与落盘状态。
type DeviceAssetItem struct {
	ID         string     `json:"id"`
	Bundle     string     `json:"bundle"`
	Plane      string     `json:"plane"`
	ProjectIDs []string   `json:"project_ids,omitempty"`
	Kind       string     `json:"kind"`
	Path       string     `json:"path"`
	Name       string     `json:"name"`
	Secret     bool       `json:"secret,omitempty"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason,omitempty"`
	Paths      []string   `json:"paths,omitempty"`
	AppliedAt  *time.Time `json:"applied_at,omitempty"`
}

// DeviceSecretUsage 描述一条密钥在指定设备视角下的引用与下发状态，不含明文。
type DeviceSecretUsage struct {
	Name          string      `json:"name"`
	Notes         string      `json:"notes,omitempty"`
	UpdatedAt     time.Time   `json:"updated_at,omitempty"`
	UsedByDevice  bool        `json:"used_by_device"`
	DeviceRefs    []SecretRef `json:"device_refs,omitempty"`
	AllRefs       []SecretRef `json:"all_refs,omitempty"`
	Delivered     bool        `json:"delivered"`
	Missing       bool        `json:"missing,omitempty"`
	NeedsRotation bool        `json:"needs_rotation,omitempty"`
}

// BundleSummary 是设备视角中展示的 bundle 概要。
type BundleSummary struct {
	Name        string             `json:"name"`
	Scope       string             `json:"scope,omitempty"`
	Items       int                `json:"items"`
	Kinds       []string           `json:"kinds,omitempty"`
	Mirror      *SkillMirrorSource `json:"mirror,omitempty"`
	Subscribed  bool               `json:"subscribed"`
	SecretNames []string           `json:"secret_names,omitempty"`
}

// DeviceDetailResponse 是设备视角页签的完整聚合快照。
type DeviceDetailResponse struct {
	Device          DeviceInfo          `json:"device"`
	RequiredVersion string              `json:"required_version,omitempty"`
	SupportedHosts  []HostInfo          `json:"supported_hosts,omitempty"`
	Projects        []ProjectInfo       `json:"projects"`
	UserBundles     []BundleSummary     `json:"user_bundles"`
	ProjectBundles  []BundleSummary     `json:"project_bundles"`
	Items           []DeviceAssetItem   `json:"items"`
	Secrets         []DeviceSecretUsage `json:"secrets"`
	Overrides       []Override          `json:"overrides"`
	RenderAlerts    []string            `json:"render_alerts,omitempty"`
}
