// Package ssot 定义 Dec Cloud 单一数据源（SSOT）的磁盘布局与数据类型。
//
// 仓库内只有四类内容：
//
//	assets/<bundle>/...            资产（skill 目录、rule、MCP 条目、env 模板）
//	secrets/<name>.json            按值加密后的密钥
//	config/devices.json            设备登记、设备类型、项目登记与订阅
//	config/projects.json           项目登记（设备、本机路径、订阅的 bundle）
//
// 加密后的密钥可以安全地进入 git 历史，明文永远不进仓库。
package ssot

import (
	"time"

	"github.com/shichao402/Dec/internal/proto"
)

// 目录与文件名约定。
const (
	DirAssets  = "assets"
	DirSecrets = "secrets"
	DirConfig  = "config"

	FileDevices  = DirConfig + "/devices.json"
	FileProjects = DirConfig + "/projects.json"
	FileManifest = "manifest.yaml"
	// FileRootKeyCheck 记录当前根密钥的 key id 与校验值（需求 9.3、11.2）。
	//
	// 它只放 key id 与材料摘要，绝不放密钥本身：这个文件进 git、进冷备，
	// 而需求 9.2 明令根密钥本身不得进入这两处。有它的价值在于
	// 服务器重建后能回答“当前该用哪一把根密钥”，否则只能从一堆
	// root-key/<key-id> 冷备条目里挑一个最新的——挑错了就会解不开旧密文。
	FileRootKeyCheck = DirConfig + "/rootkey.json"
	// FileServerCA 记录服务端 CA 的公开部分与备份状态（ADR 0052）。
	//
	// 只放证书与指纹，绝不放私钥：私钥只在服务器本机 certs/ca.key 与
	// Bitwarden 的 _dec-cloud/server-ca/<指纹> 两处。这个文件存在的意义是
	// 服务器重建后能回答"原来的 CA 是哪一份"，恢复时据此精确取条目并校验。
	FileServerCA = DirConfig + "/server-ca.json"
	// FileSettings 是服务端全局运行参数。
	//
	// 单独一个文件而不是塞进 devices.json：它是"所有设备共用的一份"，
	// 与按设备登记的表不是同一类数据；分开也让它的提交历史干净，
	// 一眼能看出"什么时候把检查间隔调成了多少"。
	FileSettings = DirConfig + "/settings.json"

	// NamespaceCloud 是 Dec Cloud 服务端自己占用的 bundle 命名空间，
	// 用户资产不得使用，以免与冷备、审计等内置内容冲突。
	NamespaceCloud = "_cloud"

	// DirRootKeyBackup 是 Bitwarden 里保存根密钥冷备的保留 folder。
	// 任何自动流程都不得删除或改写它。
	DirRootKeyBackup = "_dec-cloud"
	// FolderRootKey 是保留 folder 下的条目前缀：root-key/<key-id>。
	FolderRootKey = "root-key"
	// FolderServerCA 是保留 folder 下服务端 CA 私钥的条目前缀：server-ca/<指纹>。
	FolderServerCA = "server-ca"
)

// 服务端 CA 的备份状态。
const (
	// CABackupPending 表示 CA 已在用，但 Bitwarden 里还没有它的副本。
	// 只出现在两种情况：本功能上线前就存在的 CA，以及全新部署首次初始化之前。
	CABackupPending = "pending"
	// CABackupBitwarden 表示 Bitwarden 里已有读回校验通过的副本。
	CABackupBitwarden = "bitwarden"
)

// AssetKind 是资产类型。
type AssetKind string

const (
	// KindSkill 是目录型资产，整个子目录随 bundle 下发。
	KindSkill AssetKind = "skill"
	// KindRule 是单文件文本资产。
	KindRule AssetKind = "rule"
	// KindMCP 是 MCP 服务条目，渲染进 IDE/Agent 的 MCP 配置文件。
	KindMCP AssetKind = "mcp"
	// KindEnv 是环境变量模板，渲染时用密钥填充。
	KindEnv AssetKind = "env"
	// KindFile 是落到受控落点根（~/.ssh、~/.dec/files、<项目>/.secrets）的单个文件
	// （.agent/credential-landing 需求 4）。内容整份存为一个文件，
	// 敏感内容用 {{secret:名称}} 引用密钥。
	KindFile AssetKind = "file"
)

// file 条目可用的落点根，名字与 proto.RootSSH / proto.RootFiles / proto.RootSecrets 一致。
const (
	FileRootSSH     = "ssh"
	FileRootFiles   = "files"
	FileRootSecrets = "secrets"
)

