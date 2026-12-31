package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 管理面的边界（需求 14.1、14.2、14.3）。
//
// 页面本身是静态资源，能测的是三件事：能被取到、自包含、以及
// “写操作都要二次确认、明文都不进列表”这些靠脚本结构保证的约束。

// getPath 用本机 Host 取一个 GET 路径。
func getPath(t *testing.T, l *Loopback, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:" + l.port()
	rec := httptest.NewRecorder()
	l.Handler().ServeHTTP(rec, req)
	return rec
}

// TestAdminPageServed 验证管理面页面与脚本都能取到。
func TestAdminPageServed(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})

	rec := getPath(t, l, "/admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("管理面应可读取，得到 %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Dec 管理面") {
		t.Fatalf("页面内容异常：%s", body)
	}
	// 六个页签是需求 14.1 列出的全部对象，缺一个就等于少一块功能。
	for _, page := range []string{"overview", "devices", "assets", "secrets", "history", "projects"} {
		if !strings.Contains(body, `data-page="`+page+`"`) {
			t.Fatalf("缺少页签 %s", page)
		}
	}

	js := getPath(t, l, "/admin.js")
	if js.Code != http.StatusOK {
		t.Fatalf("脚本应可读取，得到 %d", js.Code)
	}
	if ct := js.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("脚本 Content-Type 为 %q", ct)
	}
	if !strings.Contains(js.Body.String(), "function api(") {
		t.Fatal("脚本内容异常")
	}

	// 页面与脚本都内嵌在二进制里，随版本一起变。允许缓存就会出现
	// “升级了但浏览器还在跑旧脚本”，症状与新装的版本完全对不上。
	for _, path := range []string{"/admin", "/admin.js"} {
		if cc := getPath(t, l, path).Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("%s 缺少 no-store，得到 %q", path, cc)
		}
	}
}

func TestAdminShowsBuiltInIDEsReadOnly(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()
	_, card, found := strings.Cut(body, `id="supportedIDEs">`)
	if !found {
		t.Fatal("设置页缺少内置 IDE 清单")
	}
	card, _, _ = strings.Cut(card, "</div>")
	for _, want := range []string{"Antigravity", "Claude Code", "CodeBuddy", "Codex", "Cursor", "With", "清单只读"} {
		if !strings.Contains(card, want) {
			t.Errorf("清单缺少 %q", want)
		}
	}
	if strings.Count(card, `<th scope="row">`) != 6 {
		t.Errorf("清单应恰好有六个 IDE：%s", card)
	}
	for _, unexpected := range []string{"<code>dec</code>", "<input", "<select", "<button", "<form"} {
		if strings.Contains(card, unexpected) {
			t.Errorf("只读 IDE 清单不应包含 %q", unexpected)
		}
	}
}

// TestAdminPageIsSelfContained 验证页面不依赖任何外部资源。
//
// 代理是下载即跑的单文件程序，页面必须在断网、无 CDN 的环境里也能打开。
// 唯一允许的引用是脚本自己 /admin.js。
func TestAdminPageIsSelfContained(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()

	for _, bad := range []string{"http://", "https://", "//cdn", "<link rel=\"stylesheet\" href="} {
		if strings.Contains(body, bad) {
			t.Fatalf("页面不应引用外部资源：%s", bad)
		}
	}
	if !strings.Contains(body, `<script src="/admin.js"></script>`) {
		t.Fatal("页面应引用自己的脚本")
	}
}

