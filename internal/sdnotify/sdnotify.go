// Package sdnotify 实现 systemd 的 sd_notify 协议（Type=notify 用）。
//
// 没有它，Type=notify 的服务永远等不到 READY=1，systemd start 会挂到 TimeoutStartSec；
// 有了它，"就绪"才有准确定义：master 是把清单灌完、gRPC 已经在 listen 的那一刻，
// worker 是第一次成功 Pull（连上并确认 token）的那一刻——而不是进程刚 exec 完。
package sdnotify

import (
	"net"
	"os"
)

// socketEnv 是 systemd 注入的 socket 路径。为空 = 不是被 systemd 拉起，
// 此时所有调用静默跳过：命令行直跑与测试都不该为此报错。
const socketEnv = "NOTIFY_SOCKET"

// Ready 告诉 systemd「服务已就绪」。
//
// 不发 STOPPING=1：systemd 收到 SIGTERM 后本来就知道服务在停，这个状态只为把
// deactivating 显示得更早一点，回报不值一个 API 面。
func Ready() error { return notify("READY=1") }

func notify(state string) error {
	addr := os.Getenv(socketEnv)
	if addr == "" {
		return nil
	}
	// 抽象命名空间以 @ 开头：net 包直接认这个写法，不用手工换成 \x00 前缀。
	conn, err := net.Dial("unixgram", addr)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.Write([]byte(state))
	return err
}
