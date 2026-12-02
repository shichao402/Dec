package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/shichao402/Dec/internal/proto"
)

var externalSkillPart = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)

func externalSkillPath(p string) bool {
	parts := strings.Split(p, "/")
	if len(parts) < 3 || parts[0] != DirSkills || !filepath.IsLocal(filepath.FromSlash(p)) {
		return false
	}
	for _, part := range parts {
		if !externalSkillPart.MatchString(part) || strings.HasSuffix(part, ".") {
			return false
		}
	}
	last := strings.ToLower(parts[len(parts)-1])
	switch last {
	case "license", "license.txt", "copying", "copying.txt":
		return true
	}
	return strings.HasSuffix(last, ".md")
}

func validateExternalSkillRoot(p string) error {
	if !filepath.IsAbs(p) || filepath.Dir(p) == p || strings.HasPrefix(p, `\\`) {
		return fmt.Errorf("%w: 外部项目必须是具体的本机目录，不能是根目录或网络路径", ErrNotAllowed)
	}
	actual, err := filepath.EvalSymlinks(p)
	if err != nil {
		return fmt.Errorf("%w: 无法确认外部项目目录 %q: %v", ErrNotAllowed, p, err)
	}
	rel, err := filepath.Rel(p, actual)
	if err != nil || rel != "." {
		return fmt.Errorf("%w: 请用外部项目的实际目录，不要使用符号链接或目录联接: %q", ErrNotAllowed, p)
	}
	st, err := os.Stat(actual)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("%w: 外部项目不是可访问的目录: %q", ErrNotAllowed, p)
	}
	return nil
}

// openExternalSkill confines reads, writes and deletes to an explicitly
// approved project. Both the host directory and the relative file shape are
// checked even for sync deletion requests expressed as absolute paths.
func (r *Resolver) openExternalSkill(full string) (*os.Root, string, error) {
	for id, project := range r.projects {
		if !r.externalSkills[id] || !isWithin(project, full) {
			continue
		}
		for _, dirs := range hosts {
			if dirs.projectDir == "" {
				continue
			}
			base := filepath.Join(project, dirs.projectDir)
			rel, err := filepath.Rel(base, full)
			if err != nil || !externalSkillPath(filepath.ToSlash(rel)) {
				continue
			}
			if err := validateExternalSkillRoot(project); err != nil {
				return nil, "", err
			}
			root, err := os.OpenRoot(project)
			if err != nil {
				return nil, "", err
			}
			name := filepath.Join(dirs.projectDir, rel)
			// Reject links rather than following them even within the project.
			// os.Root prevents an escaping path if a parent changes afterwards.
			for p := name; p != "."; p = filepath.Dir(p) {
				st, err := root.Lstat(p)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err == nil && (p == name && st.Mode().IsRegular() || p != name && st.IsDir() && st.Mode()&os.ModeSymlink == 0) {
					continue
				}
				_ = root.Close()
				return nil, "", fmt.Errorf("%w: 外部 Skill 路径 %q 不是普通文件或目录: %v", ErrNotAllowed, p, err)
			}
			return root, name, nil
		}
	}
	return nil, "", fmt.Errorf("%w: 落点 %q 不在本机授权的外部 Skill 目录内", ErrNotAllowed, full)
}

func writeExternalSkill(root *os.Root, name, content string) error {
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	staged := filepath.Join(dir, ".dec-tmp-"+hex.EncodeToString(nonce[:]))
	f, err := root.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer root.Remove(staged)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(staged, name)
}

func (r *Resolver) hashLanding(p string, format proto.Format, key string) (string, error) {
	p = filepath.FromSlash(p)
	if isWithin(r.home, p) {
		return HashFile(p, format, key)
	}
	if format != proto.FormatWhole {
		return "", ErrNotAllowed
	}
	root, rel, err := r.openExternalSkill(p)
	if err != nil {
		return "", err
	}
	defer root.Close()
	data, err := root.ReadFile(rel)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return hashOf(data), nil
}
