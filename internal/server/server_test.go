package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

func TestServerConfigAndRelays(t *testing.T) {
	if !supportsIPv6(t) {
		return
	}

	tcpTarget, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen TCP target: %v", err)
	}
	t.Cleanup(func() { _ = tcpTarget.Close() })
	go func() {
		for {
			conn, err := tcpTarget.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	udpTarget, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen UDP target: %v", err)
	}
	t.Cleanup(func() { _ = udpTarget.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := udpTarget.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = udpTarget.WriteToUDP(buf[:n], addr)
		}
	}()

	tcpPort := uint16(tcpTarget.Addr().(*net.TCPAddr).Port)
	udpPort := uint16(udpTarget.LocalAddr().(*net.UDPAddr).Port)
	serverPort, err := freeIPv6Port()
	if err != nil {
		t.Fatalf("find free server port: %v", err)
	}
	for serverPort == int(tcpPort) || serverPort == int(udpPort) {
		serverPort, err = freeIPv6Port()
		if err != nil {
			t.Fatalf("find free server port: %v", err)
		}
	}

	cfg := &config.ServerConfig{
		ServerPort:   serverPort,
		ShowPassword: true,
		Forwards: []config.Forward{
			{
				Name:     "Echo",
				TCPPorts: []int{int(tcpPort)},
				UDPPorts: []int{int(udpPort)},
				Password: "game-password",
			},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("test config invalid: %v", err)
	}

	server, err := New(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- server.Run(ctx)
	}()
	var shutdownOnce sync.Once
	var shutdownErr error
	shutdown := func() error {
		shutdownOnce.Do(func() {
			cancel()
			select {
			case shutdownErr = <-done:
			case <-time.After(3 * time.Second):
				shutdownErr = errors.New("server did not stop after context cancellation")
			}
		})
		return shutdownErr
	}
	t.Cleanup(func() {
		_ = shutdown()
	})

	address := fmt.Sprintf("[::1]:%d", serverPort)
	waitForListener(t, address)

	t.Run("IPv4 is not accepted", func(t *testing.T) {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", serverPort), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			t.Fatal("server accepted a connection over IPv4")
		}
	})

	t.Run("config", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindConfig, 0); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("config status = %d, want OK", status)
		}
		var clientConfig config.ClientConfig
		if err := json.Unmarshal(payload, &clientConfig); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(clientConfig.Forwards) != 1 {
			t.Fatalf("forwards = %d, want 1", len(clientConfig.Forwards))
		}
		if clientConfig.ServerVersion != buildinfo.Version {
			t.Fatalf("serverVersion = %q, want %q", clientConfig.ServerVersion, buildinfo.Version)
		}
		if clientConfig.Forwards[0].Password != "game-password" {
			t.Fatalf("password = %q, want game-password", clientConfig.Forwards[0].Password)
		}
	})

	t.Run("hello exchanges versions", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteHelloRequest(conn, "test-client-version"); err != nil {
			t.Fatalf("WriteHelloRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK || string(payload) != buildinfo.Version {
			t.Fatalf("hello response status=%d payload=%q, want OK %q", status, payload, buildinfo.Version)
		}
		server.mu.Lock()
		gotClientVersion := server.clientVersions["::1"]
		server.mu.Unlock()
		if gotClientVersion != "test-client-version" {
			t.Fatalf("recorded client version = %q, want test-client-version", gotClientVersion)
		}
	})

	t.Run("ping", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		for i := 0; i < 2; i++ {
			if err := protocol.WriteRequest(conn, protocol.KindPing, 0); err != nil {
				t.Fatalf("WriteRequest %d: %v", i+1, err)
			}
			status, payload, err := protocol.ReadResponse(conn)
			if err != nil {
				t.Fatalf("ReadResponse %d: %v", i+1, err)
			}
			if status != protocol.StatusOK {
				t.Fatalf("ping %d status = %d (%s), want OK", i+1, status, payload)
			}
			if len(payload) != 0 {
				t.Fatalf("ping %d payload = %q, want empty", i+1, payload)
			}
		}
	})

	t.Run("heartbeat with RTT report", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		report := protocol.HeartbeatReport{
			LastRTT:    2 * time.Millisecond,
			AverageRTT: 3 * time.Millisecond,
		}
		if err := protocol.WriteHeartbeatRequest(conn, report); err != nil {
			t.Fatalf("WriteHeartbeatRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("heartbeat status = %d (%s), want OK", status, payload)
		}

		remote := conn.LocalAddr().String()
		found := false
		for _, client := range server.status().Clients {
			for _, connection := range client.Connections {
				if connection.Kind != "heartbeat" || connection.Remote != remote {
					continue
				}
				found = true
				if connection.Heartbeats != 1 {
					t.Fatalf("heartbeat count = %d, want 1", connection.Heartbeats)
				}
				if connection.LastRTTMs == nil || *connection.LastRTTMs != 2 || connection.AverageRTTMs == nil || *connection.AverageRTTMs != 3 {
					t.Fatalf("reported RTT = last %v average %v", connection.LastRTTMs, connection.AverageRTTMs)
				}
			}
		}
		if !found {
			t.Fatalf("heartbeat connection from %s was not in the status clients", remote)
		}
	})

	t.Run("TCP", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindTCP, tcpPort); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("TCP status = %d (%s), want OK", status, payload)
		}
		message := []byte("hello tcp tunnel")
		if _, err := conn.Write(message); err != nil {
			t.Fatalf("write: %v", err)
		}
		echo := make([]byte, len(message))
		if _, err := io.ReadFull(conn, echo); err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(echo) != string(message) {
			t.Fatalf("echo = %q, want %q", echo, message)
		}
	})

	t.Run("UDP", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindUDP, udpPort); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("UDP status = %d (%s), want OK", status, payload)
		}
		message := []byte("hello udp tunnel")
		if err := protocol.WriteFrame(conn, message); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		reply, err := protocol.ReadFrame(conn)
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if string(reply) != string(message) {
			t.Fatalf("echo = %q, want %q", reply, message)
		}
	})

	t.Run("rejects unconfigured ports", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindTCP, 1); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, _, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status == protocol.StatusOK {
			t.Fatal("unconfigured TCP port was accepted")
		}
	})

	if err := shutdown(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("server.Run returned %v", err)
	}
}

