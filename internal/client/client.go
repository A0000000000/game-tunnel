// Package client implements the local IPv4 listeners and the IPv6 tunnel
// client.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

const (
	dialTimeout      = 10 * time.Second
	handshakeTimeout = 10 * time.Second
	udpIdleTimeout   = 5 * time.Minute
	udpSocketBuffer  = 4 << 20
	tcpRelayBuffer   = 32 * 1024
)

// CheckIPv6 reports whether this machine has a usable non-loopback IPv6
// address. It returns the first such address for display.
func CheckIPv6() (string, bool) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", false
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch value := addr.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip == nil || ip.To4() != nil {
				continue
			}
			if ip.IsGlobalUnicast() {
				return ip.String(), true
			}
		}
	}
	return "", false
}

// NormalizeServerAddress validates a host:port string. For an IPv6 literal
// the host must be written in brackets, for example [2408:...]:40000.
func NormalizeServerAddress(input string) (string, error) {
	input = strings.TrimSpace(input)
	host, portText, err := net.SplitHostPort(input)
	if err != nil {
		return "", fmt.Errorf("地址格式应为 host:port（IPv6 字面量写成 [地址]:端口）: %w", err)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", errors.New("服务端主机不能为空")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("服务端端口必须在 1..65535 之间，收到 %q", portText)
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

// FetchConfig connects to the server over IPv6 and downloads the forward
// list.
func FetchConfig(ctx context.Context, serverAddr string) (config.ClientConfig, net.Addr, error) {
	conn, err := dialIPv6(ctx, serverAddr)
	if err != nil {
		return config.ClientConfig{}, nil, err
	}
	defer conn.Close()
	remote := conn.RemoteAddr()

	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := protocol.WriteConfigRequest(conn, buildinfo.Version); err != nil {
		return config.ClientConfig{}, nil, fmt.Errorf("发送配置请求失败: %w", err)
	}
	status, payload, err := protocol.ReadResponse(conn)
	if err != nil {
		return config.ClientConfig{}, nil, fmt.Errorf("读取转发列表失败: %w", err)
	}
	if status != protocol.StatusOK {
		return config.ClientConfig{}, nil, fmt.Errorf("服务端拒绝配置请求: %s", strings.TrimSpace(string(payload)))
	}

	var clientConfig config.ClientConfig
	if err := json.Unmarshal(payload, &clientConfig); err != nil {
		return config.ClientConfig{}, nil, fmt.Errorf("解析转发列表失败: %w", err)
	}
	if err := clientConfig.Validate(); err != nil {
		return config.ClientConfig{}, nil, fmt.Errorf("服务端返回的转发列表无效: %w", err)
	}
	return clientConfig, remote, nil
}

// HandshakeVersion exchanges the overall client and server versions. The
// server records the client's version from this hello request.
func HandshakeVersion(ctx context.Context, serverAddr string) (string, error) {
	conn, err := dialIPv6(ctx, serverAddr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := protocol.WriteHelloRequest(conn, buildinfo.Version); err != nil {
		return "", fmt.Errorf("发送版本握手失败: %w", err)
	}
	status, payload, err := protocol.ReadResponse(conn)
	if err != nil {
		return "", fmt.Errorf("读取版本握手响应失败: %w", err)
	}
	if status != protocol.StatusOK {
		message := strings.TrimSpace(string(payload))
		if message == "" {
			message = "unknown server error"
		}
		return "", fmt.Errorf("服务端拒绝版本握手: %s", message)
	}
	serverVersion := strings.TrimSpace(string(payload))
	if serverVersion == "" {
		return "", errors.New("服务端版本响应为空")
	}
	return serverVersion, nil
}

// Heartbeat is a persistent IPv6 TCP control connection used to measure RTT
// to the tunnel server without opening a new TCP connection for every sample.
type Heartbeat struct {
	conn net.Conn
}

// OpenHeartbeat opens a persistent heartbeat connection to serverAddr.
func OpenHeartbeat(ctx context.Context, serverAddr string) (*Heartbeat, error) {
	conn, err := dialIPv6(ctx, serverAddr)
	if err != nil {
		return nil, err
	}
	return &Heartbeat{conn: conn}, nil
}

// RTT sends one heartbeat on the persistent connection and measures the
// application-level round-trip time. The report carries the previous measured
// RTT values to the server; the TCP connection setup is not included.
func (h *Heartbeat) RTT(ctx context.Context, lastRTT, averageRTT time.Duration) (time.Duration, string, error) {
	if h == nil || h.conn == nil {
		return 0, "", errors.New("heartbeat connection is closed")
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = h.conn.SetDeadline(deadline)
	} else {
		_ = h.conn.SetDeadline(time.Now().Add(handshakeTimeout))
	}

	start := time.Now()
	if err := protocol.WriteHeartbeatRequest(h.conn, protocol.HeartbeatReport{
		LastRTT:    lastRTT,
		AverageRTT: averageRTT,
	}); err != nil {
		return 0, "", fmt.Errorf("发送心跳失败: %w", err)
	}
	status, payload, err := protocol.ReadResponse(h.conn)
	elapsed := time.Since(start)
	if err != nil {
		return 0, "", fmt.Errorf("读取心跳响应失败: %w", err)
	}
	if status != protocol.StatusOK {
		message := strings.TrimSpace(string(payload))
		if message == "" {
			message = "unknown server error"
		}
		return 0, "", fmt.Errorf("服务端拒绝心跳: %s", message)
	}
	return elapsed, string(payload), nil
}

// Close closes the persistent heartbeat connection.
func (h *Heartbeat) Close() error {
	if h == nil || h.conn == nil {
		return nil
	}
	return h.conn.Close()
}

// Run binds the configured IPv4 loopback ports and serves until ctx is
// cancelled. onReady, when non-nil, is called once all listeners are ready.
func Run(ctx context.Context, serverAddr string, clientConfig config.ClientConfig, logger *log.Logger, onReady func()) error {
	if logger == nil {
		logger = log.Default()
	}
	if err := clientConfig.Validate(); err != nil {
		return fmt.Errorf("转发列表无效: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	var netherNetIPv4 net.IP
	netherNetPorts := make(map[uint16]struct{})
	for _, forward := range clientConfig.Forwards {
		if !forward.IsMinecraftOverride() {
			continue
		}
		for _, port := range forward.TCPPorts {
			netherNetPorts[uint16(port)] = struct{}{}
		}
	}
	if len(netherNetPorts) > 0 {
		var err error
		netherNetIPv4, err = DiscoverLocalIPv4()
		if err != nil {
			logger.Printf("NetherNet 转发不可用: %v", err)
		} else {
			logger.Printf("NetherNet 本地 UDP 地址: %s", netherNetIPv4)
		}
	}
	mgr := &manager{
		ctx:                runCtx,
		cancel:             cancel,
		serverAddr:         serverAddr,
		logger:             logger,
		tracker:            newConnTracker(),
		idleTimeout:        udpIdleTimeout,
		netherNetPorts:     netherNetPorts,
		netherNetLocalIPv4: netherNetIPv4,
	}
	defer cancel()

	started := 0
	for _, forward := range clientConfig.Forwards {
		if forward.IsMinecraftOverride() && netherNetIPv4 == nil {
			logger.Printf("跳过 NetherNet 服务 %q: 没有可用的本地 IPv4 地址", forward.Name)
			continue
		}
		for _, port := range forward.TCPPorts {
			port16 := uint16(port)
			if err := mgr.startTCP(port16, forward.Name); err != nil {
				logger.Printf("监听 TCP 127.0.0.1:%d（%s）失败: %v", port, forward.Name, err)
				continue
			}
			started++
			logger.Printf("[TCP] 监听 127.0.0.1:%d（%s）", port, forward.Name)
		}
		for _, port := range forward.UDPPorts {
			port16 := uint16(port)
			bindIP := net.IPv4(127, 0, 0, 1)
			if forward.IsMinecraftOverride() {
				bindIP = netherNetIPv4
			}
			if err := mgr.startUDP(port16, forward.Name, bindIP); err != nil {
				logger.Printf("监听 UDP %s:%d（%s）失败: %v", bindIP, port, forward.Name, err)
				continue
			}
			started++
			logger.Printf("[UDP] 监听 %s:%d（%s）", bindIP, port, forward.Name)
		}
	}
	if started == 0 {
		return errors.New("没有任何端口监听成功")
	}

	logger.Printf("本地监听已就绪，共 %d 个端口；游戏请连接 127.0.0.1 上的对应端口", started)
	logger.Printf("保持本窗口运行，按 Ctrl+C 退出")
	if onReady != nil {
		onReady()
	}

	<-runCtx.Done()
	logger.Printf("正在关闭监听并断开隧道连接...")
	mgr.close()
	return nil
}

type manager struct {
	ctx         context.Context
	cancel      context.CancelFunc
	serverAddr  string
	logger      *log.Logger
	idleTimeout time.Duration
	tracker     *connTracker
	// netherNetPorts contains TCP ports that use the NetherNet signaling
	// rewrite path. netherNetLocalIPv4 is the address bound for their UDP
	// listeners and reported to the server for SDP rewriting.
	netherNetPorts     map[uint16]struct{}
	netherNetLocalIPv4 net.IP

	tcpListeners []*tcpListener
	udpListeners []*udpListener
	wg           sync.WaitGroup
}

type tcpListener struct {
	conn net.Listener
	port uint16
	name string
}

func (m *manager) startTCP(port uint16, name string) error {
	conn, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	listener := &tcpListener{conn: conn, port: port, name: name}
	m.tcpListeners = append(m.tcpListeners, listener)
	m.wg.Add(1)
	go m.serveTCP(listener)
	return nil
}

func (m *manager) serveTCP(listener *tcpListener) {
	defer m.wg.Done()
	for {
		local, err := listener.conn.Accept()
		if err != nil {
			if m.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			m.logger.Printf("TCP 127.0.0.1:%d accept 失败: %v", listener.port, err)
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.handleTCP(local, listener.port, listener.name)
		}()
	}
}

func (m *manager) handleTCP(local net.Conn, port uint16, name string) {
	defer local.Close()
	if tcpLocal, ok := local.(*net.TCPConn); ok {
		_ = tcpLocal.SetNoDelay(true)
	}

	_, netherNet := m.netherNetPorts[port]
	var tunnel net.Conn
	var err error
	if netherNet {
		tunnel, err = openNetherNetForward(m.ctx, m.serverAddr, port, m.netherNetLocalIPv4)
	} else {
		tunnel, err = openForward(m.ctx, m.serverAddr, protocol.KindTCP, port)
	}
	if err != nil {
		m.logger.Printf("TCP 127.0.0.1:%d（%s）转发失败: %v", port, name, err)
		return
	}
	if !m.tracker.add(tunnel) {
		_ = tunnel.Close()
		return
	}
	defer m.tracker.remove(tunnel)
	defer tunnel.Close()
	if netherNet {
		m.logger.Printf("NetherNet TCP 信令 %s -> 127.0.0.1:%d（%s）已建立", local.RemoteAddr(), port, name)
	} else {
		m.logger.Printf("TCP 连接 %s -> 127.0.0.1:%d（%s）已建立", local.RemoteAddr(), port, name)
	}
	relayTCP(local, tunnel)
}

func (m *manager) startUDP(port uint16, name string, bindIP net.IP) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{
		IP:   bindIP,
		Port: int(port),
	})
	if err != nil {
		return err
	}
	_ = conn.SetReadBuffer(udpSocketBuffer)
	listener := &udpListener{
		manager:     m,
		conn:        conn,
		port:        port,
		name:        name,
		bindAddress: bindIP.String(),
		sessions:    make(map[string]*udpSession),
	}
	m.udpListeners = append(m.udpListeners, listener)
	m.wg.Add(1)
	go listener.serve()
	return nil
}

func (m *manager) close() {
	m.cancel()
	for _, listener := range m.tcpListeners {
		_ = listener.conn.Close()
	}
	for _, listener := range m.udpListeners {
		listener.close()
	}
	m.tracker.close()
	m.wg.Wait()
}

type udpListener struct {
	manager     *manager
	conn        *net.UDPConn
	port        uint16
	name        string
	bindAddress string

	mu       sync.Mutex
	sessions map[string]*udpSession
	closed   bool
}

func (l *udpListener) serve() {
	defer l.manager.wg.Done()
	defer l.closeSessions()

	buf := make([]byte, protocol.MaxDatagramSize)
	var lastCreateLog time.Time
	for {
		n, peer, err := l.conn.ReadFromUDP(buf)
		if err != nil {
			if l.manager.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			l.manager.logger.Printf("UDP %s:%d 读取失败: %v", l.bindAddress, l.port, err)
			return
		}

		session, err := l.session(l.manager.ctx, peer)
		if err != nil {
			if time.Since(lastCreateLog) >= time.Second {
				l.manager.logger.Printf("UDP %s:%d（%s）创建隧道失败: %v", l.bindAddress, l.port, l.name, err)
				lastCreateLog = time.Now()
			}
			continue
		}
		session.touch()
		if err := protocol.WriteFrame(session.conn, buf[:n]); err != nil {
			l.manager.logger.Printf("UDP %s:%d 发送失败: %v", l.bindAddress, l.port, err)
			session.close()
		}
	}
}

func (l *udpListener) session(ctx context.Context, peer *net.UDPAddr) (*udpSession, error) {
	key := peer.String()

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, errors.New("UDP 监听已关闭")
	}
	if existing := l.sessions[key]; existing != nil {
		l.mu.Unlock()
		return existing, nil
	}
	l.mu.Unlock()

	peerCopy := cloneUDPAddr(peer)
	conn, err := openForward(ctx, l.manager.serverAddr, protocol.KindUDP, l.port)
	if err != nil {
		return nil, err
	}
	if !l.manager.tracker.add(conn) {
		_ = conn.Close()
		return nil, errors.New("客户端正在关闭")
	}

	session := &udpSession{
		manager:     l.manager,
		owner:       l,
		key:         key,
		conn:        conn,
		peer:        peerCopy,
		activity:    make(chan struct{}, 1),
		done:        make(chan struct{}),
		idleTimeout: l.manager.idleTimeout,
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		l.manager.tracker.remove(conn)
		_ = conn.Close()
		return nil, errors.New("UDP 监听已关闭")
	}
	if existing := l.sessions[key]; existing != nil {
		l.mu.Unlock()
		l.manager.tracker.remove(conn)
		_ = conn.Close()
		return existing, nil
	}
	l.sessions[key] = session
	l.mu.Unlock()

	l.manager.logger.Printf("UDP 会话 %s -> %s:%d（%s）已建立", key, l.bindAddress, l.port, l.name)
	go session.replyLoop()
	go session.idleLoop()
	return session, nil
}

func (l *udpListener) remove(key string, session *udpSession) {
	l.mu.Lock()
	if l.sessions[key] == session {
		delete(l.sessions, key)
	}
	l.mu.Unlock()
}

func (l *udpListener) closeSessions() {
	l.mu.Lock()
	sessions := make([]*udpSession, 0, len(l.sessions))
	for _, session := range l.sessions {
		sessions = append(sessions, session)
	}
	l.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
}

func (l *udpListener) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.mu.Unlock()
	_ = l.conn.Close()
	l.closeSessions()
}

type udpSession struct {
	manager     *manager
	owner       *udpListener
	key         string
	conn        net.Conn
	peer        *net.UDPAddr
	activity    chan struct{}
	done        chan struct{}
	idleTimeout time.Duration
	closeOnce   sync.Once
}

func (s *udpSession) touch() {
	select {
	case s.activity <- struct{}{}:
	default:
	}
}

func (s *udpSession) close() {
	s.closeOnce.Do(func() {
		_ = s.conn.Close()
		s.manager.tracker.remove(s.conn)
		close(s.done)
		s.owner.remove(s.key, s)
	})
}

func (s *udpSession) replyLoop() {
	defer s.close()
	for {
		payload, err := protocol.ReadFrame(s.conn)
		if err != nil {
			return
		}
		s.touch()
		if _, err := s.owner.conn.WriteToUDP(payload, s.peer); err != nil {
			s.owner.manager.logger.Printf("UDP %s:%d 回写失败: %v", s.owner.bindAddress, s.owner.port, err)
			return
		}
	}
}

func (s *udpSession) idleLoop() {
	timer := time.NewTimer(s.idleTimeout)
	defer timer.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-s.activity:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(s.idleTimeout)
		case <-timer.C:
			s.close()
			return
		}
	}
}

