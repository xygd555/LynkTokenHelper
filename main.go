package main

import (
	"encoding/json"
	"flag"
	"net"
	"os"
	"path/filepath"
	"runtime"
)

// defaultServer is supplied by the build script.
var defaultServer string

func main() {
	dir := flag.String("data-dir", "", "本机状态目录，默认当前用户的本地应用数据目录")
	watch := flag.Int("watch-parent", 0, "等待主进程退出后恢复代理")
	restore := flag.Bool("restore-proxy", false, "恢复本工具修改的代理后退出")
	stdio := flag.Bool("stdio", false, "通过进程管道连接桌面窗口")
	web := flag.Bool("web", false, "启动本地网页界面（macOS 版默认启用）")
	listen := flag.String("listen", "127.0.0.1:0", "网页界面监听地址")
	wechatBase := flag.String("wechat-base", "", "自定义微信数据目录，便于测试或特殊安装位置")
	flag.Parse()
	if *wechatBase != "" {
		base := filepath.Clean(*wechatBase)
		previous := discoverWeChatBases
		discoverWeChatBases = func() []string { return []string{base} }
		defer func() { discoverWeChatBases = previous }()
	}
	if runtime.GOOS != "windows" && !*stdio {
		*web = true
	}
	report := func(message string) {
		if *stdio {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"type": "fatal", "error": message})
		} else {
			showDesktopError(message)
		}
	}
	if *dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			report("无法获取当前用户的本地应用数据目录：" + err.Error())
			return
		}
		*dir = filepath.Join(cache, "LynkTokenHelper")
	}
	if err := os.MkdirAll(*dir, 0700); err != nil {
		if *watch == 0 {
			report("无法创建本机状态目录：" + err.Error())
		}
		return
	}
	if *watch != 0 {
		watchParent(*watch, *dir)
		return
	}
	unlock, err := lockDirectory(*dir)
	if err != nil {
		if *web && openExistingWeb(*dir) {
			return
		}
		report("工具已运行，或状态目录无法锁定。请先退出旧版工具后重试。")
		return
	}
	defer unlock()
	if !*web {
		if *restore {
			err = restoreProxyManually(*dir, nil)
		} else {
			err = restoreProxy(*dir)
		}
		if err != nil {
			report("恢复代理失败：" + err.Error())
			return
		}
		if *restore {
			if *stdio {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"type": "closed"})
			} else {
				showDesktopInfo("原代理配置已恢复。")
			}
			return
		}
	}
	if !*stdio && !*web {
		showDesktopInfo("请打开 LynkSignTokenHelper-windows-x64.exe 使用桌面界面。")
		return
	}
	ca, certPath, err := loadCA(*dir)
	if err != nil {
		report("准备抓包证书失败：" + err.Error())
		return
	}
	app := newApp(*dir, certPath, ca)
	if *web {
		listener, listenErr := net.Listen("tcp", *listen)
		if listenErr != nil {
			report("无法启动本地网页界面：" + listenErr.Error())
			return
		}
		if err := runWeb(app, listener); err != nil {
			report(err.Error())
		}
		return
	}
	if err := runCore(app, os.Stdin, os.Stdout); err != nil {
		report(err.Error())
	}
}
