---
状态: 已接受
日期: 2026-12-19
关联: [0050](0050-mcp-entry-must-nest-in-mcpservers.md)、[0054](0054-with-in-startup-host-sync.md)、[0055](0055-mcp-entry-renamed-dec-vault.md)、[0056](0056-codebuddy-user-mcp-path.md)、[0057](0057-claude-mcp-path.md)
影响范围: 云端宿主表（internal/cloud/render/layout.go）、代理落点白名单（internal/agent/host.go）、代理启动登记（internal/agent/hosts.go）、JSON 合并落盘（internal/agent/apply.go）
---

# 内置支持 Antigravity 宿主（原样透传方案 A）

## 背景

2026-12-19 核对 Antigravity（App、IDE 与 CLI）官方实时文档与本机目录布局，确认三端已统一使用 `~/.gemini/config/`（全局）和 `.agents/`（项目级）：

- 用户级 Skill：`~/.gemini/config/skills/<name>/SKILL.md`（优先级高于跨工具的 `~/.agents/skills/`）
- 用户级 Rules：`~/.gemini/config/rules/*.md`
- 用户级 MCP：`~/.gemini/config/mcp_config.json`（`mcpServers` 容器，Streamable HTTP 原生接受 `url` 并保留 `disabled`；新建初始文件可能为 0 字节）
- 项目级 Skill：`<项目根>/.agents/skills/<name>/SKILL.md`
- 项目级 Rules：`<项目根>/.agents/rules/*.md`
- 项目级 MCP：`<项目根>/.agents/mcp_config.json`（Restricted Mode 下需先信任工作区）

同时发现两个关键约束：

1. 全新安装的 Antigravity 可能只创建了 `~/.gemini/antigravity` 或 `~/.gemini/antigravity-cli`，尚未创建 `~/.gemini/config`。
2. Antigravity `rules/` 只扫描一级 `.md` 文件，且要求 YAML frontmatter 声明合法 `trigger`（`always_on` / `model_decision` / `glob` / `manual`）；`.mdc` 或缺少 `trigger` 的 `.md` 会被静默丢弃。

## 决策

1. **云端渲染层**（`internal/cloud/render/layout.go`）：`allHosts` 与 `jsonKeyHosts` 加入 `"antigravity"`。
2. **代理落点白名单**（`internal/agent/host.go`）：新增 `"antigravity"`，展示名 `"Antigravity"`，`userDir: ".gemini/config"`、`projectDir: ".agents"`、`userMCP: ".gemini/config/mcp_config.json"`、`projectMCP: ".agents/mcp_config.json"`、`jsonKey: true`。同时把 `Resolve` 中 `projectMCP` 分支移到 `if !dirs.jsonKey` 检查之后，防止非 JSON 宿主在项目平面绕过校验。
3. **启动自动登记**（`internal/agent/hosts.go`）：`Host` 新增可选 `DetectDirs []string`；`antigravity` 依次探测 `~/.gemini/config`、`~/.gemini/antigravity`、`~/.gemini/antigravity-cli`，任一存在即视为已安装，写入固定到 `~/.gemini/config/mcp_config.json`。`entryFor` 走默认 `{"url": url}`，不附加 `type` 或 `transportType`。
4. **空白 JSON 容错**（`internal/agent/apply.go`）：`mergeJSONKey` 与 `removeJSONKey` 用 `len(bytes.TrimSpace(existing)) > 0` 判定是否已有内容，避免初始 0 字节或纯空白 `mcp_config.json` 被误判为损坏。
5. **Rules 原样透传（方案 A）**：Dec 保持「一份内容多落点共享」的模型，不在渲染层做按宿主转换。需要在 Antigravity 生效的规则直接编写为 `.md` 并声明合法 `trigger`。

## 被否方案

1. **项目平面使用 `.agent/`**：`With` 已把 `projectSkillBase` 定在 `.agent`（commit `fe94053`），两个宿主撞到同一条磁盘路径会触发外部项目按路径回执的归属冲突；且 `.agent/` 常作为仓库本地智能体工作区被 `.gitignore` 忽略。
2. **只探测 `~/.gemini` 或只探测 `~/.gemini/config`**：只探测 `~/.gemini` 会误判仅安装旧 Gemini CLI 的机器；只探测 `~/.gemini/config` 会跳过尚未创建 `config/` 的新装 Antigravity CLI/IDE 机器。
3. **云端渲染层自动把 `.mdc` 转成 `.md` 并补全 `trigger:`（方案 B）**：这会打破「单 `proto.File` 多 `Targets` 共享同一份 `Content`」的现有渲染与对账模型，需要按宿主拆出独立文件单元与哈希，复杂度高于当前收益。

## 验证

- 单测锁定：`TestResolveAntigravityPaths`、`TestResolveMCPOnlyForJSONHosts`（含 Codex 项目级拒绝）、`TestSyncHostsIncludesAntigravity`（0 字节文件、多目录探测、保留其他条目与 `disabled`、移除）、`TestSyncSkipsMissingHosts`（未安装不建 `.gemini`）、`TestApplyJSONKeyHandlesEmptyAndWhitespaceFile`、`TestAdminShowsBuiltInIDEsReadOnly`（6 个 IDE）、`TestRenderSkillAndRule`（12/6/6 落点）。
- 已知存量规则：`forge-robot`（缺 `trigger:`）与 `issue-handler`（`.mdc` 且缺 `trigger:`）升级后需按需改为带 `trigger` 的 `.md` 才能在 Antigravity 生效。
