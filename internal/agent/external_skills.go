package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/shichao402/Dec/internal/proto"
)

var documentPart = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)

func permitsExternalDocument(scope proto.ProjectDocumentScope, p string) bool {
	if scope != proto.ProjectSkillsAndRules && !(scope == proto.ProjectSkillsOnly && strings.HasPrefix(p, DirSkills+"/")) {
		return false
	}
	return externalDocumentPath(p)
}

func externalDocumentPath(p string) bool {
	parts := strings.Split(p, "/")
	if len(parts) < 2 || !filepath.IsLocal(filepath.FromSlash(p)) {
		return false
	}
	for _, part := range parts {
		if !documentPart.MatchString(part) || strings.HasSuffix(part, ".") {
			return false
		}
	}
	last := strings.ToLower(parts[len(parts)-1])
	switch parts[0] {
	case DirSkills:
		return len(parts) >= 3 && (strings.HasSuffix(last, ".md") || last == "license" || last == "license.txt" || last == "copying" || last == "copying.txt")
	case DirRules:
		return len(parts) == 2 && (strings.HasSuffix(last, ".md") || strings.HasSuffix(last, ".mdc"))
	}
	return false
}

// cleanPathKey compares native paths with the same case convention as filepath.Rel.
func cleanPathKey(p string) string {
	p = filepath.Clean(filepath.FromSlash(p))
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func openExternalProject(p string) (*os.Root, error) {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) || filepath.Dir(p) == p || strings.HasPrefix(p, `\\`) {
		return nil, fmt.Errorf("%w: 外部项目必须是具体的本机目录，不能是根目录或网络路径", ErrNotAllowed)
	}
	base := filepath.VolumeName(p) + string(filepath.Separator)
	if !localProjectVolume(base) {
		return nil, fmt.Errorf("%w: 外部项目必须位于本机磁盘", ErrNotAllowed)
	}
	volume, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("%w: 无法打开外部项目 %q: %v", ErrNotAllowed, p, err)
	}
	defer volume.Close()
	rel, err := filepath.Rel(base, p)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%w: 无法定位外部项目 %q", ErrNotAllowed, p)
	}
	if err := checkPlainPath(volume, rel, false, false); err != nil {
		return nil, err
	}
	before, err := volume.Lstat(rel)
	if err != nil || !plainProjectDir(before) {
		return nil, fmt.Errorf("%w: 外部项目不是实际目录: %q", ErrNotAllowed, p)
	}
	root, err := volume.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	after, err := root.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		_ = root.Close()
		return nil, fmt.Errorf("%w: 外部项目目录已变化: %q", ErrNotAllowed, p)
	}
	return root, nil
}

func validateExternalProject(p string) error {
	root, err := openExternalProject(p)
	if err != nil {
		return err
	}
	return root.Close()
}

// Check existing components from the root down. os.Root also confines the
// subsequent I/O to the opened directory if a component changes afterwards.
func checkPlainPath(root *os.Root, name string, file, missingOK bool) error {
	parts := strings.Split(name, string(filepath.Separator))
	for i := range parts {
		p := filepath.Join(parts[:i+1]...)
		st, err := root.Lstat(p)
		if errors.Is(err, os.ErrNotExist) && missingOK {
			return nil
		}
		good := false
		if err == nil {
			if file && i == len(parts)-1 {
				good = st.Mode().IsRegular() && !isProjectReparse(st)
			} else {
				good = plainProjectDir(st)
			}
		}
		if !good {
			return fmt.Errorf("%w: %q 必须是实际目录或普通文件，不能经过链接或目录联接: %v", ErrNotAllowed, filepath.Join(root.Name(), p), err)
		}
	}
	return nil
}

func plainProjectDir(st os.FileInfo) bool {
	return st.IsDir() && st.Mode()&os.ModeSymlink == 0 && !isProjectReparse(st)
}

func (r *Resolver) openExternalDocument(t proto.Target) (*os.Root, string, error) {
	return r.openExternalDocumentAt(t, "")
}

func isLegacyWithProjectSkill(t proto.Target, project, full string) bool {
	return t.Root == "with" && t.Plan == proto.PlanProject && full != "" && strings.HasPrefix(t.Path, DirSkills+"/") &&
		cleanPathKey(full) == cleanPathKey(filepath.Join(project, ".with", filepath.FromSlash(t.Path)))
}

