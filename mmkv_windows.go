//go:build windows

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var kernel32 = windows.NewLazySystemDLL("kernel32.dll")
var procGetLogicalDriveStringsW = kernel32.NewProc("GetLogicalDriveStringsW")
var procGetDriveTypeW = kernel32.NewProc("GetDriveTypeW")

// wechatScanBases 汇总微信数据目录候选：用户目录模板、注册表保存路径
// 与固定本地磁盘上的 WeChat Files 目录。
func wechatScanBases() []string {
	var roots []string
	if profile, err := os.UserHomeDir(); err == nil && profile != "" {
		roots = append(roots,
			filepath.Join(profile, "AppData", "Roaming", "Tencent", "WeChat"),
			filepath.Join(profile, "AppData", "Local", "Tencent", "WeChat"),
			filepath.Join(profile, "AppData", "Roaming", "Tencent", "xwechat_files"),
			filepath.Join(profile, "AppData", "Local", "Tencent", "xwechat_files"),
			filepath.Join(profile, "AppData", "Roaming", "Tencent", "xwechat", "radium", "users"),
			filepath.Join(profile, "AppData", "Local", "Tencent", "xwechat", "radium", "users"),
			filepath.Join(profile, "Documents", "WeChat Files"),
			filepath.Join(profile, "Documents", "xwechat_files"),
		)
	}
	for _, env := range []string{os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")} {
		if env == "" {
			continue
		}
		roots = append(roots,
			filepath.Join(env, "Tencent", "WeChat"),
			filepath.Join(env, "Tencent", "xwechat_files"),
			filepath.Join(env, "Tencent", "xwechat", "radium", "users"),
		)
	}
	roots = append(roots, registryFileSavePaths()...)
	for _, drive := range fixedDrives() {
		roots = append(roots, filepath.Join(drive, "WeChat Files"), filepath.Join(drive, "xwechat_files"))
	}
	return existingLocalDirectories(roots)
}

// registryFileSavePaths 读取微信注册表中的文件保存路径。
func registryFileSavePaths() []string {
	var values []string
	for _, key := range []string{`Software\Tencent\WeChat`, `Software\Tencent\Weixin`} {
		for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
			open, err := registry.OpenKey(root, key, registry.QUERY_VALUE)
			if err != nil {
				continue
			}
			value, _, err := open.GetStringValue("FileSavePath")
			_ = open.Close()
			if err == nil && strings.TrimSpace(value) != "" {
				values = append(values, value)
			}
		}
	}
	return values
}

// fixedDrives 返回所有固定本地磁盘盘符（如 C:\）。
func fixedDrives() []string {
	size, _, _ := procGetLogicalDriveStringsW.Call(0, 0)
	if size == 0 {
		return nil
	}
	buffer := make([]uint16, size+2)
	copied, _, _ := procGetLogicalDriveStringsW.Call(uintptr(len(buffer)), uintptr(unsafe.Pointer(&buffer[0])))
	if copied == 0 {
		return nil
	}
	var drives []string
	for index := 0; index < len(buffer); {
		text := windows.UTF16ToString(buffer[index:])
		if text == "" {
			break
		}
		index += len(text) + 1
		root, err := windows.UTF16PtrFromString(text)
		if err != nil {
			continue
		}
		kind, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(root)))
		if kind == 3 { // DRIVE_FIXED
			drives = append(drives, text)
		}
	}
	return drives
}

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