func TestNewHidesPasswordWhenShowPasswordIsFalse(t *testing.T) {
	cfg := &config.ServerConfig{
		ServerPort:   40000,
		ShowPassword: false,
		Forwards: []config.Forward{
			{Name: "Game", UDPPorts: []int{12345}, Password: "game-password"},
			{Name: "NoPassword", UDPPorts: []int{12346}},
		},
	}
	server, err := New(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	view, err := server.cfg.ClientViewForVersion(buildinfo.Version)
	if err != nil {
		t.Fatalf("ClientViewForVersion: %v", err)
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal client config: %v", err)
	}
	var clientConfig config.ClientConfig
	if err := json.Unmarshal(payload, &clientConfig); err != nil {
		t.Fatalf("unmarshal client config: %v", err)
	}
	if len(clientConfig.Forwards) != 2 {
		t.Fatalf("forwards = %d, want 2", len(clientConfig.Forwards))
	}
	if clientConfig.Forwards[0].Password != config.PasswordPresent {
		t.Fatalf("hidden password = %q, want %q", clientConfig.Forwards[0].Password, config.PasswordPresent)
	}
	if clientConfig.Forwards[1].Password != config.PasswordAbsent {
		t.Fatalf("passwordless item = %q, want %q", clientConfig.Forwards[1].Password, config.PasswordAbsent)
	}
	if bytes.Contains(payload, []byte("game-password")) {
		t.Fatalf("real password is present in the client payload: %s", payload)
	}
}

func supportsIPv6(t *testing.T) bool {
	t.Helper()
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
		return false
	}
	_ = listener.Close()
	return true
}

func freeIPv6Port() (int, error) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func waitForListener(t *testing.T, address string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp6", address, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("server did not start listening on %s", address)
}

func dialServer(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp6", address, time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", address, err)
	}
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	return conn
}
