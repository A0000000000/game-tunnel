package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

func TestServerForwardsToConfiguredTargets(t *testing.T) {
	if !supportsIPv6(t) {
		return
	}

	tcpEcho, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen TCP echo target: %v", err)
	}
	t.Cleanup(func() { _ = tcpEcho.Close() })
	go func() {
		for {
			conn, err := tcpEcho.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	udpEcho, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen UDP echo target: %v", err)
	}
	t.Cleanup(func() { _ = udpEcho.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := udpEcho.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = udpEcho.WriteToUDP(buf[:n], addr)
		}
	}()

	tcpTargetPort := tcpEcho.Addr().(*net.TCPAddr).Port
	udpTargetPort := udpEcho.LocalAddr().(*net.UDPAddr).Port
	var serverPort, tcpListenPort, udpListenPort int
	for {
		serverPort, err = freeIPv6Port()
		if err != nil {
			t.Fatalf("find free server port: %v", err)
		}
		tcpListenPort = freeTCP4Port(t)
		udpListenPort = freeUDP4Port(t)
		if tcpListenPort == udpListenPort {
			continue
		}
		if tcpListenPort == serverPort || udpListenPort == serverPort {
			continue
		}
		if tcpListenPort == tcpTargetPort || udpListenPort == udpTargetPort {
			continue
		}
		break
	}

	cfg := &config.ServerConfig{
		ServerPort: serverPort,
		Forwards: []config.Forward{
			{
				Name:     "Mapped echo",
				TCPPorts: []int{tcpListenPort},
				UDPPorts: []int{udpListenPort},
			},
		},
		TCPTargets: map[string]string{
			strconv.Itoa(tcpListenPort): net.JoinHostPort("127.0.0.1", strconv.Itoa(tcpTargetPort)),
		},
		UDPTargets: map[string]string{
			strconv.Itoa(udpListenPort): net.JoinHostPort("127.0.0.1", strconv.Itoa(udpTargetPort)),
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("test config invalid: %v", err)
	}
	srv, err := New(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	var once sync.Once
	shutdown := func() error {
		var result error
		once.Do(func() {
			cancel()
			select {
			case result = <-done:
			case <-time.After(3 * time.Second):
				result = errors.New("server did not stop after context cancellation")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = shutdown() })

	address := fmt.Sprintf("[::1]:%d", serverPort)
	waitForListener(t, address)

	t.Run("TCP target mapping", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindTCP, uint16(tcpListenPort)); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("status = %d (%s), want OK", status, payload)
		}
		message := []byte("mapped tcp target")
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

	t.Run("UDP target mapping", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindUDP, uint16(udpListenPort)); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if status != protocol.StatusOK {
			t.Fatalf("status = %d (%s), want OK", status, payload)
		}
		message := []byte("mapped udp target")
		if err := protocol.WriteFrame(conn, message); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		echo, err := protocol.ReadFrame(conn)
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if string(echo) != string(message) {
			t.Fatalf("echo = %q, want %q", echo, message)
		}
	})

	if err := shutdown(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Fatalf("server.Run returned %v", err)
	}
}

func freeTCP4Port(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free TCP4 port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func freeUDP4Port(t *testing.T) int {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("find free UDP4 port: %v", err)
	}
	port := listener.LocalAddr().(*net.UDPAddr).Port
	_ = listener.Close()
	return port
}
