package server

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/config"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

const testSDPAnswer = "v=0\r\n" +
	"o=- 987654321 2 IN IP4 127.0.0.1\r\n" +
	"s=-\r\n" +
	"t=0 0\r\n" +
	"a=fingerprint:sha-256 11:22:33:44\r\n" +
	"a=identity:example-answer-identity\r\n" +
	"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n" +
	"c=IN IP4 0.0.0.0\r\n" +
	"a=ice-ufrag:wxyz\r\n" +
	"a=candidate:1 1 udp 2130706431 10.0.0.31 19132 typ host\r\n" +
	"a=candidate:2 1 udp 1694498815 2001:db8::e5c 19132 typ host\r\n" +
	"a=candidate:3 1 tcp 1518280447 10.0.0.31 9 typ host tcptype active\r\n" +
	"a=end-of-candidates\r\n"

func TestRewriteSDPCandidates(t *testing.T) {
	localIPv4 := net.IPv4(192, 0, 2, 51)
	got, count := rewriteSDPCandidates([]byte(testSDPAnswer), localIPv4, udpPortSet(19132))
	if count != 2 {
		t.Fatalf("rewrote %d candidates, want 2", count)
	}
	text := string(got)
	if !strings.Contains(text, "a=candidate:1 1 udp 2130706431 192.0.2.51 19132 typ host\r\n") {
		t.Fatalf("IPv4 UDP candidate was not rewritten:\n%s", text)
	}
	if !strings.Contains(text, "a=candidate:2 1 udp 1694498815 192.0.2.51 19132 typ host\r\n") {
		t.Fatalf("IPv6 UDP candidate was not rewritten:\n%s", text)
	}
	if !strings.Contains(text, "a=candidate:3 1 tcp 1518280447 10.0.0.31 9 typ host tcptype active\r\n") {
		t.Fatalf("TCP candidate was unexpectedly changed:\n%s", text)
	}
	if !strings.Contains(text, "a=fingerprint:sha-256 11:22:33:44\r\n") ||
		!strings.Contains(text, "a=identity:example-answer-identity\r\n") {
		t.Fatalf("identity or fingerprint changed:\n%s", text)
	}
	if strings.Count(text, "\r\n") != strings.Count(testSDPAnswer, "\r\n") {
		t.Fatalf("CRLF line endings were not preserved")
	}
}

func TestRewriteSDPCandidatesNoMatch(t *testing.T) {
	body := []byte("v=0\r\ns=-\r\na=candidate:1 1 tcp 1 10.0.0.1 9 typ host\r\n")
	got, count := rewriteSDPCandidates(body, net.IPv4(192, 0, 2, 2), udpPortSet(19132))
	if count != 0 || !bytes.Equal(got, body) {
		t.Fatalf("rewrite=%d body changed=%t, want unchanged with zero rewrites", count, !bytes.Equal(got, body))
	}
}

func TestRewriteSDPCandidatesAlsoUpdatesConnectionAndRelatedAddress(t *testing.T) {
	body := "v=0\r\n" +
		"c=IN IP6 2001:db8::e5c\r\n" +
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n" +
		"c=IN IP4 10.0.0.31\r\n" +
		"a=candidate:9 1 udp 1694498815 2001:db8::e5c 19132 typ srflx raddr 10.0.0.31 rport 19132\r\n" +
		"a=candidate:10 1 udp 2130706431 0.0.0.0 19132 typ host\r\n"
	got, count := rewriteSDPCandidates([]byte(body), net.IPv4(192, 0, 2, 51), udpPortSet(19132))
	if count != 2 {
		t.Fatalf("rewrote %d candidates, want 2", count)
	}
	text := string(got)
	for _, want := range []string{
		"c=IN IP4 192.0.2.51\r\n",
		"a=candidate:9 1 udp 1694498815 192.0.2.51 19132 typ srflx raddr 192.0.2.51 rport 19132\r\n",
		"a=candidate:10 1 udp 2130706431 192.0.2.51 19132 typ host\r\n",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("rewritten SDP missing %q:\n%s", want, text)
		}
	}
}

func TestRewriteSDPCandidatesPreservesAllowedPorts(t *testing.T) {
	body := "v=0\r\n" +
		"m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\n" +
		"a=candidate:1 1 udp 2130706431 10.0.0.31 19132 typ host\r\n" +
		"a=candidate:2 1 udp 1694498815 10.0.0.31 19133 typ host\r\n" +
		"a=candidate:3 1 udp 1694498815 10.0.0.31 19134 typ host\r\n"
	got, count := rewriteSDPCandidates([]byte(body), net.IPv4(192, 0, 2, 51), udpPortSet(19132, 19133))
	if count != 2 {
		t.Fatalf("rewrote %d candidates, want 2", count)
	}
	text := string(got)
	if !strings.Contains(text, "192.0.2.51 19132 typ host\r\n") ||
		!strings.Contains(text, "192.0.2.51 19133 typ host\r\n") {
		t.Fatalf("allowed ports were not preserved:\n%s", text)
	}
	if !strings.Contains(text, "10.0.0.31 19134 typ host\r\n") {
		t.Fatalf("unlisted port was unexpectedly rewritten:\n%s", text)
	}
}

func udpPortSet(ports ...uint16) map[uint16]struct{} {
	result := make(map[uint16]struct{}, len(ports))
	for _, port := range ports {
		result[port] = struct{}{}
	}
	return result
}

