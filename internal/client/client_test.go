package client

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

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
			if err := protocol.WriteResponse(conn, protocol.StatusOK, nil); err != nil {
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
		rtt, err := heartbeat.RTT(ctx, last, average)
		if err != nil {
			t.Fatalf("Heartbeat.RTT %d: %v", i+1, err)
		}
		if rtt < 0 {
			t.Fatalf("Heartbeat.RTT %d returned negative RTT %v", i+1, rtt)
		}
	}
	if err := <-serverResult; err != nil {
		t.Fatalf("heartbeat test server: %v", err)
	}
}
