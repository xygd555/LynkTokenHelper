package main

import (
	"os"
	"path/filepath"
	"strings"
)

// existingLocalDirectories 过滤出存在且是目录的绝对路径；符号链接会先解析到真实目录。
func existingLocalDirectories(roots []string) []string {
	var result []string
	seen := map[string]bool{}
	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" || strings.ContainsRune(trimmed, 0) {
			continue
		}
		clean := filepath.Clean(trimmed)
		if !filepath.IsAbs(clean) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(clean)
		if err != nil {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			continue
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		result = append(result, resolved)
	}
	return result
}