// TestAdminJSConfirmsEveryWrite 验证脚本里每个写操作都经过二次确认。
//
// 这条约束靠代码结构保证：所有写方法都必须经由 confirmDo 触发。
// 用例的做法是检查每个高危方法体内都出现了 confirmDo，
// 因为这是唯一能在此层发现“新加了一个写按钮但忘了确认”的方式。
func TestAdminJSConfirmsEveryWrite(t *testing.T) {
	writes := map[string]string{
		"setKind":                  "set_device_kind",
		"revoke":                   "revoke_device",
		"openNewBundle":            "write_asset",
		"addAssetFile":             "newFilePath",
		"addFileItem":              "write_asset",
		"saveAssetFile":            "write_asset",
		"confirmBundleScope":       "bundle_scope",
		"revealSecret":             "read_secret",
		"editSecret":               "put_secret",
		"openSecretForm":           "put_secret",
		"removeSecret":             "delete_secret",
		"rollback":                 "rollback",
		"addLocalProject":          "/api/projects",
		"removeLocalProject":       "/api/projects",
		"addCloudProject":          "put_project",
		"removeCloudProject":       "delete_project",
		"editProjectSubscriptions": "put_project",
		"editSubscriptions":        "set_subscriptions",
		"saveUpdateInterval":       "settings",
		"runLegacyCleanup":         "/api/tools/legacy/execute",
		"restoreLegacy":            "/api/tools/legacy/restore",
		"deleteLegacyArchive":      "/api/tools/legacy/delete",
	}
	for fn, method := range writes {
		body := funcBody(t, adminJS, fn)
		if body == "" {
			t.Fatalf("找不到函数 %s", fn)
		}
		if !strings.Contains(body, "confirmDo(") {
			t.Fatalf("%s 没有走二次确认（它调用了 %s）", fn, method)
		}
		if !strings.Contains(body, method) {
			t.Fatalf("%s 里没有调用 %s", fn, method)
		}
	}
}

// TestAdminJSSecretNeverListed 验证明文不会出现在列表里。
//
// 列表会被截图、会被投屏，所以明文只能出现在单独的一块里，
// 并且必须由显式操作带出来。
func TestAdminJSSecretNeverListed(t *testing.T) {
	body := funcBody(t, adminJS, "loadSecrets")
	if strings.Contains(body, "read_secret") {
		t.Fatal("密钥列表不应读取明文")
	}
	if strings.Contains(body, ".value") {
		t.Fatal("密钥列表不应出现明文值")
	}
	// 明文只允许经由 showPlaintext 呈现，理由必须随请求带上去。
	reveal := funcBody(t, adminJS, "revealSecret")
	if !strings.Contains(reveal, "read_secret") {
		t.Fatal("查看明文应调用 read_secret")
	}
	if !strings.Contains(reveal, "reason") {
		t.Fatal("查看明文应带上理由")
	}
}

// TestAdminJSEscapesRenderedContent 验证渲染进页面的内容都过了转义。
func TestAdminJSEscapesRenderedContent(t *testing.T) {
	// 资产名、密钥名、提交说明都来自用户自己写的内容，
	// 直接拼进 innerHTML 会被一个引号搞坏页面结构。
	for _, fn := range []string{"loadBundles", "loadSecrets", "loadDevices", "loadHistory", "renderProjectCards",
		"renderLegacyScan", "renderLegacyResult", "renderLegacyHint", "loadLegacyArchives", "openLegacyArchive", "legacyPathLine"} {
		body := funcBody(t, adminJS, fn)
		if body == "" {
			t.Fatalf("找不到函数 %s", fn)
		}
		if !strings.Contains(body, "esc(") {
			t.Fatalf("%s 没有转义渲染内容", fn)
		}
	}
}

// TestAdminPageWrapsLongText 验证长路径不会把表格撑出卡片。
//
// 覆盖记录里的落点是一组绝对路径，其中没有任何空格，浏览器默认不换行。
// 少了下面的约束，表格会横向溢出、盖住右侧内容，而页面本身不会报任何错。
func TestAdminPageWrapsLongText(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()

	for _, rule := range []string{"overflow-wrap:", "td.paths", ".pathline"} {
		if !strings.Contains(body, rule) {
			t.Fatalf("表格缺少长文本换行约束：%s", rule)
		}
	}
	// 表头可以保持不换行，正文的 td 却必须允许断行，否则长路径只能撑破布局。
	if strings.Contains(body, "td { padding:7px 8px; border-bottom:1px solid var(--line); vertical-align:top; }") {
		t.Fatal("td 恢复了没有换行约束的写法")
	}

	// 落点必须一行一个，用顿号连成一串等于放弃所有断行机会。
	body = funcBody(t, adminJS, "loadDevices")
	if !strings.Contains(body, "pathline") {
		t.Fatal("覆盖记录的落点应逐行渲染")
	}
}

