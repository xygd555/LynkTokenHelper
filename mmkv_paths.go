package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// existingLocalDirectories 过滤出存在、是目录且不是符号链接的绝对路径。
func existingLocalDirectories(roots []string) []string {
	var result []string
	seen := map[string]bool{}
	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" || strings.ContainsRune(trimmed, 0) {
			continue
		}
		clean := filepath.Clean(trimmed)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		if !filepath.IsAbs(clean) {
			continue
		}
		info, err := os.Lstat(clean)
		if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		result = append(result, clean)
	}
	return result
}
