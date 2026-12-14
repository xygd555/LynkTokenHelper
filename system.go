package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type proxySettings struct {
	Flags               uint32
	Server, Bypass, PAC string
}
type proxyBackup struct{ Before, Installed proxySettings }

func (s proxySettings) upstream() (*url.URL, error) {
	if s.Flags&4 != 0 && s.PAC != "" {
		return nil, fmt.Errorf("测试版暂不支持 PAC 自动代理，请临时切换为手动代理后重试")
	}
	if s.Flags&2 == 0 || s.Server == "" {
		return nil, nil
	}
	address := s.Server
	if strings.Contains(address, "=") {
		address = ""
		var httpAddress, httpsAddress string
		for _, pair := range strings.Split(s.Server, ";") {
			key, value, ok := strings.Cut(pair, "=")
			if ok && key == "http" {
				httpAddress = value
			}
			if ok && key == "https" {
				httpsAddress = value
			}
			if ok && (key == "https" || (address == "" && key == "http")) {
				address = value
			}
		}
		if httpAddress != "" && httpsAddress != "" && httpAddress != httpsAddress {
			return nil, fmt.Errorf("测试版暂不支持 HTTP 与 HTTPS 使用不同上游代理，请临时使用统一代理")
		}
		if address == "" {
			return nil, fmt.Errorf("测试版需要 HTTP 上游代理，暂不支持仅 SOCKS 代理")
		}
	}
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.Scheme != "http" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("无法识别现有手动代理，请检查 Windows 代理设置")
	}
	return u, nil
}

func newProxyBackup(before proxySettings, address string) proxyBackup {
	bypass := strings.TrimRight(before.Bypass, ";")
	if bypass != "" {
		bypass += ";"
	}
	installed := proxySettings{Flags: 3, Server: "http=" + address + ";https=" + address, Bypass: bypass + "<local>;localhost;127.0.0.1"}
	return proxyBackup{Before: before, Installed: installed}
}

func activateProxy(dir string, backup proxyBackup) error {
	raw, err := json.Marshal(backup)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "proxy-backup.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("代理恢复记录尚未处理，请先点击恢复代理")
	}
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(file.Name())
		return fmt.Errorf("保存原代理配置失败，未启用抓包")
	}
	if err := writeProxy(backup.Installed); err != nil {
		if restoreErr := restoreProxy(dir); restoreErr != nil {
			return fmt.Errorf("设置 Windows 代理失败，请点击恢复代理后重试：%w", restoreErr)
		}
		return fmt.Errorf("设置 Windows 代理失败，未启用抓包")
	}
	return nil
}

func restoreProxy(dir string) error {
	return restoreProxyUsing(dir, nil, readProxy, writeProxy)
}

func restoreProxyManually(dir string, last *proxyBackup) error {
	if last == nil {
		if _, err := os.Stat(filepath.Join(dir, "proxy-backup.json")); os.IsNotExist(err) {
			return fmt.Errorf("没有可用的代理恢复记录，未更改系统设置。若无法上网，请在 Windows 设置中检查手动代理")
		}
	}
	return restoreProxyUsing(dir, last, readProxy, writeProxy)
}

// Windows may rewrite the bypass list, flags and per-protocol server syntax.
// Only the exact listener endpoint in this session's backup identifies our proxy.
func (b proxyBackup) ownsProxy(current proxySettings) (bool, error) {
	if current.Flags&2 == 0 {
		return false, nil
	}
	address, _, _ := strings.Cut(strings.TrimPrefix(b.Installed.Server, "http="), ";")
	if !strings.HasPrefix(address, "127.0.0.1:") || b.Installed.Server != "http="+address+";https="+address {
		return false, fmt.Errorf("代理恢复记录中的地址无效，请检查 Windows 代理设置")
	}
	var matched, other bool
	for _, entry := range strings.Split(current.Server, ";") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, value, ok := strings.Cut(entry, "="); ok {
			entry = strings.TrimSpace(value)
		}
		if strings.TrimPrefix(strings.ToLower(entry), "http://") == address {
			matched = true
		} else if entry != "" {
			other = true
		}
	}
	if matched && other {
		return false, fmt.Errorf("部分协议仍使用抓包代理，其他代理已更改。请检查 Windows 代理设置后重试")
	}
	return matched, nil
}

func restoreProxyUsing(dir string, fallback *proxyBackup, read func() (proxySettings, error), write func(proxySettings) error) error {
	path := filepath.Join(dir, "proxy-backup.json")
	raw, err := os.ReadFile(path)
	var backup proxyBackup
	switch {
	case os.IsNotExist(err):
		if fallback == nil {
			return nil
		}
		backup = *fallback
	case err != nil:
		return fmt.Errorf("读取代理恢复记录失败")
	case json.Unmarshal(raw, &backup) != nil:
		return fmt.Errorf("代理恢复记录损坏，请手动检查 Windows 代理设置")
	}
	current, err := read()
	if err != nil {
		return err
	}
	owned, err := backup.ownsProxy(current)
	if err != nil {
		return err
	}
	if owned {
		if err := write(backup.Before); err != nil {
			return err
		}
		current, err = read()
		if err != nil {
			return err
		}
		stillActive, err := backup.ownsProxy(current)
		if err != nil {
			return err
		}
		if stillActive {
			return fmt.Errorf("Windows 仍在使用抓包代理，请再次点击“恢复代理”")
		}
	}
	if raw != nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("代理已恢复，但清理恢复记录失败")
		}
	}
	return nil
}
