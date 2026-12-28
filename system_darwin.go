//go:build darwin

package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func unsupported() error {
	return fmt.Errorf("当前平台暂不支持该功能")
}

func readProxy() (proxySettings, error) { return proxySettings{}, unsupported() }

func writeProxy(proxySettings) error { return unsupported() }

func protect(data []byte) ([]byte, error) { return append([]byte(nil), data...), nil }

func unprotect(data []byte) ([]byte, error) { return append([]byte(nil), data...), nil }

func certificateTrusted(*tls.Certificate) bool { return false }

func installCertificate(string) error { return unsupported() }

func removeCertificate(*tls.Certificate) error { return unsupported() }

func lockDirectory(dir string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(dir, "helper.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(file.Fd()), unix.LOCK_UN)
		_ = file.Close()
	}, nil
}

// 双击 .app 启动时没有终端，错误改用系统弹窗提示。
func showDesktopAlert(message string) {
	script := "display alert " + appleScriptText("领克凭据助手") + " message " + appleScriptText(message) + ` buttons {"好"} default button "好"`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := exec.CommandContext(ctx, "osascript", "-e", script).Run(); err != nil {
		fmt.Fprintln(os.Stderr, message)
	}
}

func appleScriptText(value string) string {
	var builder strings.Builder
	builder.WriteByte('"')
	for _, symbol := range value {
		switch symbol {
		case '\\', '"':
			builder.WriteByte('\\')
			builder.WriteRune(symbol)
		case '\n', '\r', '\t':
			builder.WriteByte(' ')
		default:
			if symbol >= 0x20 {
				builder.WriteRune(symbol)
			}
		}
	}
	builder.WriteByte('"')
	return builder.String()
}

func showDesktopError(message string) { showDesktopAlert(message) }

func showDesktopInfo(message string) { showDesktopAlert(message) }

func startWatchdog(string) error { return nil }

func watchParent(int, string) {}
