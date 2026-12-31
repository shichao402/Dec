# Dec 使用说明

这份文档面向使用者，回答三个问题：入口在哪、每个页面能干什么、怎么确认操作真的生效。

架构、协议、存储结构的实现细节见 `.agent/dec-cloud/requirements.md` 与 [docs/history/ARCHITECTURE.md](history/ARCHITECTURE.md)（后者描述已废弃的旧架构，仅供追溯）。

---

## 一、入口

### 管理面（日常操作都在这）

最省事的是双击托盘图标（下一节），会打开一个独立的「Dec 管理面」窗口。窗口全局只有一个，再次双击只会把它调到前面，不会开第二个。

也可以直接用浏览器打开，两个地址是同一个页面：

| 地址 | 说明 |
|---|---|
| `http://127.0.0.1:43679/admin` | 回环地址，永远可用 |
| `http://dec.localhost:43679/admin` | 由浏览器强制解析到本机（RFC 6761），不经过 DNS |

两个地址都只落在本机回环上，外部访问不到，所以不需要登录、密码或客户端证书。端口 43679 是默认值，用 `--port` 改过之后以托盘提示和管理面「概览」上显示的为准。

这个页面由本机的 `dec-agent` 进程提供。页面里的每次点击，都由 `dec-agent` 带着设备证书转发给云端 `https://dec.firoyang.com`，真正干活的是云端。

### 托盘图标

`dec-tray` 是一个只负责显示的小程序（macOS 在菜单栏，Windows 在任务栏右下角）。它不保存任何数据，退出它也不影响代理和同步。

| 图标 | 含义 |
|---|---|
| 绿 | 在线且与云端对齐 |
| 红 | 同步出错、版本未对齐，或重启后 30 秒内没恢复 |
| 紫 | 云端维护中 |
| 蓝色空心环 | 正在重启代理 |
| 灰 | 代理没在跑 |

同时有多种问题时只显示最要紧的一种，顺序是：维护 > 同步出错 > 版本未对齐 > 正常。鼠标悬停可以看到具体原因和当前访问地址。

操作：

- 双击：打开管理面窗口；窗口已开着时把它调到前面。窗口里点到外部链接会交给系统浏览器打开。关掉窗口不影响代理和托盘。
- macOS 单击，或 Windows 右键：弹出菜单。菜单里可以查看状态、查看日志、重启代理（代理没在跑时显示为"启动代理"）、退出托盘。
- macOS 上按住 Control 再单击，可以不等双击判定、立即弹出菜单。

管理面窗口在 Windows 上不占任务栏位置，和 macOS 不进 Dock 是同一个取舍：这个程序的入口只有托盘一处。窗口仍然出现在 Alt+Tab 里，被别的应用盖住时可以用键盘切回去；窗口最小化后双击托盘图标也能拉回。

安装：把同平台的 `dec-tray-*` 文件放到 `dec-agent` 所在目录（通常是 `~/.local/bin/`），再执行一次 `dec-agent install`，托盘会随登录自动启动。不想要托盘可以用 `dec-agent install --no-tray`。`dec-agent uninstall` 会把托盘一起卸掉。

托盘自己崩溃时会被系统自动拉起；在菜单里点"退出"则不会被拉起，直到下次登录。

### 根页面

```
http://127.0.0.1:43679/
```

只显示代理自身的连接状态，是排障用的。日常操作走 `/admin`。

### 云端地址

```
https://dec.firoyang.com
```

它监听服务器本机的 `127.0.0.1:8444`，公网 443 由 nginx 按域名原样透传过来（nginx 不解密）。只有四个端点允许不带设备证书访问：设备登记、客户端下载、一键安装脚本（`/install.sh`、`/install.ps1`）、健康检查。其余接口一律要求设备证书，直接从公网访问会失败。所以你的浏览器不能直接访问云端管理面，必须经过本机代理。

一键安装脚本与二进制同源自托管：装客户端不依赖 GitHub 可达。

---

## 二、两个 Dec 不要搞混

