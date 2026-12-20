//go:build darwin

package main

import (
	"crypto/tls"
	"fmt"
	"os"
	"path/filepath"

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

func showDesktopError(message string) { fmt.Fprintln(os.Stderr, message) }

func showDesktopInfo(message string) { fmt.Fprintln(os.Stdout, message) }

func startWatchdog(string) error { return nil }

func watchParent(int, string) {}
