package sdnotify

import (
	"net"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// 没被 systemd 拉起时必须静默成功：命令行直跑不该因为缺 NOTIFY_SOCKET 报错。
func TestNoSocketIsNoop(t *testing.T) {
	t.Setenv(socketEnv, "")
	if err := Ready(); err != nil {
		t.Fatalf("无 NOTIFY_SOCKET 应静默跳过，得到 %v", err)
	}
}

// 真发一条 datagram 出去，证明协议实现是对的（而不是只写了个函数签名）。
func TestReadySendsDatagram(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 无 unixgram socket")
	}
	sock := filepath.Join(t.TempDir(), "notify.sock")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatalf("建测试 socket: %v", err)
	}
	defer func() { _ = ln.Close() }()
	t.Setenv(socketEnv, sock)

	if err := Ready(); err != nil {
		t.Fatalf("Ready: %v", err)
	}

	_ = ln.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, _, err := ln.ReadFromUnix(buf)
	if err != nil {
		t.Fatalf("收不到 datagram: %v", err)
	}
	if got := string(buf[:n]); got != "READY=1" {
		t.Fatalf("载荷应为 READY=1，得到 %q", got)
	}
}

// 抽象命名空间（@ 开头）也必须是合法目标：systemd 默认就用它。
func TestAbstractSocketName(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("抽象命名空间仅 Linux")
	}
	name := "@dsh-sdnotify-test"
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: name, Net: "unixgram"})
	if err != nil {
		t.Fatalf("建抽象 socket: %v", err)
	}
	defer func() { _ = ln.Close() }()
	t.Setenv(socketEnv, name)
	if err := Ready(); err != nil {
		t.Fatalf("Ready: %v", err)
	}
	_ = ln.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 64)
	n, _, err := ln.ReadFromUnix(buf)
	if err != nil {
		t.Fatalf("收不到 datagram: %v", err)
	}
	if got := string(buf[:n]); got != "READY=1" {
		t.Fatalf("载荷应为 READY=1，得到 %q", got)
	}
}