| | 旧一代（已废弃） | 新一代（当前） |
|---|---|---|
| 人机入口 | Console 桌面应用 | 浏览器打开 `127.0.0.1:43679/admin` |
| 二进制 | `~/.dec/bin/dec-server`、`dec-exec`、`dec-mcp` | `~/.local/bin/dec-agent` |
| 状态目录 | `~/.dec/` | `~/.dec-agent/` |
| 系统服务 | 由 Console 拉起 | `com.dec.agent`（launchd） |
| 落点命名 | `dec-<名字>` | 无前缀，直接用资产名 |

项目根目录的 `./dec` 是旧版 v1.13.146，能跑 `config`、`push`、`pull`、`search`，但它操作的是一个已经不存在的系统。不要用它。

判定当前跑的是不是新一代，看这一条：

```bash
curl -s http://127.0.0.1:43679/api/status
```

有 `server_url`、`device_id`、`aligned` 这些字段，说明新一代在正常工作。

---

## 二点五、MCP：让 Agent 直接读写 Dec

`dec-agent` 在 `http://127.0.0.1:43679/mcp` 上提供标准 MCP（Streamable HTTP）入口。Claude Code、Codex、Cursor 这些 Agent 只要配置了这一个地址，就能自己读写你的资产与密钥元数据，不需要你手动点管理面。

### 自动接入，不用手改配置

代理每次启动都会把一条名为 `dec_vault` 的内置条目写进本机已安装宿主的用户级配置（旧版本叫 `dec`，升级后自动迁移并删掉旧条目）：

| 宿主 | 配置文件 |
|---|---|
| Antigravity | `~/.gemini/config/mcp_config.json` |
| Claude Code | `~/.claude.json` |
| CodeBuddy | `~/.codebuddy/mcp.json` |
| Codex | `~/.codex/config.toml` |
| Cursor | `~/.cursor/mcp.json` |
| With | `~/.bg-agent/config-with-app/mcp_config.json` |

三条规则，都是为了不弄坏你已有的东西：

- 只覆盖 `dec_vault` 这一条，其它 MCP 服务器原样保留，连键顺序都不动。
- 宿主目录不存在就跳过，不替你创建 `~/.claude` 之类的空目录。
- 端口变了，下一轮启动会把地址更新成新端口。
- 你在宿主里把 `dec_vault` 关掉了（`disabled: true`），更新地址时保持关闭，不会被悄悄打开。

### 内置 IDE 清单

管理面「设置 → 内置支持的 IDE」列出 Antigravity、Claude Code、CodeBuddy、Codex、Cursor 和 With。这张清单随代理版本发布，只读，表示当前版本认识哪些宿主，不代表本机已安装。如需**按设备启停**某个 IDE 的资产下发与 `dec_vault` MCP 自动接入，请前往「设备视角 → 资产与订阅 → 管理 IDE」。

### With 桌面版：用户级与工程级

这里的「工程级」与「项目级」指同一个范围：With 对话所选的本地项目根目录。它不同于所有项目共用的用户级设置，也不同于 Knot 云端智能体所挂载的能力。

| 能力 | 用户级 | 工程级 |
|---|---|---|
| Skill | `~/.bg-agent/config-with-app/skills/<name>/SKILL.md` | `<项目根>/.agent/skills/<name>/SKILL.md` |
| MCP | 「智能体·技能 → MCP」管理；本地文件 `~/.bg-agent/config-with-app/mcp_config.json`，条目位于 `mcpServers` | 未确认 With 桌面版支持从仓库自动加载 MCP，不能类推 Skill 的 `.agent/` 目录。 |
| Rules | 「设置 → 上下文管理 → 用户规则」，或 `~/.agents/AGENTS.md` | `<项目根>/AGENTS.md`，With 在该项目的新对话中自动附带内容。 |

Dec 保留 `.with/mcp_config.json` 作为旧分发路径；Dec 写入此文件不等于 With 会加载它。`.agent/mcp_config.json`、`.agent/mcp.json` 和项目根 `.mcp.json` 也不是已验证的 With 入口。项目专用的 MCP 不应为绕过这一限制而改写到用户级，因为那会让其他项目也能使用它。

Dec 现在把 With 工程级 Skill 下发到 `.agent/skills/`。升级后在新对话里验证；不要把旧的 `.with/skills/` 当成有效目录，也不要直接删除整个 `.with/` 目录。Dec 不自动合并或覆盖 `AGENTS.md`，请把需要的项目规则写入已有文件；不要把 Dec 的 Rules 文件副本当成 With 的自动加载入口。

