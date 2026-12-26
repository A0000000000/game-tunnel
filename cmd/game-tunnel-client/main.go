package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/client"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/logging"
)

const (
	clientLogFilename = "game-tunnel-client.log"
	heartbeatInterval = time.Second
	heartbeatWindow   = 10
)

var fileLogger *log.Logger
var heartbeatVisible atomic.Bool

// defaultServerAddress is injected at build time by the Makefile:
//
//	-ldflags "-X main.defaultServerAddress=tunnel.example.com:40000"
//
// It is intentionally empty in a source checkout without local build config.
var defaultServerAddress string

func main() {
	logHandle, logPath, logErr := logging.OpenBesideExecutable(clientLogFilename)
	if logErr != nil {
		fmt.Fprintf(os.Stderr, "警告: 无法创建日志文件: %v\n", logErr)
	} else {
		fileLogger = log.New(logHandle, "", log.LstdFlags|log.Lmicroseconds)
		defer logHandle.Close()
		fileLogger.Printf("日志文件: %s", logPath)
	}

	fmt.Printf("game-tunnel 客户端 %s\n", buildinfo.Version)
	fmt.Println("本地 IPv4 端口 -> IPv6 TCP 隧道 -> 游戏服务")
	fmt.Println()
	logf("=== game-tunnel 客户端 %s 启动 ===", buildinfo.Version)

	ipv6Address, ok := client.CheckIPv6()
	if !ok {
		fail("未检测到可用的 IPv6 地址。本客户端必须使用 IPv6，请先启用 IPv6 网络后重试。")
	}
	fmt.Printf("IPv6 可用: %s\n", ipv6Address)
	logf("IPv6 可用: %s", ipv6Address)

	var serverAddr string
	var err error
	if len(os.Args) > 1 {
		serverAddr, err = client.NormalizeServerAddress(os.Args[1])
		if err != nil {
			fail("服务端地址无效: %v", err)
		}
	} else {
		serverAddr, err = promptServerAddress()
		if err != nil {
			fail("读取服务端地址失败: %v", err)
		}
	}
	logf("服务端地址: %s", serverAddr)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fmt.Printf("正在连接 IPv6 服务端 %s ...\n", serverAddr)
	logf("正在连接 IPv6 服务端 %s ...", serverAddr)
	fetchCtx, cancelFetch := context.WithTimeout(ctx, 15*time.Second)
	serverVersion, err := client.HandshakeVersion(fetchCtx, serverAddr)
	if err != nil {
		cancelFetch()
		fail("版本握手失败: %v", err)
	}
	fmt.Printf("服务端版本: %s\n", serverVersion)
	logf("服务端版本: %s", serverVersion)
	clientConfig, remote, err := client.FetchConfig(fetchCtx, serverAddr)
	cancelFetch()
	if err != nil {
		fail("连接服务端或获取配置失败: %v", err)
	}

	fmt.Printf("已连接，远端地址 %s\n", remote.String())
	logf("已连接，远端地址 %s", remote.String())
	printForwardList(clientConfig)
	fmt.Println()

	logger := log.New(os.Stdout, "", 0)
	if logHandle != nil {
		logger = log.New(logging.NewTeeWriter(os.Stdout, logHandle), "", 0)
	}
	var restoreHeartbeatInput func()
	err = client.Run(ctx, serverAddr, clientConfig, logger, func() {
		restoreHeartbeatInput = startHeartbeatDisplay(ctx, serverAddr)
	})
	if restoreHeartbeatInput != nil {
		restoreHeartbeatInput()
	}
	if err != nil {
		fail("客户端运行失败: %v", err)
	}
	logf("=== 客户端 %s 退出 ===", buildinfo.Version)
}

// fail prints a fatal error. When the exe was double-clicked there are no
// command-line arguments, so wait for Enter to keep the window readable.
func fail(format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	if fileLogger != nil {
		fileLogger.Printf("FATAL: %s", message)
	}
	fmt.Fprintln(os.Stderr, message)
	if len(os.Args) == 1 {
		fmt.Fprintln(os.Stderr, "按回车键退出...")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	}
	os.Exit(1)
}

func logf(format string, args ...any) {
	if fileLogger != nil {
		fileLogger.Printf(format, args...)
	}
}

func promptServerAddress() (string, error) {
	reader := bufio.NewReader(os.Stdin)
	for {
		if defaultServerAddress == "" {
			fmt.Print("请输入服务端地址：")
		} else {
			fmt.Printf("请输入服务端地址（直接回车使用 %s）：", defaultServerAddress)
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if defaultServerAddress == "" {
				if errors.Is(err, io.EOF) {
					return "", errors.New("没有读取到地址")
				}
				fmt.Println("没有可用的默认地址，请输入服务端地址。")
				continue
			}
			if errors.Is(err, io.EOF) {
				return "", errors.New("没有读取到地址")
			}
			line = defaultServerAddress
		}
		serverAddr, parseErr := client.NormalizeServerAddress(line)
		if parseErr != nil {
			fmt.Printf("地址无效: %v\n", parseErr)
			if errors.Is(err, io.EOF) {
				return "", parseErr
			}
			continue
		}
		return serverAddr, nil
	}
}

