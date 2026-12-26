// Package server implements the IPv6 tunnel server.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

const (
	handshakeTimeout  = 10 * time.Second
	targetDialTimeout = 10 * time.Second
	// A heartbeat connection sends a ping about once per second. Close idle
	// heartbeat connections so a silently dead client does not leak them.
	heartbeatIdleTimeout = 30 * time.Second
)

// Server accepts IPv6 TCP tunnel connections and relays them to the configured
// IP:port target, or to 127.0.0.1:<port> when no target is configured.
type Server struct {
	cfg               *config.ServerConfig
	logger            *log.Logger
	tcpPorts          map[uint16]struct{}
	udpPorts          map[uint16]struct{}
	overridePorts     map[uint16]string
	minecraftUDPPorts map[uint16]map[uint16]struct{}
	startTime         time.Time

	mu             sync.Mutex
	listener       net.Listener
	conns          map[net.Conn]*connectionState
	clientVersions map[string]string
	closing        bool

	broadcastMu  sync.Mutex
	broadcastSeq uint64
	broadcasts   []broadcastMessage
}

// connectionState is the server-side view exposed by the web dashboard. Its
// fields are guarded by Server.mu.
type connectionState struct {
	remote       string
	started      time.Time
	lastActivity time.Time
	kind         protocol.Kind
	port         uint16
	target       string
	heartbeats   uint64
	rttLast      time.Duration
	rttAverage   time.Duration
	rttReported  bool
}

// New creates a tunnel server. The configuration must already be validated.
func New(cfg *config.ServerConfig, logger *log.Logger) (*Server, error) {
	if cfg == nil {
		return nil, errors.New("nil config")
	}
	if logger == nil {
		logger = log.Default()
	}
	minecraftUDPPorts := make(map[uint16]map[uint16]struct{})
	for _, forward := range cfg.Forwards {
		if forward.OverrideType != config.OverrideTypeMinecraft {
			continue
		}
		udpPorts := make(map[uint16]struct{}, len(forward.UDPPorts))
		for _, port := range forward.UDPPorts {
			udpPorts[uint16(port)] = struct{}{}
		}
		minecraftUDPPorts[uint16(forward.TCPPorts[0])] = udpPorts
	}
	return &Server{
		cfg:               cfg,
		logger:            logger,
		tcpPorts:          cfg.AllowedTCP(),
		udpPorts:          cfg.AllowedUDP(),
		overridePorts:     cfg.OverrideTCPPorts(),
		minecraftUDPPorts: minecraftUDPPorts,
		conns:             make(map[net.Conn]*connectionState),
		clientVersions:    make(map[string]string),
	}, nil
}

// Run listens on [::]:serverPort and serves until ctx is cancelled or the
// listener fails.
func (s *Server) Run(ctx context.Context) error {
	address := fmt.Sprintf("[::]:%d", s.cfg.ServerPort)
	listener, err := net.Listen("tcp6", address)
	if err != nil {
		return fmt.Errorf("listen on IPv6 TCP %s: %w", address, err)
	}

	s.mu.Lock()
	s.listener = listener
	s.startTime = time.Now()
	s.mu.Unlock()

	s.logger.Printf("IPv6 TCP tunnel listening on %s", listener.Addr())
	s.logger.Printf("loaded %d forward(s), %d TCP port(s), %d UDP port(s), showPassword=%t",
		len(s.cfg.Forwards), len(s.tcpPorts), len(s.udpPorts), s.cfg.ShowPassword)

	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-stopWatch:
		}
	}()
	defer close(stopWatch)
	defer s.Close()

	stopWeb, err := s.startWeb()
	if err != nil {
		return fmt.Errorf("start web dashboard: %w", err)
	}
	defer stopWeb()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if s.isClosing() || errors.Is(err, net.ErrClosed) {
				return nil
			}
			s.logger.Printf("accept error: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		if !s.track(conn) {
			conn.Close()
			continue
		}
		go s.handle(conn)
	}
}