// receiptPath is nonempty only when removing a file that Dec previously wrote.
func (r *Resolver) openExternalDocumentAt(t proto.Target, receiptPath string) (*os.Root, string, error) {
	project, ok := r.projects[t.ProjectID]
	dirs, known := hosts[t.Root]
	if !ok || !permitsExternalDocument(r.externalDocs[t.ProjectID], t.Path) || t.Plan != proto.PlanProject || isWithin(r.home, project) ||
		t.ProjectPath == "" || cleanPathKey(project) != cleanPathKey(t.ProjectPath) ||
		!known || t.Root == RootDec || dirs.projectDir == "" {
		return nil, "", fmt.Errorf("%w: 项目 %q 未授权此路径下的 Skill 或 Rule", ErrNotAllowed, t.ProjectID)
	}
	base := dirs.projectBaseFor(t.Path)
	if isLegacyWithProjectSkill(t, project, receiptPath) {
		// Only removal may resolve the legacy root, and it checks the receipt's hash.
		base = ".with"
	}
	name := filepath.Join(base, filepath.FromSlash(t.Path))
	root, err := openExternalProject(project)
	if err != nil {
		return nil, "", err
	}
	if err := checkPlainPath(root, name, true, true); err != nil {
		_ = root.Close()
		return nil, "", err
	}
	return root, name, nil
}

// A receipt is proof of ownership for one file, not a local copy of the cloud
// subscription manifest. Third-party files must stay byte-for-byte unmodified.
type externalReceipt struct {
	ID, Path, Hash string
	Target         proto.Target
}

func (w *Writer) receiptDir() string { return filepath.Join(w.stateDir, "external-documents") }

func (w *Writer) receiptPath(full string) string {
	h := sha256.Sum256([]byte(cleanPathKey(full)))
	return filepath.Join(w.receiptDir(), hex.EncodeToString(h[:])+".json")
}

func (w *Writer) externalReceiptAt(full string) (externalReceipt, error) {
	var receipt externalReceipt
	if w.stateDir == "" {
		return receipt, fmt.Errorf("%w: 缺少外部项目托管记录目录", ErrNotAllowed)
	}
	data, err := os.ReadFile(w.receiptPath(full))
	if err != nil {
		return receipt, err
	}
	if err := jsonUnmarshal(data, &receipt); err != nil {
		return receipt, err
	}
	if !filepath.IsAbs(receipt.Path) || cleanPathKey(receipt.Path) != cleanPathKey(full) || receipt.ID == "" || receipt.Hash == "" {
		return receipt, fmt.Errorf("%w: 无效的外部项目托管记录", ErrNotAllowed)
	}
	return receipt, nil
}

func (w *Writer) applyExternalDocument(t proto.Target, full string, f proto.File) error {
	if f.ID == "" || f.Format != proto.FormatWhole || f.Secret || f.Key != "" || (f.Mode != 0 && f.Mode != 0o644) || strings.IndexByte(f.Content, 0) >= 0 {
		return fmt.Errorf("%w: 外部项目只接受不含密钥的 Skill 或 Rule 文档", ErrNotAllowed)
	}
	prev, err := w.externalReceiptAt(full)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	root, rel, err := w.resolver.openExternalDocument(t)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = root.Lstat(rel)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	if !missing {
		if prev.ID != f.ID || prev.Target.ProjectID != t.ProjectID {
			return fmt.Errorf("%w: %q 已存在且不属于本条托管记录", ErrNotAllowed, full)
		}
		old, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		if prev.Hash != hashOf(old) {
			return fmt.Errorf("%w: %q 已被本地修改", ErrNotAllowed, full)
		}
		if string(old) == f.Content {
			return nil
		}
	}
	if err := writeExternalDocument(root, rel, f.Content, missing); err != nil {
		return err
	}
	receipt := externalReceipt{ID: f.ID, Path: full, Hash: hashOf([]byte(f.Content)), Target: t}
	data, err := jsonMarshalIndent(receipt)
	if err != nil {
		return err
	}
	return writeFileAtomic(w.receiptPath(full), data, 0o600)
}