Skill 的 `SKILL.md` 至少包含 `name` 和 `description` 两项 YAML frontmatter。配置后新建对话，通过输入 `/技能名` 或明确请 With 使用该 Skill 验证，不要只检查磁盘上是否有文件。

With 的用户级 Streamable HTTP MCP 示例。使用 With 的配置界面添加，或合并到现有 `mcpServers`（不要覆盖其他条目或提交凭据）。`dec_vault` 通常已经由 Dec 自动注册，无需再添加一条：

```json
{
  "mcpServers": {
    "dec_vault": {
      "transportType": "streamable-http",
      "url": "http://127.0.0.1:43679/mcp"
    }
  }
}
```

依据：[With 桌面版 FAQ](https://iwiki.woa.com/p/4031123450)、[With 团队规则（AGENTS.md）](https://iwiki.woa.com/p/4020948061)、[With 桌面版技能与 MCP](https://iwiki.woa.com/p/4020590644)。

### Antigravity：用户级与工程级

Antigravity（App、IDE 与 CLI）三端共用同一套全局与项目落点：

| 能力 | 用户级 | 工程级 |
|---|---|---|
| Skill | `~/.gemini/config/skills/<name>/SKILL.md`（优先级高于 `~/.agents/skills/`） | `<项目根>/.agents/skills/<name>/SKILL.md` |
| MCP | `~/.gemini/config/mcp_config.json`，条目位于 `mcpServers` | `<项目根>/.agents/mcp_config.json`（Restricted Mode 下需先信任工作区） |
| Rules | `~/.gemini/config/rules/*.md` | `<项目根>/.agents/rules/*.md` |

代理启动登记的 `dec_vault` 条目只写 `url`（Streamable HTTP 原生接受 `url`，也兼容 `serverUrl`），并保留用户在宿主里设置的 `disabled` 开关；探测目录为 `~/.gemini/config`、`~/.gemini/antigravity`、`~/.gemini/antigravity-cli`（任一存在即视为已安装，不探测 `~/.gemini` 以免误判旧 Gemini CLI）。

**Rules 透传边界（ADR 0062）**：Dec 对规则文件原样透传，不做按宿主格式转换。Antigravity `rules/` 只扫描一级 `.md` 文件，且要求每份文件以合法 YAML frontmatter 声明 `trigger`（`always_on` / `model_decision` / `glob` / `manual`）；`.mdc` 文件或缺少 `trigger` 的 `.md` 文件会被 Antigravity 静默丢弃。需要在 Antigravity 生效的规则应直接写成 `.md` 并带 `trigger`。

### 排查命令

```bash
dec-agent mcp-config
```

它会打印当前条目内容、写到哪个文件、以及每个宿主的状态（已写入 / 已跳过 / 失败）和原因。Agent 里看不到 Dec 时先跑这条。

常见情况：

- 显示「配置目录不存在」：对应 IDE 没装，这是预期行为。
- 显示「已跳过：配置里没有 dec_vault 条目」：代理还没 restart 过。重启 `com.dec.agent` 后再看。
- 显示「失败」：多数是配置文件本身不是合法 JSON（手工编辑漏了逗号）。代理不会覆盖坏文件，按提示修好再重启。

### 工具清单

| 工具 | 作用 | 副作用 |
|---|---|---|
| `dec_status` | 服务端版本、要求的代理版本、协议版本、是否维护中、本机是否已对齐 | 无 |
| `dec_list_assets` | 列出所有 bundle 与条目 | 无 |
| `dec_read_asset` | 读一个 bundle 的完整内容（文本直接返回原文） | 无 |
| `dec_edit_asset_file` | 改已有文件的一段文本，其余文件与 manifest 原样保留。改 skill、rule 内容用这个 | 立即推送 + 进审计 |
| `dec_write_asset` | 整体替换一个 bundle（少传的条目即删除），只用于新建或增删文件、改 manifest | 立即推送 + 进审计 |
| `dec_delete_asset_item` | 按路径删一个条目 | 立即推送 + 进审计 |
| `dec_delete_bundle` | 删除整个 bundle（目录与 manifest 一起删） | 立即推送 + 进审计，不可逆 |
| `dec_list_secrets` | 列出密钥元数据 | 无 |
| `dec_put_secret` | 写入或更新密钥值 | 立即推送 + 进审计 |
| `dec_delete_secret` | 删除密钥 | 立即推送 + 进审计 |
| `dec_history` | 查资产或密钥的改动历史 | 无 |
| `dec_list_projects` | 列出项目登记 | 无 |
| `dec_put_project` | 新增或修改项目登记 | 进审计 |
| `dec_delete_project` | 删除项目登记 | 进审计 |
| `dec_list_subscriptions` | 查看各未吊销设备的用户平面订阅（`id`、`name`、`is_current` 本机标记与 `user_bundles` 列表） | 无 |
| `dec_set_subscriptions` | 整体替换指定未吊销设备的用户平面订阅（建议先用 `dec_list_subscriptions` 读取全集） | 立即推送 + 进审计 |

`dec_status` 返回的是对外可见状态，不含根密钥 ID、初始化入口开关这类服务端内部信息，也不含 revision。要看 revision 用 `dec_list_assets` 或 `dec_read_asset`。

### 限权：本地清单只是第一道限制

以下能力**不提供**给 MCP，而且不是「藏起来」而是服务端直接拒绝：

- 读密钥明文
- 设备管理（登记、吊销、改设备类型）
- 回滚到某个历史版本
- 轮换根密钥

代理里的工具清单只是减少误用的第一道门，真正的边界在服务端：即便有人绕过清单直接发请求，服务端也会按来源 `mcp` 拒绝这些操作。反过来说，写入是允许的——因为写入会进 git 历史、能再写一次覆盖，风险可控。

与 Web 管理面保持一致，来自「我的设备」（`mine`）的 MCP 来源可以通过 `dec_set_subscriptions` 调整同一账号下任意未吊销设备的用户平面订阅；服务端仍会校验目标设备未吊销、新增订阅的 bundle 已存在且属于用户平面，并写入 SSOT 提交与审计日志。只接收设备（`receiver`）不能跨设备修改订阅，登记、吊销、改设备类型、回滚与轮换根密钥仍一律拒绝。

---

## 三、管理面逐页说明

### 概览

两张卡片。本地代理显示当前二进制版本、设备 ID、是否与服务端版本对齐、上次同步时间、上次错误。云端服务显示服务端版本、要求的代理版本、协议版本、当前 revision。

`aligned` 是 `false` 时不会收到任何下发。以服务方式安装的代理会在几分钟内自动更新到要求版本，无需操作；也可以执行 `dec-agent update` 立即检查。自动更新的日志写在代理日志里，失败会弹一次系统通知并保留旧版本。前台运行、本地构建或设置了 `DEC_AUTO_UPDATE=0` 的代理不会自动更新，需要按提示重新安装。

定时检查的间隔由云端控制（默认 1 小时），在「设置」页调整，改一次对全部设备生效。

`last_error` 是排查问题的第一站，同步失败的原因都在这里。

### 设备

列出所有已登记设备、在线状态、操作系统架构、证书到期时间、`drift`（与本机实际文件的差异条数）。

可以做的操作：吊销设备、切换设备类型（我的设备 / 只接收设备）。

吊销立即生效，不依赖设备在线。吊销后，曾经渲染到那台设备上的密钥会进入下面的轮换清单，直到你逐个处理完。

`drift` 大于 0 表示云端期望的文件与设备上的实际文件不一致。正常情况下云端会自动补齐，长期不为 0 说明同步有问题。

### 资产

所有 bundle 列表，每个显示条目数和类型。

点开一个自有 bundle 可以看内容、编辑文件、新增文件、保存并下发。保存会立刻生成一次 commit 并推送到在线设备。自有资产内的密钥占位符由云端在渲染时替换，明文不会存进 git。

#### 分发平面

创建或导入 bundle 时要指定唯一的分发平面：**项目平面**由指定项目订阅，**用户平面**由指定设备订阅并落到宿主的全局目录。平面和来源无关。用 MCP 新建时传 `scope: user` 或 `scope: project`，也可在 manifest 中声明；编辑内容不会改变平面。

在「资产 → 浏览 → 变更分发平面」先预览影响，再选新平面的订阅目标（可留空）。确认后云端在同一次提交里移除旧平面订阅，并写入显式选中的新订阅。项目登记、本机目录授权及其他 bundle 的订阅不变。旧副本等设备下次同步时处理，仅清理有 Dec 托管记录且未被修改的文件；离线设备上线后再清理，旧版代理需升级。凭据文件的 `.ssh` 和 `.secrets` 落点绑定各自平面，不能直接跨平面迁移。内容回滚不会替代平面变更。

不自动改动存量双平面 bundle。要收敛成一个平面，可在管理面预览并确认；仍需两个平面时，请按用途拆成两个不同的 bundle（托管条目名也需区分）。

#### 第三方 Skill

在「资产 → 第三方 Skill 来源」选择分发平面，再输入 bundle 名、公开 GitHub 仓库（`owner/repo`）、Skill 上级目录和明确选择的 Skill 目录名。可以填完整 Git 提交 SHA，或留空预览默认分支的最新提交。预览会显示锁定提交和文件差异，不会修改已发布版本。确认发布后，云端保留来源与锁定提交、只读快照及历史。镜像列表中的「检查更新」会填好来源信息，可以重新预览和确认；不会自动发布上游更新。

以 Obsidian 为例：bundle 用 `obsidian-skills`，仓库用 `obsidianmd/obsidian-skills`，上级目录用 `plugins/obsidian/skills`，选 `obsidian-markdown`、`obsidian-bases` 和 `json-canvas`。首版只收普通 Markdown 和许可证文本，不执行安装器、不收脚本和符号链接，也不安装上游 MCP。Skill 元数据只允许 `name`、`description`、`license`、`compatibility`，不支持宿主内联命令。下发保持上游原文，不替换密钥或设备变量；仍需像审阅其他第三方指令一样审阅上游内容。

项目平面镜像在「项目」卡片上点「调整订阅」；用户平面镜像在「订阅」页选设备后订阅。MCP 可以读取已发布的镜像，并用 `dec_put_project` 或 `dec_set_subscriptions` 保存对应平面的订阅（整体替换列表，需保留原有 bundle）；不能维护镜像来源、改镜像内容或切换平面。项目平面不会回退到全局安装。

项目平面首次同步前，在目标设备的项目卡片上点「授权本机目录」。`dec_prepare_local_project` 可以预检登记状态，并生成预填的本机确认链接；打开链接不会自动授权。如果路径在用户主目录外（例如 Windows 的另一个盘），须在本机确认时主动选择「仅 Skill 文档」或「Skill 和 Rule 文档」。许可保存在这台设备，绑定项目 ID 和实际路径，不由云端或 MCP 授予。外部目录只同步获准的无密钥文档，不接受脚本、凭据、环境变量或 MCP。盘符根目录、网络路径、符号链接和 Windows 目录联接不能登记为外部目录；项目改路径须重新授权。原有「仅 Skill」许可不会自动扩大到 Rule。

退订只清理由本机记录为 Dec 写入且未被手工修改的文档；没有托管记录的旧版副本和同名文件不会覆盖或删除。撤销本机授权会停止访问并保留已有文件，如需清理，先退订并等待同步，再撤销授权。

### 密钥

密钥列表，默认遮蔽。可以新增、修改、删除。

点「查看明文」会在审计日志里留下一条记录。这不是防你，是留痕以便追溯。

删除仍被引用的密钥默认会被拒绝，避免把正在使用的东西删掉导致渲染失败。

### 历史

选资产或密钥，输入名字，查看该对象的提交历史。每次提交都有 revision、作者、来源设备、提交说明。

可以回滚到任意历史版本。回滚不是改写历史，而是把目标内容以一次新提交写回，所以回滚本身也能再被回滚。

### 项目

每个项目用一张卡片显示所属设备、目录、云端订阅和本机授权状态。「新增项目」只创建云端配置；首次同步前，在目标设备打开同一张项目卡片，点「授权本机目录」并核对路径。授权后调整订阅不需要重复确认目录；云端路径变更时不会沿用原授权。

云端订阅与本机授权仍可分别管理：删除云端项目不等于撤销本机授权，撤销本机授权也不会删除云端订阅。其他设备上的授权状态须到对应设备查看。

用户平面订阅单独管理，决定每台设备默认接收哪些 bundle，不属于项目订阅。

### 工具

一次性的本机运维动作，只在这台机器上执行、不经云端。目前是旧版残留清理：扫描旧版 Dec 留下的文件与配置条目，删除前整体压缩归档，可整份或单项还原。

### 设置

改的是云端全局设置，写入即对全部设备生效。

目前只有一项：自动更新的检查间隔。它只是兜底节奏——版本一旦不对齐，握手会立刻叫醒代理检查一次，所以间隔决定的是"平时多久探测一次发布清单"，不影响发版后对齐的速度。允许 15 分钟到 24 小时，默认 1 小时。

权威值只存在云端（`config/settings.json`），代理每次握手读一次、本地不落盘。所以改完不需要重启任何服务，设备在下一轮握手后按新节奏走；正在等待的循环会被唤醒并按新值重新计时，已经睡下的时间不折算。

这一页下半部分显示本机代理最近一次握手拿到的间隔，用来核对"这台机器实际按什么节奏在查"。

> 折叠说明：只有管理面与 CLI 能改这个值，MCP 来源只能读。理由见 [ADR 0059](history/decisions/0059-update-interval-from-server.md)。

### 设备视角

独立的聚合管理页签，不改动原有八个页签。顶部通过**设备下拉框**（按活跃设备 / 已吊销分组）切换任意设备，并在同一栏展示在线/对齐状态与快捷操作（重命名、切换设备类型、吊销，不能吊销当前本机）。下方全宽工作区分为六个页签：

- **资产与订阅**：顶部汇总同步状态（有异常时直接置顶列出，全正常时一行显示总文件数），下方展示该设备启用的内置 IDE 并可点击「管理 IDE」按设备开关（采用黑名单语义，未来新增内置 IDE 默认启用；取消勾选后会通过哈希守卫安全清理该 IDE 下未被修改的 Dec 托管副本，不动用户自有文件，并移除 `dec_vault` MCP 条目）。再往下管理该设备的用户平面全局订阅与 bundle（表格以图标显示订阅状态、比例徽章显示落盘进度、条数显示引用密钥）。点击任意 bundle 的「浏览 / 编辑」或密钥条数会进入**全宽二级详情页**，内置三个切页：`文件编辑`、`引用密钥`（可直接创建、填理由查看、改值，点击文件名跳转编辑，并展示其他 bundle 的引用）、`本机落盘`（按条目分组查看），支持一键返回。
- **项目**：独立管理选定设备的项目平面资产、目录授权与订阅。支持新增项目、远程下发或撤销目录授权（主目录外路径仍需显式选择「仅 Skill 文档」或「Skill 和 Rule 文档」；校验失败原因会回传显示），并可查看该项目对应的落盘状态与项目平面 bundle。
- **密钥**：围绕「被谁引用」组织，清晰区分**本设备已引用**、**其他 Bundle 引用（本设备未订阅）**、**未被任何资产引用**三类；支持按状态筛选、搜索（密钥名 / 说明 / 引用 bundle / 文件路径）、切换「按密钥」或「按引用 Bundle」视图，所有引用均可点击直接跳转对应 bundle 文件编辑。支持新增、改值、删除及填理由查看明文（记入审计，列表永不显示明文）。
- **落盘明细**：独立页签，合并原「落盘明细诊断」与「凭据落点」，支持按类型（全部 / 异常与待处理 / 凭据与环境 / MCP / Skill / Rule）、平面（全部 / 用户 / 项目）筛选和关键字搜索，并按「Bundle → 资产类型（大型 Skill 按名称再分组）」两级分类展示。
- **覆盖记录**：独立页签展示本机托管文件被手动修改后自动覆盖回基线的历史记录（云端每台设备最多保留最近 200 条），支持按时间范围筛选（全部 / 近 24 小时 / 近 7 天 / 近 30 天）、搜索、按 Bundle 分组并按条目聚合折叠多次记录。
- **状态**：精简后只保留**渲染告警**（置顶并可跳转对应 bundle）、去重后的**设备基础信息**、**本机代理状态**（选中本机时）以及前往「落盘明细」「覆盖记录」的快捷汇总栏。

---

## 四、怎么确认操作生效

不需要靠感觉，三步可验证。

### 第一步：确认云端收到了

```bash
curl -s -X POST http://127.0.0.1:43679/api/call \
  -H 'Content-Type: application/json' \
  -d '{"method":"list_assets","payload":{}}'
```

返回里能看到 bundle 和条目数。数字变了，说明云端已提交。

### 第二步：确认 commit 生成了

```bash
curl -s -X POST http://127.0.0.1:43679/api/call \
  -H 'Content-Type: application/json' \
  -d '{"method":"history","payload":{"kind":"asset","id":"<bundle名>"}}'
```

每次写入都应该有一条新记录。

### 第三步：确认文件落到设备上了

直接看落点目录：

```bash
ls -la <项目路径>/.claude/skills/
```

或者在管理面「设备」页看 `drift` 是否回到 0。回到 0 就是完全收敛。

### 另一步：对生产做线上验收

前面三步验的是本机代理。要验生产服务器此刻的真实状态，用：

```bash
scripts/acceptance.sh --remote
```

它会通过 SSH 把 `scripts/acceptance-prod.sh` 送到生产机上执行，不在服务器留文件。全部检查只读，唯一的写操作是一句 `hello`。

**不要在本机直接跑 `acceptance-prod.sh`。** 它断言的是服务器上的事实（进程在不在、证书何时到期、资产目录有没有残留）。在本机跑不会连不上，而是把宿主机的 OpenSSL 版本、BSD `date`、缺失的免密 sudo 逐条算成失败，看起来像线上出了故障。脚本检测到非 Linux 会直接拒绝并提示正确用法。

结果里的三类要分开看：`[PASS]` 是验过且没问题，`[FAIL]` 是真有问题，`[SKIP]` 是本该有结论但没拿到（权限或工具缺失）。`[SKIP]` 不算通过，汇总会单独列出未覆盖项；需要它们时补上免密 sudo 再跑一次。`[····]` 只是说明性条目，不需要结论。

---

## 五、断代清理

旧一代的产物还留在这台机器上，占 474M，并铺在 26 个项目里。清理脚本在 `scripts/`。

### 先看清楚要删什么

```bash
bash scripts/purge-legacy-dec.sh
```

默认预演，只打印清单，不动任何文件。确认清单无误再往下。

### 真正执行

```bash
bash scripts/purge-legacy-dec.sh --apply
```

### 连 .secrets 一起删

```bash
bash scripts/purge-legacy-dec.sh --apply --purge-secrets
```

默认不删 `.secrets/`，因为里面是凭据，删了不可恢复。确认里面的东西都不需要了再加这个参数。

### Windows 端

本机预演：

```powershell
powershell -ExecutionPolicy Bypass -File .\purge-legacy-dec.ps1
```

本机执行：

```powershell
powershell -ExecutionPolicy Bypass -File .\purge-legacy-dec.ps1 -Apply
```

### 通过网络即时执行

两台机器在同一局域网时，在 macOS 这边起一个临时分发服务：

```bash
bash scripts/serve-purge.sh
```

它会打印出可以直接粘贴到 Windows 的命令，以及本机的局域网 IP。服务默认 300 秒后自动退出。

在 Windows 的 PowerShell 里执行预演：

```powershell
irm http://192.168.x.x:8765/purge-legacy-dec.ps1 | iex
```

确认清单后执行：

```powershell
$env:PURGE_APPLY='1'; irm http://192.168.x.x:8765/purge-legacy-dec.ps1 | iex
```

Windows 端也可以用同一条命令拉取并执行 macOS 脚本（需要 bash 环境，例如 Git Bash）：

```bash
curl -fsSL http://192.168.x.x:8765/purge-legacy-dec.sh | bash
```

### 清理脚本保护什么

任何情况下都不碰这些：

- `~/.dec-agent/`（新代理状态）
- `~/Library/LaunchAgents/com.dec.agent.plist`（新代理服务）
- `~/.local/bin/dec-agent`（新代理二进制）
- 各项目 IDE 目录里不带 `dec-` 前缀的条目（旧系统留下的资产副本）

判定依据是新旧两代的落点命名规则不同：旧带 `dec-` 前缀，新不带。这个差异已被实测验证。

### 清理后必须重启代理

`dec-agent` 在清理期间可能还持有旧路径的句柄。清理完成后重启：

```bash
launchctl kickstart -k gui/$(id -u)/com.dec.agent
```

然后访问 `http://127.0.0.1:43679/admin` 确认管理面仍然正常，`drift` 为 0。

---

## 六、常见问题

### 管理面打不开

先换个地址试：托盘窗口打不开时，用浏览器访问 `http://127.0.0.1:43679/admin`，再不行用 `http://dec.localhost:43679/admin`。都打不开，说明代理没在跑：

```bash
launchctl list | grep dec.agent
```

没有输出说明服务没起来，重新加载：

```bash
launchctl load ~/Library/LaunchAgents/com.dec.agent.plist
```

### 托盘图标不见了

点过菜单里的"退出"后，托盘要到下次登录才会出现。想马上找回来：

```bash
launchctl kickstart -k gui/$(id -u)/com.dec.tray
```

如果提示找不到这个服务，说明托盘没装上，确认 `dec-tray-*` 文件在 `dec-agent` 同目录后重新执行 `dec-agent install`。

### 日志在哪

本机代理只写一个日志文件：`~/.dec-agent/logs/agent.log`，写满后轮转为 `agent.log.1`、`agent.log.2` 等。托盘菜单里的"查看日志"打开的就是它。旧版本留下的 `agent.err.log` 之类的文件已经不再写入，可以删掉。

### 右上角的状态标签

页头那个标签反映的是「本机代理能不能连上云端」，每 10 秒向 `/api/status` 取一次。它曾经是一句写死的「连接中」，无论代理是否正常都不变，所以如果你的页面还停在「连接中」，先确认代理是新版本：

```bash
dec-agent --version
```

正常状态的几种读法：

| 标签 | 含义 | 要不要处理 |
| --- | --- | --- |
| 检查中 | 页面刚打开，还没读到 `/api/status` | 等一秒会自动变 |
| 连接中 | 代理已启动，正在完成第一轮对账 | 等一轮长轮询，通常 30 秒内 |
| 已连接 | 代理与服务端正常 | 不用管，悬停可看最近对账时间 |
| 维护中 | 服务端正在部署，此时不能写入 | 等部署结束 |
| 需更新 | 代理版本与服务端要求不一致 | 服务方式安装的会自动更新；持续不消失时执行 `dec-agent update` 看原因，或按提示重新安装 |
| 连接异常 | 有 `last_error`，或超过 3 分钟没成功对账 | 见下 |
| 代理未响应 | 取不到 `/api/status`，代理正在重启或已退出 | 见「管理面打不开」 |
| 未登记 | 这台机器还没有设备身份 | 执行 `dec-agent register` |

「连接中」只是启动瞬间的过渡态。停在这里超过一轮对账（约 30 秒）说明首轮没走完，查 `last_error`：

```bash
curl -s http://127.0.0.1:43679/api/status
```

常见原因是版本未对齐（`aligned: false`），或设备证书过期。

判定用的是 `last_sync` 的新鲜度而不是 `last_error`：错误一旦被下一轮成功对账覆盖就会消失，只看它会让断连迟迟不显现。所以「连接异常」也可能在 `last_error` 为空时出现，此时看的是“多久没有成功对账”。

### 升级后页面还是旧的

`/admin` 与 `/admin.js` 都内嵌在二进制里，随版本一起变，两个路由都带了 `Cache-Control: no-store`。如果升级后行为仍像旧版本，先强刷（`Cmd+Shift+R`）；还不对就确认二进制真的换了：

```bash
curl -s http://127.0.0.1:43679/admin.js | grep -c refreshConn
```

返回 0 说明跑的还是旧脚本，检查 `dec-agent --version` 和你重启的是不是同一个服务。

### 改完资产，设备上没变化

看「设备」页的 `drift`。如果一直是 0 但文件没变，说明设备不在线，云端会在设备上线时补齐。如果 `drift` 大于 0 且长期不降，看 `last_error`。

### 想确认某个操作有没有生效

按上面「四、怎么确认操作生效」的三步走。不要凭印象判断。

### 旧 CLI 还能用，要紧吗

项目根目录的 `./dec` 是旧版，它操作的 `~/.dec` 已经不存在了，跑它会报错或做出无意义的事。清理脚本会处理掉它依赖的环境。它本身是个文件，可以直接删。
