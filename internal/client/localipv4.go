package client

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
)

// LocalIPv4Env optionally overrides the local IPv4 address used for
// NetherNet UDP forwarding. The default is the source address of the IPv4
// default route, with an interface scan as fallback.
const LocalIPv4Env = "GAME_TUNNEL_LOCAL_IPV4"

// DiscoverLocalIPv4 returns the local IPv4 address that the client reports to
// the server for NetherNet SDP rewriting. The Minecraft process and the
// game-tunnel client run on the same machine, so any assigned non-loopback
// IPv4 address is reachable; the default-route address is the least
// surprising choice.
func DiscoverLocalIPv4() (net.IP, error) {
	if raw, ok := os.LookupEnv(LocalIPv4Env); ok && strings.TrimSpace(raw) != "" {
		ip := net.ParseIP(strings.TrimSpace(raw)).To4()
		if ip == nil || !isUsableLocalIPv4(ip) {
			return nil, fmt.Errorf("%s=%q 不是可用的非回环 IPv4 地址", LocalIPv4Env, raw)
		}
		return ip, nil
	}

	// A UDP "dial" does not send a packet; it only asks the kernel which
	// local address it would use for the IPv4 default route.
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		ip := ipv4FromNetAddr(conn.LocalAddr())
		_ = conn.Close()
		if isUsableLocalIPv4(ip) {
			return ip, nil
		}
	}

	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("枚举网络接口失败: %w", err)
	}
	var fallback net.IP
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip := ipv4FromNetAddr(addr)
			if !isUsableLocalIPv4(ip) {
				continue
			}
			if ip.IsPrivate() {
				return ip, nil
			}
			if fallback == nil {
				fallback = ip
			}
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, errors.New("未找到可用的非回环 IPv4 地址，NetherNet 端口无法监听")
}

func ipv4FromNetAddr(addr net.Addr) net.IP {
	switch value := addr.(type) {
	case *net.IPAddr:
		return value.IP.To4()
	case *net.IPNet:
		return value.IP.To4()
	case *net.TCPAddr:
		return value.IP.To4()
	case *net.UDPAddr:
		return value.IP.To4()
	default:
		return nil
	}
}

func isUsableLocalIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return !ip4.IsLoopback() && !ip4.IsUnspecified() && !ip4.IsMulticast() && !ip4.IsLinkLocalUnicast()
}