// file 条目可用的落盘格式，名字与 proto.FormatWhole / proto.FormatManagedBlock 一致。
const (
	FileFormatWhole        = "whole"
	FileFormatManagedBlock = "managed_block"
)

// Valid 报告资产类型是否受支持。
func (k AssetKind) Valid() bool {
	switch k {
	case KindSkill, KindRule, KindMCP, KindEnv, KindFile:
		return true
	}
	return false
}

// AllowsSecretInline 报告该资产类型在渲染时是否允许展开 {{secret:...}} 密钥占位符。
//
// skill 与 rule 是面向人与 LLM 的提示词/文档，绝不能把真实密钥明文渲染进去，
// 否则文档示例一旦写到密钥占位语法就会静默泄露到各 IDE 目录与模型上下文。
func (k AssetKind) AllowsSecretInline() bool {
	switch k {
	case KindEnv, KindMCP, KindFile:
		return true
	}
	return false
}

// BundleManifest 是 assets/<bundle>/manifest.yaml 的结构。
type BundleManifest struct {
	// Name 必须与所在目录名一致。
	Name string `yaml:"name" json:"name"`
	// Scope is the only plane on which this bundle can be subscribed.
	Scope Plane `yaml:"scope,omitempty" json:"scope,omitempty"`
	// LandingEpoch changes only on a scope migration, to retire the old placements.
	LandingEpoch string `yaml:"landing_epoch,omitempty" json:"landing_epoch,omitempty"`
	// Revision 是写入方看到的版本号，服务端用它做乐观并发控制。
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	// Items 是本 bundle 声明的全部托管条目。
	Items []ManifestItem `yaml:"items" json:"items"`
	// Mirror is set only by the cloud importer, never by ordinary asset writes.
	Mirror *proto.SkillMirrorSource `yaml:"mirror,omitempty" json:"mirror,omitempty"`
}

// DistributionScope infers the plane of legacy single-plane bundles without
// changing their landing identity. Mixed or empty legacy bundles need a decision.
func (m BundleManifest) DistributionScope() Plane {
	if m.Scope.Valid() {
		return m.Scope
	}
	var scope Plane
	for _, it := range m.Items {
		for _, p := range it.Planes {
			if !p.Valid() || (scope != "" && scope != p) {
				return ""
			}
			scope = p
		}
	}
	return scope
}