// TestAdminConnTagIsLive 验证右上角连接状态是活的，不是写死的文案。
//
// 这里曾经是一个真实的 bug：`#conn` 只写了初始文案「连接中」，脚本里从没有
// 任何地方更新它，于是无论代理是否正常，右上角永远停在「连接中」。
// 这个用例锁住三件事：脚本里有 refreshConn、启动时会调用它、且它读的是
// /api/status（页面是代理自己发的，这是唯一能反映云端可达性的来源）。
func TestAdminConnTagIsLive(t *testing.T) {
	if !strings.Contains(adminJS, "function refreshConn(") {
		t.Fatal("脚本里没有 refreshConn，状态标签无人更新")
	}
	body := funcBody(t, adminJS, "refreshConn")
	for _, want := range []string{"/api/status", "last_sync", "setConn("} {
		if !strings.Contains(body, want) {
			t.Fatalf("refreshConn 里没有用到 %s", want)
		}
	}

	// 启动阶段必须刷一次：否则首屏要等满一个轮询周期才有正确状态。
	start := adminJS[strings.Index(adminJS, "---------- 启动 ----------"):]
	if !strings.Contains(start, "refreshConn()") {
		t.Fatal("启动时没有调用 refreshConn")
	}
	// 状态标签常驻页头，不能只在概览页才更新。
	i := strings.Index(start, "setInterval(")
	if i < 0 {
		t.Fatal("找不到轮询定时器")
	}
	if !strings.Contains(start[i:], "refreshConn()") {
		t.Fatal("定时器里没有刷新连接状态")
	}

	// 页面初始文案不能是「连接中」这种永远成立的描述：脚本没跑起来时，
	// 它必须一眼就能看出是“还没读到”，而不是“正在连”。
	if strings.Contains(adminHTML, ">连接中<") {
		t.Fatal("页头仍是写死的「连接中」")
	}
}

// TestAdminRoutesShareGuard 验证管理面同样受 Host 校验保护。
//
// 管理面是最敏感的一块，如果它能被 DNS rebinding 打进来，
// 前面所有“不暴露公网页面”的设计都白做了。
func TestAdminRoutesShareGuard(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	for _, path := range []string{"/admin", "/admin.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "evil.example.com:" + l.port()
		rec := httptest.NewRecorder()
		l.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s 在外部 Host 下应被拒绝，得到 %d", path, rec.Code)
		}
	}
}

// TestAdminRejectsNonGet 验证管理面不接受写方法。
func TestAdminRejectsNonGet(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	for _, path := range []string{"/admin", "/admin.js"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Host = "127.0.0.1:" + l.port()
		rec := httptest.NewRecorder()
		l.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s 的 POST 应被拒绝，得到 %d", path, rec.Code)
		}
	}
}

// funcBody 粗略截取一个 JS 函数的函数体。
//
// 不引 JS 解析器：这里只需要“这个方法里有没有出现某个调用”，
// 用括号配对截取到函数结束就够了。
func funcBody(t *testing.T, src, name string) string {
	t.Helper()
	head := "function " + name + "("
	i := strings.Index(src, head)
	if i < 0 {
		return ""
	}
	start := strings.Index(src[i:], "{")
	if start < 0 {
		return ""
	}
	start += i
	depth := 0
	for j := start; j < len(src); j++ {
		switch src[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[start : j+1]
			}
		}
	}
	return ""
}

// TestAdminConfirmReenables 锁住确认框按钮的复位：成功后按钮停在禁用态，
// 下次 cloneNode 会把禁用一并复制，同一页面的第二次确认就再也点不了。
func TestAdminConfirmReenables(t *testing.T) {
	body := funcBody(t, adminJS, "confirmDo")
	clone := strings.Index(body, "ok.cloneNode(true)")
	reset := strings.Index(body, "fresh.disabled = false;")
	if clone < 0 || reset < clone || reset > strings.Index(body, "addEventListener") {
		t.Fatal("confirmDo 克隆确认按钮后应先复位 disabled")
	}
}

