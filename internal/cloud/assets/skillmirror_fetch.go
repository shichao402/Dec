package assets

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shichao402/Dec/internal/cloud/ssot"
	"github.com/shichao402/Dec/internal/frontmatter"
	"github.com/shichao402/Dec/internal/proto"
)

const (
	mirrorArchiveLimit = 8 << 20
	mirrorFileLimit    = 256 << 10
	mirrorContentLimit = 1 << 20
	mirrorMaxFiles     = 100
	mirrorMaxSkills    = 20
)

var (
	githubRepo    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)
	commitSHA     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	mirrorPart    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)
	deviceName    = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])$`)
	inlineCommand = regexp.MustCompile("!`[^`\\r\\n]+`|!```")
)

func normalizeMirrorSource(s proto.SkillMirrorSource) (proto.SkillMirrorSource, error) {
	if !githubRepo.MatchString(s.Repository) || strings.HasSuffix(s.Repository, ".git") || strings.HasSuffix(s.Repository, ".") {
		return s, fmt.Errorf("%w: 仓库必须是公开 GitHub 的 owner/repo", ErrSchema)
	}
	s.Repository = strings.ToLower(s.Repository)
	if s.Directory != "." && !portableMirrorPath(s.Directory) {
		return s, fmt.Errorf("%w: Skill 上级目录必须是仓库相对路径（仓库根用 .）", ErrSchema)
	}
	if s.Commit != "" && !commitSHA.MatchString(s.Commit) {
		return s, fmt.Errorf("%w: 提交必须是完整的 Git commit SHA", ErrSchema)
	}
	if len(s.Skills) == 0 || len(s.Skills) > mirrorMaxSkills {
		return s, fmt.Errorf("%w: 必须显式选取 1 到 %d 个 Skill", ErrSchema, mirrorMaxSkills)
	}
	s.Skills = append([]string(nil), s.Skills...)
	sort.Strings(s.Skills)
	for i, name := range s.Skills {
		if ssot.ValidateItemName(name) != nil || !portableMirrorPath(name) || (i > 0 && s.Skills[i-1] == name) {
			return s, fmt.Errorf("%w: Skill 名非法或重复：%q", ErrSchema, name)
		}
	}
	return s, nil
}

func portableMirrorPath(p string) bool {
	if len(p) > 220 || ssot.SafeRelPath(p) != nil {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		base, _, _ := strings.Cut(strings.ToLower(part), ".")
		if !mirrorPart.MatchString(part) || strings.HasSuffix(part, ".") || deviceName.MatchString(base) {
			return false
		}
	}
	return true
}

// Only fetch from fixed GitHub hosts. No redirects, cookies, credentials, Git
// checkout, plugin installers, hooks, symlinks or dependency execution.
var mirrorHTTP = &http.Client{
	Timeout:       18 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func fetchMirror(ctx context.Context, source proto.SkillMirrorSource) (proto.SkillMirrorSource, []AssetFile, error) {
	if source.Commit == "" {
		data, err := getMirrorBytes(ctx, "https://api.github.com/repos/"+source.Repository+"/commits/HEAD", 256<<10)
		if err != nil {
			return source, nil, fmt.Errorf("查询默认分支失败；也可手动填完整提交 SHA：%w", err)
		}
		var head struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal(data, &head); err != nil || !commitSHA.MatchString(head.SHA) {
			return source, nil, fmt.Errorf("%w: GitHub 未返回有效的提交 SHA", ErrSchema)
		}
		source.Commit = head.SHA
	}
	data, err := getMirrorBytes(ctx, "https://codeload.github.com/"+source.Repository+"/zip/"+source.Commit, mirrorArchiveLimit)
	if err != nil {
		return source, nil, err
	}
	files, err := readMirrorArchive(data, source)
	return source, files, err
}

func getMirrorBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Dec-Skill-Mirror")
	resp, err := mirrorHTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取 GitHub 来源失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub 来源返回 HTTP %d", resp.StatusCode)
	}
	return mirrorRead(resp.Body, limit)
}

func mirrorRead(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: 第三方内容超出 %d 字节上限", ErrSchema, limit)
	}
	return b, err
}

func readMirrorArchive(data []byte, source proto.SkillMirrorSource) ([]AssetFile, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: 来源不是合法 ZIP：%v", ErrSchema, err)
	}
	if len(z.File) > 20000 {
		return nil, fmt.Errorf("%w: 来源归档条目过多", ErrSchema)
	}
	_, repo, _ := strings.Cut(source.Repository, "/")
	root := repo + "-" + source.Commit
	licenses := map[string]bool{".": true}
	for d := source.Directory; d != "."; d = path.Dir(d) {
		licenses[d] = true
	}
	var files []AssetFile
	total := 0
	for _, f := range z.File {
		archiveRoot, rel, ok := strings.Cut(f.Name, "/")
		if !ok || !strings.EqualFold(archiveRoot, root) {
			return nil, fmt.Errorf("%w: GitHub 归档根与锁定版本不符", ErrSchema)
		}
		if rel == "" {
			continue
		}
		dest := ""
		for _, name := range source.Skills {
			dir := path.Join(source.Directory, name)
			if rel == dir {
				return nil, fmt.Errorf("%w: Skill 不是目录：%q", ErrSchema, rel)
			}
			if suffix, ok := strings.CutPrefix(rel, dir+"/"); ok {
				dest = "skills/" + name + "/" + suffix
				break
			}
		}
		if dest == "" && licenses[path.Dir(rel)] && mirrorLicense(path.Base(rel)) {
			dest = "upstream/" + rel
		}
		if dest == "" {
			continue
		}
		if f.Mode().IsDir() && strings.HasSuffix(rel, "/") {
			if !portableMirrorPath(strings.TrimSuffix(dest, "/")) {
				return nil, fmt.Errorf("%w: 非法来源目录 %q", ErrSchema, rel)
			}
			continue
		}
		if !portableMirrorPath(dest) || !f.Mode().IsRegular() || f.Mode().Perm()&0o111 != 0 || !mirrorDocument(dest) {
			return nil, fmt.Errorf("%w: 仅支持普通 Markdown 与许可证文件，不支持链接或脚本：%q", ErrSchema, rel)
		}
		if len(files) >= mirrorMaxFiles || f.UncompressedSize64 > mirrorFileLimit || total+int(f.UncompressedSize64) > mirrorContentLimit {
			return nil, fmt.Errorf("%w: 所选 Skill 超出文件数或解压大小上限", ErrSchema)
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		body, err := mirrorRead(r, mirrorFileLimit)
		_ = r.Close()
		if err != nil {
			return nil, err
		}
		total += len(body)
		if total > mirrorContentLimit {
			return nil, fmt.Errorf("%w: 所选 Skill 超出解压大小上限", ErrSchema)
		}
		files = append(files, AssetFile{Path: dest, Content: body})
	}
	return normalizeFiles(files)
}

func mirrorLicense(name string) bool {
	switch strings.ToUpper(name) {
	case "LICENSE", "LICENSE.MD", "LICENSE.TXT", "COPYING", "COPYING.MD", "COPYING.TXT":
		return true
	default:
		return false
	}
}

func mirrorDocument(rel string) bool {
	return strings.EqualFold(path.Ext(rel), ".md") || mirrorLicense(path.Base(rel))
}

// validateMirror also runs before restoring a history snapshot. Unselected
// files are never placed in the mirror, not even as hidden or auxiliary files.
func validateMirror(m ssot.BundleManifest, files []AssetFile) error {
	source, err := normalizeMirrorSource(*m.Mirror)
	if err != nil || source.Commit == "" || len(m.Items) != len(source.Skills) {
		return fmt.Errorf("%w: 无效的第三方来源声明", ErrSchema)
	}
	roots := map[string]bool{}
	for i, name := range source.Skills {
		it := m.Items[i]
		dir := "skills/" + name
		scope := m.Scope
		if scope == "" {
			scope = ssot.PlaneProject // historical mirrors were project-only
		}
		if it.Kind != ssot.KindSkill || it.Path != dir || it.Name != name || len(it.Planes) != 1 || it.Planes[0] != scope || len(it.Host) != 0 {
			return fmt.Errorf("%w: 第三方条目必须是声明中选取的项目级 Skill", ErrSchema)
		}
		roots[dir] = false
	}
	seen := map[string]string{}
	total, count := 0, 0
	for _, f := range files {
		if f.Path == ssot.FileManifest {
			continue
		}
		total += len(f.Content)
		count++
		if total > mirrorContentLimit || count > mirrorMaxFiles || len(f.Content) > mirrorFileLimit || f.Executable || !portableMirrorPath(f.Path) || !mirrorDocument(f.Path) || !utf8.Valid(f.Content) || bytes.ContainsRune(f.Content, 0) {
			return fmt.Errorf("%w: 第三方文件不符合纯文本限制：%q", ErrSchema, f.Path)
		}
		for p := f.Path; p != "."; p = path.Dir(p) {
			key := strings.ToLower(p)
			if other, ok := seen[key]; ok && other != p {
				return fmt.Errorf("%w: 第三方路径存在大小写冲突：%q 和 %q", ErrSchema, other, p)
			}
			seen[key] = p
		}
		if strings.HasPrefix(f.Path, "upstream/") && mirrorLicense(path.Base(f.Path)) {
			continue
		}
		// Some hosts expand inline shell commands before passing the prompt to
		// the model. A plain Markdown file is not sufficient by itself.
		if inlineCommand.Match(f.Content) {
			return fmt.Errorf("%w: 第三方 Skill 禁止内联命令：%q", ErrSchema, f.Path)
		}
		owned := false
		for dir := range roots {
			if suffix, ok := strings.CutPrefix(f.Path, dir+"/"); ok {
				owned = true
				if suffix != "SKILL.md" && strings.EqualFold(path.Base(suffix), "SKILL.md") {
					return fmt.Errorf("%w: 第三方 Skill 不允许额外的入口：%q", ErrSchema, f.Path)
				}
				if suffix == "SKILL.md" {
					if !frontmatter.IsDocumentSkill(f.Content, path.Base(dir)) {
						return fmt.Errorf("%w: %q 需要与目录同名的 name、description，且只允许信息型元数据", ErrSchema, f.Path)
					}
					roots[dir] = true
				}
				break
			}
		}
		if !owned {
			return fmt.Errorf("%w: 未选取的第三方文件 %q", ErrSchema, f.Path)
		}
	}
	for dir, ok := range roots {
		if !ok {
			return fmt.Errorf("%w: %s 缺少含 description 的 SKILL.md", ErrSchema, dir)
		}
	}
	return checkDescriptions(files)
}