func printForwardList(clientConfig config.ClientConfig) {
	if len(clientConfig.Forwards) == 0 {
		fmt.Println("服务端没有下发任何转发项。")
		logf("服务端没有下发任何转发项")
		return
	}
	fmt.Println("服务端转发列表:")
	logf("服务端转发列表:")
	for i, forward := range clientConfig.Forwards {
		fmt.Printf("  [%d] %s\n", i+1, forward.Name)
		fmt.Printf("      TCP: %s\n", formatPorts(forward.TCPPorts))
		fmt.Printf("      UDP: %s\n", formatPorts(forward.UDPPorts))
		if forward.OverrideType != "" {
			fmt.Printf("      覆盖处理: %s\n", forward.OverrideType)
		}
		if forward.MinClientVersion != "" {
			fmt.Printf("      最低客户端版本: %s\n", forward.MinClientVersion)
		}
		passwordText := forward.Password
		if passwordText == "" {
			passwordText = config.PasswordAbsent
		}
		fmt.Printf("      密码: %s\n", passwordText)
		passwordState := config.PasswordAbsent
		if passwordText != config.PasswordAbsent {
			passwordState = config.PasswordPresent
		}
		logf("  [%d] %s TCP=%s UDP=%s 密码=%s", i+1, forward.Name,
			formatPorts(forward.TCPPorts), formatPorts(forward.UDPPorts), passwordState)
		if forward.OverrideType != "" {
			logf("      覆盖处理: %s", forward.OverrideType)
		}
		if forward.MinClientVersion != "" {
			logf("      最低客户端版本: %s", forward.MinClientVersion)
		}
	}
}

func formatPorts(ports []int) string {
	if len(ports) == 0 {
		return "无"
	}
	values := make([]string, 0, len(ports))
	for _, port := range ports {
		values = append(values, fmt.Sprintf("%d", port))
	}
	return strings.Join(values, ", ")
}

func startHeartbeatDisplay(ctx context.Context, serverAddr string) func() {
	if restore, err := enableSingleKeyInput(); err == nil {
		fmt.Printf("心跳延迟显示: 在窗口中按 p 显示/隐藏最近 %d 次心跳的平均延迟（Ctrl+C 退出）\n", heartbeatWindow)
		go watchSingleKeyInput()
		go heartbeatLoop(ctx, serverAddr)
		return restore
	}

	fmt.Printf("心跳延迟显示: 输入 p 后回车显示/隐藏最近 %d 次心跳的平均延迟\n", heartbeatWindow)
	go watchLineInput()
	go heartbeatLoop(ctx, serverAddr)
	return func() {}
}

func watchSingleKeyInput() {
	var key [1]byte
	for {
		n, err := os.Stdin.Read(key[:])
		if err != nil {
			return
		}
		if n == 1 && (key[0] == 'p' || key[0] == 'P') {
			toggleHeartbeatDisplay()
		}
	}
}

func watchLineInput() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if strings.EqualFold(strings.TrimSpace(scanner.Text()), "p") {
			toggleHeartbeatDisplay()
		}
	}
}

func toggleHeartbeatDisplay() {
	visible := !heartbeatVisible.Load()
	heartbeatVisible.Store(visible)
	if visible {
		fmt.Println("心跳延迟显示已开启")
	} else {
		fmt.Println("心跳延迟显示已隐藏")
	}
}

func heartbeatLoop(ctx context.Context, serverAddr string) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	var heartbeat *client.Heartbeat
	var samples []time.Duration
	var failing bool
	defer func() {
		if heartbeat != nil {
			_ = heartbeat.Close()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if heartbeat == nil {
				openCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				next, err := client.OpenHeartbeat(openCtx, serverAddr)
				cancel()
				if err != nil {
					if heartbeatVisible.Load() && !failing {
						fmt.Printf("心跳连接失败: %v\n", err)
					}
					failing = true
					continue
				}
				heartbeat = next
			}
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			var reportLast, reportAverage time.Duration
			if len(samples) > 0 {
				reportLast = samples[len(samples)-1]
				reportAverage = averageRTT(samples)
			}
			rtt, broadcast, err := heartbeat.RTT(probeCtx, reportLast, reportAverage)
			cancel()
			if err != nil {
				_ = heartbeat.Close()
				heartbeat = nil
				samples = samples[:0]
				if heartbeatVisible.Load() && !failing {
					fmt.Printf("心跳失败: %v\n", err)
				}
				failing = true
				continue
			}
			if broadcast != "" {
				fmt.Printf("\n[服务端广播] %s\n", broadcast)
				logf("服务端广播: %s", broadcast)
			}
			if failing {
				if heartbeatVisible.Load() {
					fmt.Println("心跳连接已恢复")
				}
				failing = false
			}
			samples = append(samples, rtt)
			if len(samples) > heartbeatWindow {
				samples = samples[len(samples)-heartbeatWindow:]
			}
			if heartbeatVisible.Load() {
				fmt.Printf("心跳延迟（最近 %d 次平均）: %.1f ms\n", len(samples), float64(averageRTT(samples))/float64(time.Millisecond))
			}
		}
	}
}

func averageRTT(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	var total time.Duration
	for _, sample := range samples {
		total += sample
	}
	return total / time.Duration(len(samples))
}
