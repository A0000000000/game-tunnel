package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

func TestServerFiltersConfigByClientVersionAndBroadcasts(t *testing.T) {
	if !supportsIPv6(t) {
		return
	}
	serverPort, err := freeIPv6Port()
	if err != nil {
		t.Fatalf("free IPv6 port: %v", err)
	}
	cfg := &config.ServerConfig{
		ServerPort: serverPort,
		Forwards: []config.Forward{
			{Name: "Palworld", UDPPorts: []int{8211}, MinClientVersion: "0.1.0"},
			{Name: "Minecraft", TCPPorts: []int{19132}, UDPPorts: []int{19132}, OverrideType: config.OverrideTypeMinecraft, MinClientVersion: "0.4.0"},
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
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	address := fmt.Sprintf("[::1]:%d", serverPort)
	waitForListener(t, address)

	t.Run("legacy config defaults to client version 0.1.0", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindConfig, 0); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK {
			t.Fatalf("legacy config status=%d err=%v", status, err)
		}
		var view config.ClientConfig
		if err := json.Unmarshal(payload, &view); err != nil {
			t.Fatalf("unmarshal config: %v", err)
		}
		if len(view.Forwards) != 1 || view.Forwards[0].Name != "Palworld" {
			t.Fatalf("legacy config forwards = %+v, want only Palworld", view.Forwards)
		}
		if view.ServerVersion != buildinfo.Version {
			t.Fatalf("serverVersion = %q, want %q", view.ServerVersion, buildinfo.Version)
		}
		srv.mu.Lock()
		gotVersion := srv.clientVersions["::1"]
		srv.mu.Unlock()
		if gotVersion != buildinfo.DefaultClientVersion {
			t.Fatalf("legacy client version recorded as %q, want %q", gotVersion, buildinfo.DefaultClientVersion)
		}
	})

	t.Run("versioned config filters forwards", func(t *testing.T) {
		for _, test := range []struct {
			version string
			want    []string
		}{
			{version: "0.3.0", want: []string{"Palworld"}},
			{version: "0.4.0", want: []string{"Palworld", "Minecraft"}},
		} {
			conn := dialServer(t, address)
			if err := protocol.WriteConfigRequest(conn, test.version); err != nil {
				t.Fatalf("WriteConfigRequest(%q): %v", test.version, err)
			}
			status, payload, err := protocol.ReadResponse(conn)
			_ = conn.Close()
			if err != nil || status != protocol.StatusOK {
				t.Fatalf("versioned config %q status=%d err=%v", test.version, status, err)
			}
			var view config.ClientConfig
			if err := json.Unmarshal(payload, &view); err != nil {
				t.Fatalf("unmarshal config: %v", err)
			}
			if len(view.Forwards) != len(test.want) {
				t.Fatalf("client %s got %d forwards, want %v", test.version, len(view.Forwards), test.want)
			}
			for i, name := range test.want {
				if view.Forwards[i].Name != name {
					t.Fatalf("client %s forward[%d] = %q, want %q", test.version, i, view.Forwards[i].Name, name)
				}
			}
		}
	})

	t.Run("web broadcast reaches connected heartbeat client", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteHeartbeatRequest(conn, protocol.HeartbeatReport{}); err != nil {
			t.Fatalf("initial heartbeat: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK || len(payload) != 0 {
			t.Fatalf("initial heartbeat status=%d payload=%q err=%v", status, payload, err)
		}

		body := `{"message":"server broadcast test"}`
		req := httptest.NewRequest(http.MethodPost, "/api/broadcast", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.webHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("broadcast API status = %d, body = %s", rec.Code, rec.Body.String())
		}

		if err := protocol.WriteHeartbeatRequest(conn, protocol.HeartbeatReport{}); err != nil {
			t.Fatalf("second heartbeat: %v", err)
		}
		status, payload, err = protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK {
			t.Fatalf("second heartbeat status=%d err=%v", status, err)
		}
		if string(payload) != "server broadcast test" {
			t.Fatalf("broadcast payload = %q, want server broadcast test", payload)
		}

		if err := protocol.WriteHeartbeatRequest(conn, protocol.HeartbeatReport{}); err != nil {
			t.Fatalf("third heartbeat: %v", err)
		}
		status, payload, err = protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK || len(payload) != 0 {
			t.Fatalf("third heartbeat status=%d payload=%q err=%v", status, payload, err)
		}
	})

	t.Run("broadcast API validation", func(t *testing.T) {
		for _, test := range []struct {
			method string
			body   string
			want   int
		}{
			{method: http.MethodGet, body: "", want: http.StatusMethodNotAllowed},
			{method: http.MethodPost, body: `{"message":"   "}`, want: http.StatusBadRequest},
			{method: http.MethodPost, body: `{"message":"` + strings.Repeat("x", maxBroadcastLength+1) + `"}`, want: http.StatusBadRequest},
		} {
			req := httptest.NewRequest(test.method, "/api/broadcast", strings.NewReader(test.body))
			rec := httptest.NewRecorder()
			srv.webHandler().ServeHTTP(rec, req)
			if rec.Code != test.want {
				t.Fatalf("%s %q status = %d, want %d", test.method, test.body, rec.Code, test.want)
			}
		}
	})
}