func cloneUDPAddr(addr *net.UDPAddr) *net.UDPAddr {
	copyAddr := &net.UDPAddr{Port: addr.Port, Zone: addr.Zone}
	if addr.IP != nil {
		copyAddr.IP = append(net.IP(nil), addr.IP...)
	}
	return copyAddr
}

func dialIPv6(ctx context.Context, serverAddr string) (net.Conn, error) {
	if _, err := NormalizeServerAddress(serverAddr); err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp6", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("通过 IPv6 连接 %s 失败: %w", serverAddr, err)
	}
	if tcpAddr, ok := conn.RemoteAddr().(*net.TCPAddr); ok && tcpAddr.IP.To4() != nil {
		_ = conn.Close()
		return nil, errors.New("服务端地址解析成了 IPv4，本客户端要求 IPv6")
	}
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(30 * time.Second)
	}
	return conn, nil
}

func openForward(ctx context.Context, serverAddr string, kind protocol.Kind, port uint16) (net.Conn, error) {
	return openForwardWith(ctx, serverAddr, kind, port, nil)
}

func openNetherNetForward(ctx context.Context, serverAddr string, port uint16, localIPv4 net.IP) (net.Conn, error) {
	if localIPv4 == nil {
		return nil, errors.New("没有可用的 NetherNet 本地 IPv4 地址")
	}
	return openForwardWith(ctx, serverAddr, protocol.KindNetherNetTCP, port, func(conn net.Conn) error {
		return protocol.WriteNetherNetIPv4(conn, localIPv4)
	})
}

