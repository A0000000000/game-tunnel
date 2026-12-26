package client

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

func TestNormalizeServerAddress(t *testing.T) {
	valid := []struct {
		input string
		want  string
	}{
		{input: "game.example.com:40000", want: "game.example.com:40000"},
		{input: " [2408:8207::10]:40000 ", want: "[2408:8207::10]:40000"},
		{input: "localhost:1", want: "localhost:1"},
		{input: "example.com:065535", want: "example.com:65535"},
	}
	for _, test := range valid {
		got, err := NormalizeServerAddress(test.input)
		if err != nil {
			t.Fatalf("NormalizeServerAddress(%q): %v", test.input, err)
		}
		if got != test.want {
			t.Fatalf("NormalizeServerAddress(%q) = %q, want %q", test.input, got, test.want)
		}
	}

	invalid := []string{
		"",
		"game.example.com",
		":40000",
		"game.example.com:0",
		"game.example.com:65536",
		"game.example.com:not-a-port",
		"2408:8207::10:40000",
	}
	for _, input := range invalid {
		if _, err := NormalizeServerAddress(input); err == nil {
			t.Fatalf("NormalizeServerAddress(%q) accepted an invalid address", input)
		}
	}
}

func TestDiscoverLocalIPv4Override(t *testing.T) {
	t.Setenv(LocalIPv4Env, "192.0.2.51")
	got, err := DiscoverLocalIPv4()
	if err != nil {
		t.Fatalf("DiscoverLocalIPv4: %v", err)
	}
	if got.String() != "192.0.2.51" {
		t.Fatalf("local IPv4 = %s, want 192.0.2.51", got)
	}

	t.Setenv(LocalIPv4Env, "127.0.0.1")
	if _, err := DiscoverLocalIPv4(); err == nil {
		t.Fatal("loopback local IPv4 override was accepted")
	}
	t.Setenv(LocalIPv4Env, "2001:db8::1")
	if _, err := DiscoverLocalIPv4(); err == nil {
		t.Fatal("IPv6 local IPv4 override was accepted")
	}
}

func TestHandshakeVersion(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	defer listener.Close()

	serverResult := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer conn.Close()
		request, err := protocol.ReadRequest(conn)
		if err != nil {
			serverResult <- err
			return
		}
		if request.Kind != protocol.KindHello || request.Port != 0 {
			serverResult <- fmt.Errorf("unexpected request %+v", request)
			return
		}
		clientVersion, err := protocol.ReadHelloClientVersion(conn)
		if err != nil {
			serverResult <- err
			return
		}
		if clientVersion != buildinfo.Version {
			serverResult <- fmt.Errorf("client version %q, want %q", clientVersion, buildinfo.Version)
			return
		}
		serverResult <- protocol.WriteResponse(conn, protocol.StatusOK, []byte("9.8.7"))
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	version, err := HandshakeVersion(ctx, listener.Addr().String())
	if err != nil {
		t.Fatalf("HandshakeVersion: %v", err)
	}
	if version != "9.8.7" {
		t.Fatalf("server version = %q, want 9.8.7", version)
	}
	if err := <-serverResult; err != nil {
		t.Fatalf("handshake test server: %v", err)
	}
}

func TestOpenNetherNetForwardSendsLocalIPv4Once(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	defer listener.Close()

	localIPv4 := net.IPv4(192, 0, 2, 51)
	serverResult := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer conn.Close()
		request, err := protocol.ReadRequest(conn)
		if err != nil {
			serverResult <- err
			return
		}
		if request.Kind != protocol.KindNetherNetTCP || request.Port != 19132 {
			serverResult <- fmt.Errorf("unexpected request %+v", request)
			return
		}
		ip, err := protocol.ReadNetherNetTCPIPv4(conn)
		if err != nil {
			serverResult <- err
			return
		}
		if !ip.Equal(localIPv4) {
			serverResult <- fmt.Errorf("client local IPv4 = %s, want %s", ip, localIPv4)
			return
		}
		if err := protocol.WriteResponse(conn, protocol.StatusOK, nil); err != nil {
			serverResult <- err
			return
		}
		serverResult <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := openNetherNetForward(ctx, listener.Addr().String(), 19132, localIPv4)
	if err != nil {
		t.Fatalf("openNetherNetForward: %v", err)
	}
	defer conn.Close()
	if err := <-serverResult; err != nil {
		t.Fatalf("handshake server: %v", err)
	}
}

func TestHeartbeat(t *testing.T) {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback is unavailable: %v", err)
	}
	defer listener.Close()

	serverResult := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer conn.Close()
		for i := 0; i < 2; i++ {
			request, err := protocol.ReadRequest(conn)
			if err != nil {
				serverResult <- err
				return
			}
			if request.Kind != protocol.KindHeartbeat || request.Port != 0 {
				serverResult <- fmt.Errorf("unexpected request %+v", request)
				return
			}
			report, err := protocol.ReadHeartbeatReport(conn)
			if err != nil {
				serverResult <- err
				return
			}
			if i == 0 && (report.LastRTT != 0 || report.AverageRTT != 0) {
				serverResult <- fmt.Errorf("unexpected first report %+v", report)
				return
			}
			if i == 1 && (report.LastRTT != time.Millisecond || report.AverageRTT != time.Millisecond) {
				serverResult <- fmt.Errorf("unexpected second report %+v", report)
				return
			}
			var payload []byte
			if i == 1 {
				payload = []byte("测试广播")
			}
			if err := protocol.WriteResponse(conn, protocol.StatusOK, payload); err != nil {
				serverResult <- err
				return
			}
		}
		serverResult <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	heartbeat, err := OpenHeartbeat(ctx, listener.Addr().String())
	if err != nil {
		t.Fatalf("OpenHeartbeat: %v", err)
	}
	defer heartbeat.Close()
	for i := 0; i < 2; i++ {
		last, average := time.Duration(0), time.Duration(0)
		if i == 1 {
			last, average = time.Millisecond, time.Millisecond
		}
		rtt, broadcast, err := heartbeat.RTT(ctx, last, average)
		if err != nil {
			t.Fatalf("Heartbeat.RTT %d: %v", i+1, err)
		}
		if i == 0 && broadcast != "" {
			t.Fatalf("Heartbeat.RTT %d got unexpected broadcast %q", i+1, broadcast)
		}
		if i == 1 && broadcast != "测试广播" {
			t.Fatalf("Heartbeat.RTT %d broadcast = %q, want 测试广播", i+1, broadcast)
		}
		if rtt < 0 {
			t.Fatalf("Heartbeat.RTT %d returned negative RTT %v", i+1, rtt)
		}
	}
	if err := <-serverResult; err != nil {
		t.Fatalf("heartbeat test server: %v", err)
	}
}