// ManifestItem 描述一条托管条目。删除一条资产就是把它从 manifest 里移除。
type ManifestItem struct {
	// Kind 是资产类型。
	Kind AssetKind `yaml:"kind" json:"kind"`
	// Path 是仓库内相对 assets/<bundle>/ 的路径。skill 类型指向目录。
	Path string `yaml:"path" json:"path"`
	// Name 是渲染后的条目名，用于在共享配置文件里生成 dec-<name> 这类唯一标识。
	Name string `yaml:"name" json:"name"`
	// Planes 声明这条资产属于哪些平面：user 和/或 project。
	Planes []Plane `yaml:"planes" json:"planes"`
	// Host 是 mcp 类型的可选渲染目标，例如 cursor、codebuddy。空表示全部已启用宿主。
	Host []string `yaml:"host,omitempty" json:"host,omitempty"`

	// 以下字段只用于 file 类型。

	// Root 是落点根：ssh（用户平面 ~/.ssh）或 secrets（项目平面 <项目>/.secrets）。
	Root string `yaml:"root,omitempty" json:"root,omitempty"`
	// Target 是相对落点根的路径，例如 dec_github_main、config.d/dec.conf、relkit/token.json。
	Target string `yaml:"target,omitempty" json:"target,omitempty"`
	// Mode 是可选的显式权限（如 0o600），0 表示按落点类型推断。代理对私钥一律 0600。
	Mode uint32 `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Format 是落盘方式：whole（默认）或 managed_block（只用于 ssh 根的 config）。
	Format string `yaml:"format,omitempty" json:"format,omitempty"`
}

// Plane 是落点平面。
type Plane string

const (
	// PlaneUser 落在用户目录下的 IDE/Agent 全局位置。
	PlaneUser Plane = "user"
	// PlaneProject 落在已登记项目根目录下的 IDE/Agent 目录。
	PlaneProject Plane = "project"
)

// Valid 报告平面取值是否受支持。
func (p Plane) Valid() bool {
	return p == PlaneUser || p == PlaneProject
}

// DeviceKind 是设备类型。设备身份即设备证书，不存在用户名口令。
type DeviceKind string

const (
	// DeviceMine 是“我的设备”，拥有全部能力。
	DeviceMine DeviceKind = "mine"
	// DeviceReceiver 是“只接收设备”，无人值守，只接收下发。
	DeviceReceiver DeviceKind = "receiver"
)

// Valid 报告设备类型是否受支持。
func (k DeviceKind) Valid() bool {
	return k == DeviceMine || k == DeviceReceiver
}

// Device 是设备登记表里的一条记录。
type Device struct {
	// ID 是服务端生成的稳定标识。
	ID string `json:"id"`
	// Name 是用户可读的名字。
	Name string `json:"name"`
	// Kind 是设备类型。
	Kind DeviceKind `json:"kind"`
	// OS 与 Arch 用于选择客户端二进制。
	OS   string `json:"os"`
	Arch string `json:"arch"`
	// Fingerprint 是设备公钥的 SHA-256 指纹，用于证书续签时确认同一把密钥。
	Fingerprint string `json:"fingerprint"`
	// CertSerial 是当前有效证书的序列号，吊销后作废。
	CertSerial string `json:"cert_serial"`
	// CertNotAfter 是证书到期时间，到期前一小时允许自动续签。
	CertNotAfter time.Time `json:"cert_not_after"`
	// Revoked 标记设备已吊销。吊销后不再接受任何请求，也不再下发。
	Revoked bool `json:"revoked"`
	// RevokedAt 是吊销时间。
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// RegisteredAt 是登记时间。
	RegisteredAt time.Time `json:"registered_at"`
	// ReportedVersion 是设备最近一次上报的代理版本。
	ReportedVersion string `json:"reported_version,omitempty"`
	// LastSeen 是最后一次成功交互的时间，用于在线状态与断连告警。
	LastSeen *time.Time `json:"last_seen,omitempty"`
	// UserBundles 是这台设备用户平面订阅的 bundle。
	UserBundles []string `json:"user_bundles,omitempty"`
	// DisabledHosts 是这台设备显式关闭的内置 IDE 宿主标识列表（黑名单语义，空表示全部启用）。
	DisabledHosts []string `json:"disabled_hosts,omitempty"`
	// NeedsReenroll 表示签发它的服务端 CA 已被宣告丢失并重建（ADR 0052）。
	//
	// 这台设备的旧证书已经验不过了，但记录不删：同一把设备公钥重新登记时
	// 沿用原设备 ID 重新签证书，订阅与项目登记原样保留。
	NeedsReenroll bool `json:"needs_reenroll,omitempty"`
}

// ServerCARecord 是 config/server-ca.json 的结构（ADR 0052）。
type ServerCARecord struct {
	SchemaVersion int `json:"schema_version"`
	// Fingerprint 是 CA 证书 DER 的 SHA-256（十六进制），也是 Bitwarden 条目名的后缀。
	Fingerprint string `json:"fingerprint"`
	// CertPEM 是 CA 证书，公开信息。
	CertPEM string `json:"cert_pem"`
	// BackupState 是 CABackupPending 或 CABackupBitwarden。
	BackupState string `json:"backup_state"`
	// CreatedAt 是这份 CA 被首次记录的时间。
	CreatedAt time.Time `json:"created_at"`
	// BackedUpAt 是写入 Bitwarden 并读回校验通过的时间。
	BackedUpAt *time.Time `json:"backed_up_at,omitempty"`
	// ReplacedFingerprint 是宣告丢失前那份 CA 的指纹，首份为空。
	ReplacedFingerprint string `json:"replaced_fingerprint,omitempty"`
}

// 项目远程授权指令取值（与 proto.ProjectGrant* 保持一致）。
const (
	ProjectGrantAuthorized = "authorized"
	ProjectGrantRevoked    = "revoked"
)

// ProjectGrant 是云端记录的项目目录授权指令，由任意「我的设备」管理面写入，
// 目标设备代理在对账时校验并落地到本机 projects.json。
type ProjectGrant struct {
	Mode          string                     `json:"mode"`
	ExternalScope proto.ProjectDocumentScope `json:"external_scope,omitempty"`
	UpdatedAt     time.Time                  `json:"updated_at,omitempty"`
	UpdatedBy     string                     `json:"updated_by,omitempty"`
}

// Project 是项目登记：某台设备上的某个项目根目录订阅了哪些 bundle。
type Project struct {
	// ID 是服务端生成的稳定标识。
	ID string `json:"id"`
	// DeviceID 是所属设备。
	DeviceID string `json:"device_id"`
	// Name 是项目名，用于在管理面区分。
	Name string `json:"name"`
	// Path 是本机绝对路径，必须位于用户目录之下且已存在。
	Path string `json:"path"`
	// Bundles 是这个项目订阅的 bundle。
	Bundles []string `json:"bundles"`
	// Grant 是云端下发的目录授权指令（授权或撤销）。
	Grant *ProjectGrant `json:"grant,omitempty"`
	// RegisteredAt 是登记时间。
	RegisteredAt time.Time `json:"registered_at"`
}

// DeviceTable 是 config/devices.json 的结构。
type DeviceTable struct {
	SchemaVersion int      `json:"schema_version"`
	Devices       []Device `json:"devices"`
}

// ProjectTable 是 config/projects.json 的结构。
type ProjectTable struct {
	SchemaVersion int       `json:"schema_version"`
	Projects      []Project `json:"projects"`
}

// RootKeyCheck 是 config/rootkey.json 的结构（需求 9.3、11.2）。
//
// 它回答两个问题：当前该用哪把根密钥，以及本地那把钥匙是不是它。
// 恢复时按 KeyID 去冷备里取对应条目，取不到就拒绝恢复（需求 11.3），
// 而不是拿“最新的一条”凑合——轮换过的历史里，最新未必是当前在用的那把。
type RootKeyCheck struct {
	SchemaVersion int `json:"schema_version"`
	// KeyID 是当前根密钥的 key id。
	KeyID string `json:"key_id"`
	// Digest 是根密钥材料的 SHA-256，用于确认本地文件没被换成另一把钥匙。
	//
	// 它不是密钥派生：只知道摘要无法还原 256 位随机材料，
	// 所以放进 git 不会降低根密钥的保密性。
	Digest string `json:"digest"`
	// CreatedAt 是这把根密钥的生成时间。
	CreatedAt time.Time `json:"created_at"`
	// RotatedFrom 是轮换前的 key id；首次生成时为空。
	RotatedFrom string `json:"rotated_from,omitempty"`
}

// SchemaVersion 是当前配置文件的结构版本。
const SchemaVersion = 1

// 更新检查间隔的取值边界（秒）。
//
// 下限 15 分钟：代理的定时检查只是兜底通道，握手发现版本不对齐会立刻叫醒它
// （OnNotAligned）。比这更密只是在重复一次签名验签与清单拉取，收益为零。
//
// 上限 24 小时：间隔再长，一台长期不握手（例如关机再开机）的设备可能在
// 一整天里都停在旧版本。放宽到一天已经足够宽松，再放就没有兜底意义了。
const (
	MinUpdateCheckIntervalSec = 900
	MaxUpdateCheckIntervalSec = 86400
	// DefaultUpdateCheckIntervalSec 是一小时的默认值（ADR 0058）。
	DefaultUpdateCheckIntervalSec = 3600
)

// Settings 是 config/settings.json 的结构：服务端全局运行参数。
//
// 它是"所有设备共用的一份"，权威副本只在服务端。代理每次握手读到的间隔
// 就是这里存的值，本地不落盘、也不接受本地覆盖——这样调整一次就作用于
// 全部设备，不需要逐台改。
//
// 刻意只放这一项：设置文件每加一个字段，就多一个"改完要重启服务"的坑，
// 也多一处与 cfg（命令行/EnvironmentFile）语义重叠的地方。确实需要新增时，
// 先确认它必须是"运行时可改"的，否则留在 cfg 里更清楚。
type Settings struct {
	SchemaVersion int `json:"schema_version"`
	// UpdateCheckIntervalSec 是代理自动更新的定时检查间隔（秒）。
	UpdateCheckIntervalSec int `json:"update_check_interval_sec"`
	// UpdatedAt 是最后修改时间。
	UpdatedAt time.Time `json:"updated_at"`
}

// NormalizeUpdateCheckInterval 把间隔夹到合法区间，0 表示取默认值。
//
// 夹而不是报错：这里的目标是"服务端永远给出一个能用的值"。旧代理不认
// 这个字段、新代理拿到手就能用，都不该因为一个越界数字而停在检查不了的
// 状态上。真正的越界错误在写入路径（SetSettings）上报。
func NormalizeUpdateCheckInterval(sec int) int {
	if sec <= 0 {
		return DefaultUpdateCheckIntervalSec
	}
	if sec < MinUpdateCheckIntervalSec {
		return MinUpdateCheckIntervalSec
	}
	if sec > MaxUpdateCheckIntervalSec {
		return MaxUpdateCheckIntervalSec
	}
	return sec
}