func writeExternalDocument(root *os.Root, name, content string, create bool) error {
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	staged := name
	if !create {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		staged = filepath.Join(dir, ".dec-tmp-"+hex.EncodeToString(nonce[:]))
	}
	f, err := root.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if !create {
		defer root.Remove(staged)
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		if create {
			_ = root.Remove(name)
		}
		return err
	}
	if create {
		return nil
	}
	return root.Rename(staged, name)
}

func (w *Writer) hashLanding(id, p string, format proto.Format, key string) (string, error) {
	p = filepath.FromSlash(p)
	if isWithin(w.home, p) {
		return HashFile(p, format, key)
	}
	if format != proto.FormatWhole || !filepath.IsAbs(p) || key != "" {
		return "", ErrNotAllowed
	}
	receipt, err := w.externalReceiptAt(p)
	if err != nil {
		return "", err
	}
	if receipt.ID != id {
		return "", ErrNotAllowed
	}
	root, rel, err := w.resolver.openExternalDocument(receipt.Target)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if cleanPathKey(filepath.Join(root.Name(), rel)) != cleanPathKey(p) {
		return "", ErrNotAllowed
	}
	data, err := root.ReadFile(rel)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return hashOf(data), nil
}

// reconcileExternalDocuments cleans up by the project's desired targets, not
// by asset ID alone: another project may still subscribe to that same asset.
func (w *Writer) reconcileExternalDocuments(scope *proto.ProjectDocuments) ([]string, error) {
	if scope == nil || len(scope.Projects) == 0 || w.stateDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(w.receiptDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	projects := make(map[string]string, len(scope.Projects))
	for _, project := range scope.Projects {
		projects[project.ID] = cleanPathKey(project.Path)
	}
	wanted := make(map[string]string)
	for _, doc := range scope.Files {
		for _, target := range doc.Targets {
			if _, ok := projects[target.ProjectID]; !ok {
				continue
			}
			if full, err := w.resolver.Resolve(target); err == nil {
				wanted[cleanPathKey(full)] = doc.ID
			}
		}
	}
	keep := func(id string) bool {
		for _, blocked := range scope.Keep {
			if id == blocked || strings.HasPrefix(id, blocked+"/") ||
				(strings.HasPrefix(blocked, "bundle:") && strings.HasPrefix(id, "asset:"+strings.TrimPrefix(blocked, "bundle:")+":")) {
				return true
			}
		}
		return false
	}
	var removed []string
	var failures []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		file := filepath.Join(w.receiptDir(), entry.Name())
		data, err := os.ReadFile(file)
		var receipt externalReceipt
		if err == nil {
			err = jsonUnmarshal(data, &receipt)
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		id := receipt.Target.ProjectID
		project, selected := projects[id]
		local, registered := w.resolver.projects[id]
		if !selected || !registered || project != cleanPathKey(local) || project != cleanPathKey(receipt.Target.ProjectPath) ||
			!permitsExternalDocument(w.resolver.externalDocs[id], receipt.Target.Path) || keep(receipt.ID) || wanted[cleanPathKey(receipt.Path)] == receipt.ID {
			continue
		}
		if filepath.Base(w.receiptPath(receipt.Path)) != entry.Name() || receipt.ID == "" || receipt.Hash == "" {
			continue
		}
		if isLegacyWithProjectSkill(receipt.Target, local, receipt.Path) {
			// Do not remove a still-subscribed old copy until the new landing is owned.
			next, err := w.resolver.Resolve(receipt.Target)
			if err != nil {
				continue
			}
			if wanted[cleanPathKey(next)] == receipt.ID {
				if current, err := w.externalReceiptAt(next); err != nil || current.ID != receipt.ID || current.Target != receipt.Target {
					continue
				}
			}
		}
		deleted, err := w.removeExternalDocument(receipt)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if deleted {
			removed = append(removed, receipt.Path)
		}
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	return removed, errors.Join(failures...)
}

func (w *Writer) removeExternalDocument(receipt externalReceipt) (bool, error) {
	root, rel, err := w.resolver.openExternalDocumentAt(receipt.Target, receipt.Path)
	if err != nil {
		return false, err
	}
	defer root.Close()
	if cleanPathKey(filepath.Join(root.Name(), rel)) != cleanPathKey(receipt.Path) {
		return false, ErrNotAllowed
	}
	data, err := root.ReadFile(rel)
	if errors.Is(err, os.ErrNotExist) || (err == nil && hashOf(data) != receipt.Hash) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}