// Close stops accepting new connections and closes every active connection.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.closing = true
	listener := s.listener
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.mu.Unlock()

	if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range conns {
		_ = conn.Close()
	}
}

func (s *Server) isClosing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *Server) track(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	now := time.Now()
	s.conns[conn] = &connectionState{
		remote:       conn.RemoteAddr().String(),
		started:      now,
		lastActivity: now,
	}
	return true
}

func (s *Server) untrack(conn net.Conn) {
	s.mu.Lock()
	delete(s.conns, conn)
	s.mu.Unlock()
}

func (s *Server) setConnection(conn net.Conn, kind protocol.Kind, port uint16, target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.conns[conn]; ok {
		state.kind = kind
		state.port = port
		state.target = target
		state.lastActivity = time.Now()
	}
}

func (s *Server) noteHeartbeat(conn net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.conns[conn]; ok {
		state.heartbeats++
		state.lastActivity = time.Now()
	}
}

func (s *Server) recordHeartbeatReport(conn net.Conn, report protocol.HeartbeatReport) {
	if report.LastRTT <= 0 && report.AverageRTT <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.conns[conn]; ok {
		state.rttLast = report.LastRTT
		state.rttAverage = report.AverageRTT
		state.rttReported = true
	}
}

func (s *Server) setClientVersion(remote, version string) {
	host := remote
	if parsedHost, _, err := net.SplitHostPort(remote); err == nil {
		host = parsedHost
	}
	s.mu.Lock()
	s.clientVersions[host] = version
	s.mu.Unlock()
}

// serveHeartbeat keeps one heartbeat connection alive. kind is KindPing for
// legacy clients (no report payload) or KindHeartbeat for clients that also
// report their most recent RTT measurements.
func (s *Server) serveHeartbeat(conn net.Conn, kind protocol.Kind, initialReport *protocol.HeartbeatReport) {
	_ = conn.SetDeadline(time.Time{})
	s.setConnection(conn, kind, 0, "")
	if initialReport != nil {
		s.recordHeartbeatReport(conn, *initialReport)
	}
	s.noteHeartbeat(conn)
	broadcastCursor := s.latestBroadcastID()
	sendResponse := func() error {
		var payload []byte
		if id, text, ok := s.nextBroadcastAfter(broadcastCursor); ok {
			broadcastCursor = id
			payload = []byte(text)
		}
		return protocol.WriteResponse(conn, protocol.StatusOK, payload)
	}
	if err := sendResponse(); err != nil {
		if !s.isClosing() {
			s.logger.Printf("send heartbeat response to %s failed: %v", conn.RemoteAddr(), err)
		}
		return
	}

	for {
		_ = conn.SetReadDeadline(time.Now().Add(heartbeatIdleTimeout))
		next, err := protocol.ReadRequest(conn)
		if err != nil {
			// Normal heartbeat connection close, or the client stopped
			// sending heartbeats. Do not log every disconnect.
			return
		}
		if next.Kind != kind || next.Port != 0 {
			_ = protocol.WriteResponse(conn, protocol.StatusError, []byte("heartbeat connection only accepts its heartbeat kind"))
			return
		}
		if kind == protocol.KindHeartbeat {
			report, err := protocol.ReadHeartbeatReport(conn)
			if err != nil {
				return
			}
			s.recordHeartbeatReport(conn, report)
		}
		s.noteHeartbeat(conn)
		if err := sendResponse(); err != nil {
			return
		}
	}
}