func TestRelayNetherNetTCPRewritesSDPAnswer(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/join/123" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/sdp")
		w.Header().Set("Content-Length", strconv.Itoa(len(testSDPAnswer)))
		_, _ = io.WriteString(w, testSDPAnswer)
	}))
	defer backend.Close()

	front, _ := relayTestConnection(t, backend, net.IPv4(192, 0, 2, 51))
	defer front.Close()

	request := httpRequest("POST", "/v1/join/123", "application/sdp", "v=0\r\n")
	writeDone := make(chan error, 1)
	go func() {
		_, err := io.WriteString(front, request)
		writeDone <- err
	}()
	resp, err := http.ReadResponse(bufio.NewReader(front), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("ReadResponse: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("write request: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length = %q, body length = %d", resp.Header.Get("Content-Length"), len(body))
	}
	text := string(body)
	if !strings.Contains(text, "192.0.2.51 19132 typ host") || strings.Contains(text, "10.0.0.31 19132 typ host") {
		t.Fatalf("SDP candidate was not rewritten:\n%s", text)
	}
	if strings.Count(text, "typ host\r\n") != 2 {
		t.Fatalf("unexpected candidate count after rewrite:\n%s", text)
	}
}

func TestRelayNetherNetTCPLeavesJSONResponseUnchanged(t *testing.T) {
	const jsonBody = `{"name":"test","version":"1.26.71"}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(jsonBody)))
		_, _ = io.WriteString(w, jsonBody)
	}))
	defer backend.Close()

	front, _ := relayTestConnection(t, backend, net.IPv4(192, 0, 2, 51))
	defer front.Close()
	request := httpRequest("GET", "/v1/join", "application/json", "")
	if _, err := io.WriteString(front, request); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(front), &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("ReadResponse: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if string(body) != jsonBody {
		t.Fatalf("JSON body changed: %q, want %q", body, jsonBody)
	}
}

func relayTestConnection(t *testing.T, backend *httptest.Server, localIPv4 net.IP) (net.Conn, net.Conn) {
	t.Helper()
	parsed, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse backend URL: %v", err)
	}
	target, err := net.DialTimeout("tcp", parsed.Host, time.Second)
	if err != nil {
		t.Fatalf("dial backend: %v", err)
	}
	front, relaySide := net.Pipe()
	go relayNetherNetTCP(relaySide, target, localIPv4, udpPortSet(19132), log.New(io.Discard, "", 0))
	t.Cleanup(func() {
		_ = front.Close()
		_ = relaySide.Close()
		_ = target.Close()
	})
	return front, relaySide
}

func httpRequest(method, path, contentType, body string) string {
	header := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: 127.0.0.1:19132\r\nConnection: close\r\n", method, path)
	if contentType != "" {
		header += "Content-Type: " + contentType + "\r\n"
	}
	if body != "" {
		header += "Content-Length: " + strconv.Itoa(len(body)) + "\r\n"
	}
	return header + "\r\n" + body
}

func TestServerNetherNetSDPRewrite(t *testing.T) {
	if !supportsIPv6(t) {
		return
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/sdp")
		w.Header().Set("Content-Length", strconv.Itoa(len(testSDPAnswer)))
		_, _ = io.WriteString(w, testSDPAnswer)
	}))
	defer backend.Close()
	parsed, _ := url.Parse(backend.URL)
	_, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("parse backend host: %v", err)
	}
	port, _ := strconv.Atoi(portText)

	serverPort, err := freeIPv6Port()
	if err != nil {
		t.Fatalf("free IPv6 port: %v", err)
	}
	for serverPort == port {
		serverPort, _ = freeIPv6Port()
	}
	cfg := &config.ServerConfig{
		ServerPort:   serverPort,
		ShowPassword: true,
		Forwards: []config.Forward{{
			Name:         "Minecraft",
			TCPPorts:     []int{port},
			UDPPorts:     []int{port, 19132},
			OverrideType: config.OverrideTypeMinecraft,
		}},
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

	t.Run("NetherNet request rewrites SDP", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		localIPv4 := net.IPv4(192, 0, 2, 51)
		if err := protocol.WriteNetherNetTCPRequest(conn, uint16(port), localIPv4); err != nil {
			t.Fatalf("WriteNetherNetTCPRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK {
			t.Fatalf("NetherNet handshake status=%d payload=%q err=%v", status, payload, err)
		}
		if _, err := io.WriteString(conn, httpRequest("POST", "/v1/join/123", "application/sdp", "v=0\r\n")); err != nil {
			t.Fatalf("write HTTP request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(body), "192.0.2.51 19132 typ host") ||
			strings.Contains(string(body), "10.0.0.31 19132 typ host") {
			t.Fatalf("SDP candidate was not rewritten:\n%s", body)
		}
	})

	t.Run("legacy KindTCP is forwarded unchanged", func(t *testing.T) {
		conn := dialServer(t, address)
		defer conn.Close()
		if err := protocol.WriteRequest(conn, protocol.KindTCP, uint16(port)); err != nil {
			t.Fatalf("WriteRequest: %v", err)
		}
		status, payload, err := protocol.ReadResponse(conn)
		if err != nil || status != protocol.StatusOK {
			t.Fatalf("raw TCP handshake status=%d payload=%q err=%v", status, payload, err)
		}
		if _, err := io.WriteString(conn, httpRequest("POST", "/v1/join/123", "application/sdp", "v=0\r\n")); err != nil {
			t.Fatalf("write HTTP request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != testSDPAnswer {
			t.Fatalf("legacy TCP response changed:\n%s", body)
		}
	})
}
