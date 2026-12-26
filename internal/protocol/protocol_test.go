package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRequestRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		kind Kind
		port uint16
	}{
		{name: "config", kind: KindConfig, port: 0},
		{name: "udp", kind: KindUDP, port: 19133},
		{name: "tcp", kind: KindTCP, port: 25565},
		{name: "ping", kind: KindPing, port: 0},
		{name: "heartbeat", kind: KindHeartbeat, port: 0},
		{name: "hello", kind: KindHello, port: 0},
		{name: "nethernet-tcp", kind: KindNetherNetTCP, port: 19132},
		{name: "config-versioned", kind: KindConfigClientVersion, port: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WriteRequest(&buf, test.kind, test.port); err != nil {
				t.Fatalf("WriteRequest: %v", err)
			}
			if buf.Len() != RequestSize {
				t.Fatalf("request length = %d, want %d", buf.Len(), RequestSize)
			}
			request, err := ReadRequest(&buf)
			if err != nil {
				t.Fatalf("ReadRequest: %v", err)
			}
			if request.Kind != test.kind || request.Port != test.port {
				t.Fatalf("got %+v, want kind=%v port=%d", request, test.kind, test.port)
			}
		})
	}
}

func TestRequestRejectsMalformedHeaders(t *testing.T) {
	valid := func() []byte {
		var buf bytes.Buffer
		if err := WriteRequest(&buf, KindUDP, 19133); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	tests := []struct {
		name   string
		change func([]byte)
	}{
		{name: "bad magic", change: func(b []byte) { b[0] = 'X' }},
		{name: "bad version", change: func(b []byte) { b[4] = 99 }},
		{name: "bad kind", change: func(b []byte) { b[5] = 99 }},
		{name: "zero udp port", change: func(b []byte) { binary.BigEndian.PutUint16(b[6:8], 0) }},
		{name: "config with port", change: func(b []byte) {
			b[5] = byte(KindConfig)
			binary.BigEndian.PutUint16(b[6:8], 1234)
		}},
		{name: "ping with port", change: func(b []byte) {
			b[5] = byte(KindPing)
			binary.BigEndian.PutUint16(b[6:8], 1234)
		}},
		{name: "heartbeat with port", change: func(b []byte) {
			b[5] = byte(KindHeartbeat)
			binary.BigEndian.PutUint16(b[6:8], 1234)
		}},
		{name: "hello with port", change: func(b []byte) {
			b[5] = byte(KindHello)
			binary.BigEndian.PutUint16(b[6:8], 1234)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			header := valid()
			test.change(header)
			if _, err := ReadRequest(bytes.NewReader(header)); err == nil {
				t.Fatal("ReadRequest accepted a malformed header")
			}
		})
	}
}

func TestWriteRequestValidatesArguments(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteRequest(&buf, KindConfig, 1234); err == nil {
		t.Fatal("config request with a non-zero port was accepted")
	}
	if err := WriteRequest(&buf, KindUDP, 0); err == nil {
		t.Fatal("UDP request with a zero port was accepted")
	}
	if err := WriteRequest(&buf, KindPing, 1234); err == nil {
		t.Fatal("ping request with a non-zero port was accepted")
	}
	if err := WriteRequest(&buf, KindHeartbeat, 1234); err == nil {
		t.Fatal("heartbeat request with a non-zero port was accepted")
	}
	if err := WriteRequest(&buf, Kind(99), 1); err == nil {
		t.Fatal("unknown kind was accepted")
	}
}

func TestHeartbeatReportRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	last := 12*time.Millisecond + 345*time.Microsecond
	average := 9*time.Millisecond + 876*time.Microsecond
	if err := WriteHeartbeatRequest(&buf, HeartbeatReport{LastRTT: last, AverageRTT: average}); err != nil {
		t.Fatalf("WriteHeartbeatRequest: %v", err)
	}
	if buf.Len() != RequestSize+HeartbeatReportSize {
		t.Fatalf("heartbeat request length = %d, want %d", buf.Len(), RequestSize+HeartbeatReportSize)
	}
	request, err := ReadRequest(&buf)
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	if request.Kind != KindHeartbeat || request.Port != 0 {
		t.Fatalf("unexpected request: %+v", request)
	}
	report, err := ReadHeartbeatReport(&buf)
	if err != nil {
		t.Fatalf("ReadHeartbeatReport: %v", err)
	}
	if report.LastRTT != last || report.AverageRTT != average {
		t.Fatalf("report = %+v, want last=%v average=%v", report, last, average)
	}
}

func TestNetherNetRequestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	ip := net.IPv4(192, 168, 25, 51)
	if err := WriteNetherNetTCPRequest(&buf, 19132, ip); err != nil {
		t.Fatalf("WriteNetherNetTCPRequest: %v", err)
	}
	if buf.Len() != RequestSize+NetherNetIPv4Size {
		t.Fatalf("request length = %d, want %d", buf.Len(), RequestSize+NetherNetIPv4Size)
	}
	request, err := ReadRequest(&buf)
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	if request.Kind != KindNetherNetTCP || request.Port != 19132 {
		t.Fatalf("request = %+v, want kind=%v port=19132", request, KindNetherNetTCP)
	}
	got, err := ReadNetherNetTCPIPv4(&buf)
	if err != nil {
		t.Fatalf("ReadNetherNetTCPIPv4: %v", err)
	}
	if !got.Equal(ip) {
		t.Fatalf("address = %s, want %s", got, ip)
	}
}

func TestNetherNetRequestRejectsInvalidAddress(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteNetherNetTCPRequest(&buf, 19132, net.ParseIP("2001:db8::1")); err == nil {
		t.Fatal("IPv6 address was accepted as a local IPv4")
	}
	ip, err := ReadNetherNetTCPIPv4(bytes.NewReader([]byte{0, 0, 0, 0}))
	if err == nil || ip != nil {
		t.Fatalf("ReadNetherNetTCPIPv4 returned ip=%v err=%v for an unspecified address", ip, err)
	}
}

func TestHelloRequestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteHelloRequest(&buf, "0.4.0"); err != nil {
		t.Fatalf("WriteHelloRequest: %v", err)
	}
	request, err := ReadRequest(&buf)
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	if request.Kind != KindHello || request.Port != 0 {
		t.Fatalf("request = %+v, want hello with port 0", request)
	}
	version, err := ReadHelloClientVersion(&buf)
	if err != nil {
		t.Fatalf("ReadHelloClientVersion: %v", err)
	}
	if version != "0.4.0" {
		t.Fatalf("client version = %q, want 0.4.0", version)
	}
	if err := WriteHelloRequest(&buf, ""); err == nil {
		t.Fatal("empty hello version was accepted")
	}
	if err := WriteHelloRequest(&buf, strings.Repeat("x", MaxVersionLength+1)); err == nil {
		t.Fatal("oversized hello version was accepted")
	}
}

func TestVersionedConfigRequestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteConfigRequest(&buf, "0.4.0"); err != nil {
		t.Fatalf("WriteConfigRequest: %v", err)
	}
	request, err := ReadRequest(&buf)
	if err != nil {
		t.Fatalf("ReadRequest: %v", err)
	}
	if request.Kind != KindConfigClientVersion || request.Port != 0 {
		t.Fatalf("request = %+v, want versioned config with port 0", request)
	}
	version, err := ReadClientVersion(&buf)
	if err != nil {
		t.Fatalf("ReadClientVersion: %v", err)
	}
	if version != "0.4.0" {
		t.Fatalf("client version = %q, want 0.4.0", version)
	}
}

func TestResponseRoundTrip(t *testing.T) {
	for _, status := range []byte{StatusOK, StatusError} {
		var buf bytes.Buffer
		payload := []byte("payload")
		if err := WriteResponse(&buf, status, payload); err != nil {
			t.Fatalf("WriteResponse: %v", err)
		}
		gotStatus, gotPayload, err := ReadResponse(&buf)
		if err != nil {
			t.Fatalf("ReadResponse: %v", err)
		}
		if gotStatus != status || !bytes.Equal(gotPayload, payload) {
			t.Fatalf("got status=%d payload=%q, want status=%d payload=%q", gotStatus, gotPayload, status, payload)
		}
	}
}

func TestReadResponseRejectsOversizedPayload(t *testing.T) {
	var header [5]byte
	header[0] = StatusOK
	binary.BigEndian.PutUint32(header[1:], MaxResponseSize+1)
	if _, _, err := ReadResponse(bytes.NewReader(header[:])); err == nil {
		t.Fatal("oversized response was accepted")
	}
}

func TestFrameRoundTrip(t *testing.T) {
	payloads := [][]byte{
		[]byte("hello"),
		{},
		bytes.Repeat([]byte{0xff}, MaxDatagramSize),
	}
	for _, payload := range payloads {
		var buf bytes.Buffer
		if err := WriteFrame(&buf, payload); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
		got, err := ReadFrame(&buf)
		if err != nil {
			t.Fatalf("ReadFrame: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("roundtrip mismatch: got %d bytes, want %d", len(got), len(payload))
		}
	}
}

func TestFrameRejectsOversizedDatagram(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, make([]byte, MaxDatagramSize+1)); err == nil {
		t.Fatal("oversized datagram was accepted")
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], MaxDatagramSize+1)
	if _, err := ReadFrame(bytes.NewReader(header[:])); err == nil {
		t.Fatal("oversized incoming frame was accepted")
	}
}

func TestReadFrameEOF(t *testing.T) {
	if _, err := ReadFrame(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Fatalf("ReadFrame empty reader error = %v, want io.EOF", err)
	}
}
