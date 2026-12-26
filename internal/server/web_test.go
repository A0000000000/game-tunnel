package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

func TestDashboardAndStatusAPI(t *testing.T) {
	cfg := &config.ServerConfig{
		ServerPort:   40000,
		WebListen:    "192.0.2.10:8090",
		ShowPassword: true,
		Forwards: []config.Forward{
			{Name: "Example UDP 1", UDPPorts: []int{9000}, Password: "secret-password"},
		},
		UDPTargets: map[string]string{"9000": "192.0.2.50:9000"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	server, err := New(cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	server.startTime = time.Now().Add(-125 * time.Second)
	server.clientVersions["pipe"] = "test-client-version"

	heartbeatConn, heartbeatOther := net.Pipe()
	defer heartbeatConn.Close()
	defer heartbeatOther.Close()
	if !server.track(heartbeatConn) {
		t.Fatal("heartbeat connection was not tracked")
	}
	server.setConnection(heartbeatConn, protocol.KindHeartbeat, 0, "")
	server.noteHeartbeat(heartbeatConn)
	server.noteHeartbeat(heartbeatConn)
	server.recordHeartbeatReport(heartbeatConn, protocol.HeartbeatReport{
		LastRTT:    2 * time.Millisecond,
		AverageRTT: 3 * time.Millisecond,
	})

	udpConn, udpOther := net.Pipe()
	defer udpConn.Close()
	defer udpOther.Close()
	if !server.track(udpConn) {
		t.Fatal("UDP connection was not tracked")
	}
	server.setConnection(udpConn, protocol.KindUDP, 9000, cfg.UDPTarget(9000))

	handler := server.webHandler()

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	apiResponse := httptest.NewRecorder()
	handler.ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", apiResponse.Code)
	}
	if contentType := apiResponse.Header().Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Fatalf("content type = %q", contentType)
	}
	if bytes.Contains(apiResponse.Body.Bytes(), []byte("secret-password")) {
		t.Fatalf("status API leaked a password: %s", apiResponse.Body.String())
	}

	var status statusResponse
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status.Counts.Heartbeat != 1 || status.Counts.UDP != 1 || status.Counts.TCP != 0 || status.Counts.Total != 2 {
		t.Fatalf("unexpected counts: %+v", status.Counts)
	}
	if status.UniqueClients != 1 {
		t.Fatalf("unique clients = %d, want 1", status.UniqueClients)
	}
	if len(status.Connections) != 2 {
		t.Fatalf("connections = %d, want 2", len(status.Connections))
	}
	if len(status.Clients) != 1 {
		t.Fatalf("clients = %d, want 1", len(status.Clients))
	}
	client := status.Clients[0]
	if client.LastRTTMs == nil || *client.LastRTTMs != 2 || client.AverageRTTMs == nil || *client.AverageRTTMs != 3 {
		t.Fatalf("client RTT stats = last %v average %v", client.LastRTTMs, client.AverageRTTMs)
	}
	if client.Heartbeats != 2 || len(client.Connections) != 2 {
		t.Fatalf("client data = %+v", client)
	}
	if client.ClientVersion != "test-client-version" {
		t.Fatalf("clientVersion = %q, want test-client-version", client.ClientVersion)
	}
	if status.ServerVersion != buildinfo.Version {
		t.Fatalf("serverVersion = %q, want %q", status.ServerVersion, buildinfo.Version)
	}
	if len(status.Forwards) != 1 || status.Forwards[0].UDPTargets["9000"] != "192.0.2.50:9000" {
		t.Fatalf("unexpected forward data: %+v", status.Forwards)
	}
	if status.UptimeSeconds < 100 {
		t.Fatalf("uptime = %d, want at least 100", status.UptimeSeconds)
	}
	for _, connection := range status.Connections {
		if connection.Kind == "heartbeat" && connection.Heartbeats != 2 {
			t.Fatalf("heartbeat count = %d, want 2", connection.Heartbeats)
		}
		if connection.Kind == "udp" && connection.Target != "192.0.2.50:9000" {
			t.Fatalf("UDP target = %q", connection.Target)
		}
	}

	htmlRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	htmlResponse := httptest.NewRecorder()
	handler.ServeHTTP(htmlResponse, htmlRequest)
	if htmlResponse.Code != http.StatusOK {
		t.Fatalf("dashboard status code = %d", htmlResponse.Code)
	}
	if !bytes.Contains(htmlResponse.Body.Bytes(), []byte("game-tunnel 服务端状态")) {
		t.Fatal("dashboard HTML is missing its title")
	}
	if !bytes.Contains(htmlResponse.Body.Bytes(), []byte("当前活动连接（按客户端分组）")) {
		t.Fatal("dashboard HTML is missing the grouped connections section")
	}

	postRequest := httptest.NewRequest(http.MethodPost, "/api/status", nil)
	postResponse := httptest.NewRecorder()
	handler.ServeHTTP(postResponse, postRequest)
	if postResponse.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/status status code = %d, want 405", postResponse.Code)
	}
}