// TestAdminLegacyToolsSafety 锁住工具页旧版残留清理的三条页面约束。
func TestAdminLegacyToolsSafety(t *testing.T) {
	// 执行只回传指纹，不把任何路径交给代理：删什么只由代理重扫决定（需求 3.2）。
	// 改成流式之后仍是只回传指纹，只是换成 postProgress 以便显示进度。
	run := funcBody(t, adminJS, "runLegacyCleanup")
	if !strings.Contains(run, "fingerprint: v.fingerprint") {
		t.Fatal("执行请求应只带扫描指纹")
	}
	// 除指纹外不能再带路径之类的字段，否则页面就参与了「删什么」的决定。
	if strings.Contains(run, "v.items") && strings.Contains(run, "fingerprint: v.fingerprint, ") {
		t.Fatal("执行请求除指纹外还带了别的内容")
	}
	// 清理会跑几分钟。没有防重入，用户等不及就会连点，后端虽有锁保护不会
	// 并发破坏，但排队的请求随后照样执行，等于同一批文件处理两遍。
	if !strings.Contains(run, "if (!v || legacyBusy) return;") {
		t.Fatal("runLegacyCleanup 应在执行期间挡住重复点击")
	}
	// 失败也要解锁：否则一次失败之后按钮就永远点不动了。
	fi := strings.Index(run, "finally")
	if fi < 0 || !strings.Contains(run[fi:], "legacyBusy = false") {
		t.Fatal("runLegacyCleanup 应在 finally 里解除执行中标志，避免一次失败后永远点不动")
	}
	// 执行期间必须占住扫描区，那里还留着按钮就会被再点一次。
	busy := funcBody(t, adminJS, "renderLegacyBusy")
	if !strings.Contains(busy, "$('legacyScan').innerHTML") {
		t.Fatal("执行进行中应改写扫描区，避免残留的按钮被再次点击")
	}
	// 进度条引用的 CSS 变量必须真的存在，否则进度条没有颜色。
	if strings.Contains(busy, "var(--acc)") {
		t.Fatal("admin.css 里没有 --acc 变量，进度条会没有颜色")
	}
	// 概览只提示、不执行，也不放进 10 秒轮询（需求 3.4）。
	hint := funcBody(t, adminJS, "loadLegacyHint") + funcBody(t, adminJS, "renderLegacyHint")
	if strings.Contains(hint, "execute") || strings.Contains(hint, "runLegacyCleanup") {
		t.Fatal("概览提示不应触发清理")
	}
	if !strings.Contains(hint, "legacyHintLoaded") {
		t.Fatal("概览提示应每次打开页面只扫一次")
	}
	start := adminJS[strings.Index(adminJS, "---------- 启动 ----------"):]
	if strings.Contains(start[strings.Index(start, "setInterval("):], "Legacy") {
		t.Fatal("残留扫描不应放进轮询")
	}
	// 工具分区以独立卡片接入（需求 1.1、1.3）。
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()
	for _, want := range []string{`data-page="tools"`, `id="page-tools"`, `id="tool-legacy"`, `id="legacyHint"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("页面缺少 %s", want)
		}
	}
}

func TestAdminAddLocalProjectExternalGuidance(t *testing.T) {
	add := funcBody(t, adminJS, "addLocalProject")
	inspect := funcBody(t, adminJS, "inspectLocalProjectPath")
	if add == "" || inspect == "" {
		t.Fatalf("缺少 addLocalProject 或 inspectLocalProjectPath 函数")
	}
	if !strings.Contains(add, "inspectLocalProjectPath(") {
		t.Fatal("addLocalProject 应调用 inspectLocalProjectPath 预检路径")
	}
	if !strings.Contains(inspect, "/api/projects/check") {
		t.Fatal("inspectLocalProjectPath 应调用 /api/projects/check")
	}
	optEmpty := strings.Index(add, `<option value="">`)
	optSkills := strings.Index(add, `<option value="skills">`)
	optDocs := strings.Index(add, `<option value="documents">`)
	if optEmpty < 0 || optSkills < optEmpty || optDocs < optEmpty {
		t.Fatalf("主目录外授权范围必须以空值占位选项开头，不能默认选中权限")
	}
	if strings.Contains(add, " selected") {
		t.Fatal("addLocalProject 不应预选任何授权范围")
	}
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()
	if !strings.Contains(body, "button.pri:disabled") {
		t.Fatal("管理面样式应定义 button.pri:disabled")
	}
}

func TestAdminDeviceViewTab(t *testing.T) {
	l := newTestLoopback(t, LoopbackOptions{})
	body := getPath(t, l, "/admin").Body.String()
	for _, want := range []string{`data-page="device-view"`, `id="page-device-view"`, `id="dvDeviceBar"`, `id="dvWorkbench"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("管理面缺少设备视角元素 %s", want)
		}
	}
	if strings.Contains(body, `id="dvDeviceList"`) {
		t.Fatal("设备视角已改为顶部下拉切换，不应再渲染旧左侧栏 dvDeviceList")
	}

	writes := map[string]string{
		"dvRenameDevice":       "rename_device",
		"dvSetDeviceKind":      "set_device_kind",
		"dvRevokeDevice":       "revoke_device",
		"dvEditUserSubs":       "set_subscriptions",
		"dvEditDeviceHosts":    "set_device_hosts",
		"dvNewBundle":          "write_asset",
		"dvAddBundleFile":      "cfDvNewPath",
		"dvAddBundleFileItem":  "write_asset",
		"dvSaveBundleFile":     "write_asset",
		"dvAddProject":         "put_project",
		"dvAuthorizeProject":   "set_project_grant",
		"dvRevokeProjectGrant": "set_project_grant",
		"dvEditProjectSubs":    "put_project",
		"dvDeleteProject":      "delete_project",
		"dvRevealSecret":       "read_secret",
		"dvOpenSecretForm":     "put_secret",
		"dvEditSecret":         "put_secret",
		"dvDeleteSecret":       "delete_secret",
	}
	for fn, marker := range writes {
		fnSrc := funcBody(t, adminJS, fn)
		if fnSrc == "" {
			t.Fatalf("找不到函数 %s", fn)
		}
		if !strings.Contains(fnSrc, "confirmDo(") {
			t.Fatalf("%s 没有走二次确认（预期包含 %s）", fn, marker)
		}
		if !strings.Contains(fnSrc, marker) {
			t.Fatalf("%s 里缺少 %s", fn, marker)
		}
	}

	bar := funcBody(t, adminJS, "renderDvDeviceBar")
	if !strings.Contains(bar, `id="dvDeviceSelect"`) {
		t.Fatal("renderDvDeviceBar 应渲染顶部设备切换下拉框 dvDeviceSelect")
	}
	main := funcBody(t, adminJS, "renderDvMain")
	for _, tab := range []string{`data-dv-tab="assets"`, `data-dv-tab="projects"`, `data-dv-tab="secrets"`, `data-dv-tab="landing"`, `data-dv-tab="overrides"`, `data-dv-tab="status"`} {
		if !strings.Contains(main, tab) {
			t.Fatalf("renderDvMain 缺少子页签 %s", tab)
		}
	}
	if !strings.Contains(main, "renderDvBundlePage()") {
		t.Fatal("renderDvMain 应在打开 bundle 时切入二级页 renderDvBundlePage")
	}
	assetsTab := funcBody(t, adminJS, "renderDvAssetsTab")
	if strings.Contains(assetsTab, "<th>条目</th>") {
		t.Fatal("设备视角 Bundle 表不应再保留独立的「条目」列")
	}
	subIcon := funcBody(t, adminJS, "dvSubIcon")
	if !strings.Contains(subIcon, "<svg") || strings.Contains(subIcon, "http://") || strings.Contains(subIcon, "https://") {
		t.Fatal("dvSubIcon 应使用纯本地内联 SVG 图标")
	}
	bpage := funcBody(t, adminJS, "renderDvBundlePage")
	for _, want := range []string{`id="dvBundleBack"`, `data-bv-tab="edit"`, `data-bv-tab="secrets"`, `data-bv-tab="landing"`} {
		if !strings.Contains(bpage, want) {
			t.Fatalf("二级页 renderDvBundlePage 缺少 %s", want)
		}
	}
	bsec := funcBody(t, adminJS, "renderDvBundleSecretsHTML")
	if strings.Contains(bsec, "read_secret") || strings.Contains(bsec, ".value") {
		t.Fatal("二级页引用密钥列表不应读取或渲染明文值")
	}
	if !strings.Contains(bsec, "data-bv-jump-file") {
		t.Fatal("二级页引用密钥列表应支持点击跳转到对应引用文件")
	}
	landingTab := funcBody(t, adminJS, "renderDvLandingTab")
	for _, want := range []string{`id="dvDiagSearch"`, `id="dvDiagPlane"`, `data-dv-flt`, `renderDvDiagListHTML(`} {
		if !strings.Contains(landingTab, want) {
			t.Fatalf("renderDvLandingTab 缺少落盘明细筛选结构 %s", want)
		}
	}
	ovTab := funcBody(t, adminJS, "renderDvOverridesTab")
	for _, want := range []string{`id="dvOvSearch"`, `data-dv-ov-range`} {
		if !strings.Contains(ovTab, want) {
			t.Fatalf("renderDvOverridesTab 缺少覆盖记录筛选结构 %s", want)
		}
	}
	ovList := funcBody(t, adminJS, "renderDvOverridesListHTML")
	if !strings.Contains(ovList, "dvParseAssetID(") {
		t.Fatal("renderDvOverridesListHTML 应按 bundle 归类覆盖记录")
	}
	statusTab := funcBody(t, adminJS, "renderDvStatusTab")
	for _, forbidden := range []string{"credSlotsTable(", `id="dvDiagDetails"`, "该设备本地改动覆盖记录"} {
		if strings.Contains(statusTab, forbidden) {
			t.Fatalf("renderDvStatusTab 不应再包含已拆分或重复的结构 %s", forbidden)
		}
	}

	secTab := funcBody(t, adminJS, "renderDvSecretsTab")
	if strings.Contains(secTab, "read_secret") {
		t.Fatal("设备视角密钥列表不应直接读取明文")
	}
	if strings.Contains(secTab, ".value") {
		t.Fatal("设备视角密钥列表不应渲染明文值")
	}
	for _, want := range []string{"dvSecSearch", "data-dv-sec-flt", "data-dv-sec-view"} {
		if !strings.Contains(secTab, want) {
			t.Fatalf("renderDvSecretsTab 缺少 %s", want)
		}
	}
	for _, fn := range []string{"renderDvSecretsByKeyHTML", "renderDvSecretsByBundleHTML", "renderDvRefItemHTML"} {
		fnSrc := funcBody(t, adminJS, fn)
		if fnSrc == "" {
			t.Fatalf("找不到函数 %s", fn)
		}
		if strings.Contains(fnSrc, "read_secret") || strings.Contains(fnSrc, ".value") {
			t.Fatalf("%s 不应读取或渲染密钥明文值", fn)
		}
	}
	if !strings.Contains(funcBody(t, adminJS, "renderDvRefItemHTML"), "data-dv-open-bundle") ||
		!strings.Contains(funcBody(t, adminJS, "renderDvRefItemHTML"), "data-dv-open-file") {
		t.Fatal("renderDvRefItemHTML 应支持点击跳转到对应 Bundle 文件")
	}
	if !strings.Contains(funcBody(t, adminJS, "renderDvSecretsByBundleHTML"), "data-dv-open-bundle") ||
		!strings.Contains(funcBody(t, adminJS, "renderDvSecretsByBundleHTML"), "data-dv-open-file") {
		t.Fatal("renderDvSecretsByBundleHTML 应支持点击跳转到对应 Bundle 文件")
	}
	reveal := funcBody(t, adminJS, "dvRevealSecret")
	if !strings.Contains(reveal, "reason") {
		t.Fatal("设备视角查看明文应带上理由")
	}

	for _, fn := range []string{
		"renderDvDeviceBar", "renderDvHostsBar", "renderDvMain", "renderDvAssetsTab",
		"renderDvProjectsTab", "renderDvBundlePage", "renderDvBundleSecretsHTML",
		"renderDvRefItemHTML", "renderDvSecretsByKeyHTML", "renderDvSecretsByBundleHTML",
		"renderDvSecretsTab", "renderDvLandingTab", "renderDvDiagListHTML",
		"renderDvOverridesTab", "renderDvOverridesListHTML", "renderDvStatusTab",
	} {
		fnSrc := funcBody(t, adminJS, fn)
		if fnSrc == "" {
			t.Fatalf("找不到函数 %s", fn)
		}
		if !strings.Contains(fnSrc, "esc(") {
			t.Fatalf("%s 没有转义渲染内容", fn)
		}
	}
}

func TestAdminSubscriptionDeviceSelectsLocalByDefault(t *testing.T) {
	body := funcBody(t, adminJS, "loadSubscriptionDevices")
	if body == "" {
		t.Fatal("找不到函数 loadSubscriptionDevices")
	}
	for _, want := range []string{
		"api('devices')",
		"readProjectJSON('/api/status')",
		".catch(() => ({}))",
		"（本机）",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("loadSubscriptionDevices 缺少 %q", want)
		}
	}
	keepIdx := strings.Index(body, "if (keep && list.some((x) => x.id === keep)) sel.value = keep;")
	localIdx := strings.Index(body, "else if (localID && list.some((x) => x.id === localID)) sel.value = localID;")
	if keepIdx < 0 || localIdx < 0 || localIdx <= keepIdx {
		t.Fatalf("loadSubscriptionDevices 应先保留用户选择 keep，再回退选中本机 localID")
	}
}
