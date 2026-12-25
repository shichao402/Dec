package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 宿主同步的对外入口（需求 2）。

func disabledHostsFile(stateDir string) string {
	return filepath.Join(stateDir, "disabled-hosts.json")
}

// normalizeHostList 对禁用宿主列表去空白、小写、去重并排序。
func normalizeHostList(hosts []string) []string {
	if len(hosts) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(hosts))
	var out []string
	for _, raw := range hosts {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// LoadDisabledHosts 读取本机持久化的禁用内置 IDE 列表。
// 文件不存在时 known 为 false（表示尚未从云端同步过）。
func LoadDisabledHosts(stateDir string) (hosts []string, known bool, err error) {
	if stateDir == "" {
		return nil, false, nil
	}
	data, err := readFileOrEmpty(disabledHostsFile(stateDir))
	if err != nil {
		return nil, false, fmt.Errorf("读取禁用 IDE 配置失败: %w", err)
	}
	if len(data) == 0 {
		return nil, false, nil
	}
	var raw []string
	if err := jsonUnmarshal(data, &raw); err != nil {
		return nil, false, nil
	}
	return normalizeHostList(raw), true, nil
}

// SaveDisabledHosts 原子保存云端下发的禁用内置 IDE 列表，供代理重启时首轮 MCP 同步使用。
func SaveDisabledHosts(stateDir string, hosts []string) error {
	if stateDir == "" {
		return nil
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("创建状态目录失败: %w", err)
	}
	clean := normalizeHostList(hosts)
	if clean == nil {
		clean = []string{}
	}
	data, err := jsonMarshalIndent(clean)
	if err != nil {
		return fmt.Errorf("序列化禁用 IDE 配置失败: %w", err)
	}
	return writeFileAtomic(disabledHostsFile(stateDir), data, 0o600)
}

// SyncHosts 把 `dec_vault` 条目写入所有已安装宿主的用户级 MCP 配置。
//
// 代理启动时调用一次，端口变化时再调用一次（需求 2.4）：
// 这两个时机覆盖了「用户新装了 Cursor」与「本机端口被占用后改用别的端口」
// 两种会让条目失效的情况。
func SyncHosts(addr string) []HostResult {
	return SyncHostsFiltered(addr, nil)
}

// SyncHostsFiltered 按设备的禁用宿主列表同步用户级 `dec_vault` MCP 条目：
// 启用宿主写入或更新，禁用宿主移除 `dec_vault` 条目（不创建目录）。
func SyncHostsFiltered(addr string, disabled []string) []HostResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return []HostResult{{
			Name:   "全部",
			Status: HostFailed,
			Reason: fmt.Sprintf("取用户主目录失败：%v", err),
		}}
	}
	return syncHostsWithDisabled(DefaultHosts(home), MCPServerURL(addr), disabled)
}

// RemoveHosts 从所有宿主里移除 `dec_vault` 条目（需求 2.5）。
func RemoveHosts() []HostResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return []HostResult{{
			Name:   "全部",
			Status: HostFailed,
			Reason: fmt.Sprintf("取用户主目录失败：%v", err),
		}}
	}
	return removeHosts(DefaultHosts(home))
}

// InspectHosts 读出所有宿主当前的 `dec_vault` 条目，不做修改（需求 2.6）。
func InspectHosts() []HostResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return []HostResult{{
			Name:   "全部",
			Status: HostFailed,
			Reason: fmt.Sprintf("取用户主目录失败：%v", err),
		}}
	}
	return inspectHosts(DefaultHosts(home))
}

// MCPConfigPaths 返回各宿主的配置文件路径，供文档与排障对照。
func MCPConfigPaths() []HostResult {
	return InspectHosts()
}

// String 让人读得懂状态。
func (s HostStatus) String() string {
	switch s {
	case HostWritten:
		return "已写入"
	case HostRemoved:
		return "已移除"
	case HostSkipped:
		return "已跳过"
	case HostFailed:
		return "失败"
	}
	return "未知"
}