func (s *Server) handle(conn net.Conn) {
	defer s.untrack(conn)
	defer conn.Close()

	remote := conn.RemoteAddr().String()
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(30 * time.Second)
	}
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))

	request, err := protocol.ReadRequest(conn)
	if err != nil {
		if !s.isClosing() {
			s.logger.Printf("handshake from %s failed: %v", remote, err)
		}
		return
	}
	var overrideIPv4 net.IP
	if request.Kind == protocol.KindNetherNetTCP {
		overrideIPv4, err = protocol.ReadNetherNetTCPIPv4(conn)
		if err != nil {
			s.writeError(conn, "override local IPv4 is missing or invalid")
			s.logger.Printf("Minecraft override TCP %d from %s: invalid local IPv4: %v", request.Port, remote, err)
			return
		}
		if !validNetherNetClientIPv4(overrideIPv4) {
			s.writeError(conn, "override local IPv4 must be a usable non-loopback address")
			s.logger.Printf("Minecraft override TCP %d from %s: unusable local IPv4 %s", request.Port, remote, overrideIPv4)
			return
		}
	}

	switch request.Kind {
	case protocol.KindConfig, protocol.KindConfigClientVersion:
		clientVersion := buildinfo.DefaultClientVersion
		if request.Kind == protocol.KindConfigClientVersion {
			clientVersion, err = protocol.ReadClientVersion(conn)
			if err != nil {
				s.writeError(conn, "client version is missing or invalid")
				s.logger.Printf("config request from %s failed: read client version: %v", remote, err)
				return
			}
		}
		view, err := s.cfg.ClientViewForVersion(clientVersion)
		if err != nil {
			s.writeError(conn, "client version is invalid")
			s.logger.Printf("config request from %s failed: %v", remote, err)
			return
		}
		view.ServerVersion = buildinfo.Version
		payload, err := json.Marshal(view)
		if err != nil {
			s.writeError(conn, "build config failed")
			s.logger.Printf("marshal config for %s failed: %v", remote, err)
			return
		}
		s.setClientVersion(remote, clientVersion)
		s.setConnection(conn, request.Kind, 0, "")
		if err := protocol.WriteResponse(conn, protocol.StatusOK, payload); err != nil {
			if !s.isClosing() {
				s.logger.Printf("send config to %s failed: %v", remote, err)
			}
			return
		}
		s.logger.Printf("config requested by %s (clientVersion %s, forwards %d)", remote, clientVersion, len(view.Forwards))

	case protocol.KindPing:
		// Legacy heartbeat clients send KindPing without a report payload.
		s.serveHeartbeat(conn, protocol.KindPing, nil)

	case protocol.KindHeartbeat:
		report, err := protocol.ReadHeartbeatReport(conn)
		if err != nil {
			return
		}
		s.serveHeartbeat(conn, protocol.KindHeartbeat, &report)

	case protocol.KindHello:
		clientVersion, err := protocol.ReadHelloClientVersion(conn)
		if err != nil {
			s.logger.Printf("hello from %s failed: %v", remote, err)
			return
		}
		s.setClientVersion(remote, clientVersion)
		s.setConnection(conn, protocol.KindHello, 0, "")
		s.logger.Printf("client hello from %s: version %q", remote, clientVersion)
		if err := protocol.WriteResponse(conn, protocol.StatusOK, []byte(buildinfo.Version)); err != nil && !s.isClosing() {
			s.logger.Printf("send hello response to %s failed: %v", remote, err)
		}

	case protocol.KindUDP:
		if _, allowed := s.udpPorts[request.Port]; !allowed {
			s.writeError(conn, "UDP port is not configured for forwarding")
			s.logger.Printf("rejected UDP %d from %s", request.Port, remote)
			return
		}
		targetAddress := s.cfg.UDPTarget(request.Port)
		target, err := dialUDPTarget(targetAddress)
		if err != nil {
			s.writeError(conn, "UDP forward target is unavailable")
			s.logger.Printf("dial UDP %s for %s failed: %v", targetAddress, remote, err)
			return
		}
		_ = conn.SetDeadline(time.Time{})
		if err := protocol.WriteResponse(conn, protocol.StatusOK, nil); err != nil {
			_ = target.Close()
			return
		}
		s.setConnection(conn, protocol.KindUDP, request.Port, targetAddress)
		s.logger.Printf("UDP %s -> %s", remote, targetAddress)
		relayUDP(conn, target)

	case protocol.KindTCP, protocol.KindNetherNetTCP:
		if _, allowed := s.tcpPorts[request.Port]; !allowed {
			s.writeError(conn, "TCP port is not configured for forwarding")
			s.logger.Printf("rejected TCP %d from %s", request.Port, remote)
			return
		}
		if request.Kind == protocol.KindNetherNetTCP {
			if overrideType, enabled := s.overridePorts[request.Port]; !enabled || overrideType != config.OverrideTypeMinecraft {
				s.writeError(conn, "Minecraft override is not enabled for this TCP port")
				s.logger.Printf("rejected Minecraft override TCP %d from %s: forward is not enabled for overrideType %q", request.Port, remote, overrideType)
				return
			}
		}
		targetAddress := s.cfg.TCPTarget(request.Port)
		target, err := net.DialTimeout("tcp", targetAddress, targetDialTimeout)
		if err != nil {
			s.writeError(conn, "TCP forward target is unavailable")
			s.logger.Printf("dial TCP %s for %s failed: %v", targetAddress, remote, err)
			return
		}
		if tcpTarget, ok := target.(*net.TCPConn); ok {
			_ = tcpTarget.SetNoDelay(true)
			_ = tcpTarget.SetKeepAlive(true)
			_ = tcpTarget.SetKeepAlivePeriod(30 * time.Second)
		}
		_ = conn.SetDeadline(time.Time{})
		if err := protocol.WriteResponse(conn, protocol.StatusOK, nil); err != nil {
			_ = target.Close()
			return
		}
		s.setConnection(conn, request.Kind, request.Port, targetAddress)
		if request.Kind == protocol.KindNetherNetTCP {
			s.logger.Printf("Minecraft override TCP %s -> %s, local IPv4 %s, port %d", remote, targetAddress, overrideIPv4, request.Port)
			relayNetherNetTCP(conn, target, overrideIPv4, s.minecraftUDPPorts[request.Port], s.logger)
		} else {
			s.logger.Printf("TCP %s -> %s", remote, targetAddress)
			relayTCP(conn, target)
		}
	}
}

