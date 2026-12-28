//go:build darwin

package main

import (
	"os"
	"path/filepath"
)

// wechatScanBases 汇总 macOS 上微信 4.x 的常见数据目录候选。
// 微信 4.x 的数据目录在不同安装方式下可能位于沙盒容器、应用支持目录或用户文档目录；
// 这里只加入已存在的本机目录，交由统一的 applet/local 扫描器继续定位小程序缓存。
func wechatScanBases() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	containerData := filepath.Join(home, "Library", "Containers", "com.tencent.xinWeChat", "Data")
	roots := []string{
		filepath.Join(containerData, "Documents", "app_data", "radium", "users"),
		filepath.Join(containerData, "Documents", "app_data"),
		filepath.Join(containerData, "Documents", "xwechat_files"),
		filepath.Join(containerData, "Documents", "WeChat Files"),
		filepath.Join(containerData, "Library", "Application Support", "com.tencent.xinWeChat"),
		filepath.Join(containerData, "Library", "Application Support", "WeChat"),
		filepath.Join(containerData, ".wxapplet"),
		filepath.Join(home, "Library", "Application Support", "com.tencent.xinWeChat"),
		filepath.Join(home, "Library", "Application Support", "WeChat"),
		filepath.Join(home, "Documents", "xwechat_files"),
		filepath.Join(home, "Documents", "WeChat Files"),
	}
	return existingLocalDirectories(roots)
}