func openForwardWith(ctx context.Context, serverAddr string, kind protocol.Kind, port uint16, postRequest func(net.Conn) error) (net.Conn, error) {
	conn, err := dialIPv6(ctx, serverAddr)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := protocol.WriteRequest(conn, kind, port); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("发送 %s 转发请求失败: %w", kind, err)
	}
	if postRequest != nil {
		if err := postRequest(conn); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("发送 %s 附加请求信息失败: %w", kind, err)
		}
	}
	status, payload, err := protocol.ReadResponse(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("读取 %s 转发响应失败: %w", kind, err)
	}
	if status != protocol.StatusOK {
		_ = conn.Close()
		message := strings.TrimSpace(string(payload))
		if message == "" {
			message = "unknown server error"
		}
		return nil, fmt.Errorf("服务端拒绝 %s 端口 %d: %s", kind, port, message)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func relayTCP(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyConn := func(dst, src net.Conn) {
		copyLoop(dst, src)
		done <- struct{}{}
	}
	go copyConn(a, b)
	go copyConn(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}

func copyLoop(dst, src net.Conn) {
	buf := make([]byte, tcpRelayBuffer)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			written := 0
			for written < n {
				nw, writeErr := dst.Write(buf[written:n])
				if writeErr != nil {
					return
				}
				written += nw
			}
		}
		if readErr != nil {
			return
		}
	}
}

type connTracker struct {
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

func newConnTracker() *connTracker {
	return &connTracker{conns: make(map[net.Conn]struct{})}
}

func (t *connTracker) add(conn net.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.conns[conn] = struct{}{}
	return true
}

func (t *connTracker) remove(conn net.Conn) {
	t.mu.Lock()
	delete(t.conns, conn)
	t.mu.Unlock()
}

func (t *connTracker) close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	conns := make([]net.Conn, 0, len(t.conns))
	for conn := range t.conns {
		conns = append(conns, conn)
	}
	t.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}
