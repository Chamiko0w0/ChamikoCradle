package packager

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FileExists 判断路径是否为存在的普通文件。
func FileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// DirExists 判断路径是否为存在的目录。
func DirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// CopyFile 拷贝单个文件（覆盖目标）。
func CopyFile(src, dst string) error {
	return copyFile(src, dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// CopyTree 递归拷贝整个目录。
func CopyTree(src, dst string) error {
	return copyTree(src, dst)
}

func copyTree(src, dst string) error {
	_, err := CopyTreeFiltered(src, dst, nil, nil)
	return err
}

// CopyTreeFiltered 递归拷贝目录，排除指定名（exact）与指定前缀（prefix）的子目录/文件。
// 返回拷贝的文件+目录总数。
func CopyTreeFiltered(src, dst string, exact map[string]bool, prefix []string) (int, error) {
	count := 0
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := filepath.Base(path)
		if exact[name] || hasPrefix(name, prefix) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// 跳过符号链接，避免循环引用。
			return nil
		}
		if err := copyFile(path, target); err != nil {
			return err
		}
		count++
		return nil
	})
	return count, err
}

func hasPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// delGlob 删除目录下匹配模式的普通文件。
func delGlob(baseDir, subDir, pattern string) {
	dir := filepath.Join(baseDir, subDir)
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		return
	}
	for _, m := range matches {
		if FileExists(m) {
			_ = os.Remove(m)
		}
	}
}