func dialUDPTarget(target string) (*net.UDPConn, error) {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, fmt.Errorf("target %q is not an IP:port", target)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("target %q has an invalid port", target)
	}
	network := "udp4"
	if ip.To4() == nil {
		network = "udp6"
	}
	return net.DialUDP(network, nil, &net.UDPAddr{IP: ip, Port: port})
}

func (s *Server) writeError(conn net.Conn, message string) {
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_ = protocol.WriteResponse(conn, protocol.StatusError, []byte(message))
}

func relayUDP(client net.Conn, target *net.UDPConn) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		defer client.Close()
		defer target.Close()
		for {
			payload, err := protocol.ReadFrame(client)
			if err != nil {
				return
			}
			if _, err := target.Write(payload); err != nil {
				return
			}
		}
	}()

	go func() {
		defer wg.Done()
		defer client.Close()
		defer target.Close()
		buf := make([]byte, protocol.MaxDatagramSize)
		for {
			n, err := target.Read(buf)
			if err != nil {
				return
			}
			if err := protocol.WriteFrame(client, buf[:n]); err != nil {
				return
			}
		}
	}()

	wg.Wait()
}

func relayTCP(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyConn := func(dst, src net.Conn) {
		_, _ = copyAndDiscard(dst, src)
		done <- struct{}{}
	}
	go copyConn(a, b)
	go copyConn(b, a)
	<-done
	_ = a.Close()
	_ = b.Close()
	<-done
}

func copyAndDiscard(dst, src net.Conn) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			nw, writeErr := dst.Write(buf[:n])
			written += int64(nw)
			if writeErr != nil {
				return written, writeErr
			}
			if nw != n {
				return written, errors.New("short write")
			}
		}
		if readErr != nil {
			return written, readErr
		}
	}
}
