// Package protocol defines the framing used between the client and server.
//
// A connection starts with one 8-byte request:
//
//	magic "GTUN" | version (1 byte) | kind (1 byte) | port (2 bytes, big endian)
//
// The server answers with a response:
//
//	status (1 byte) | payload length (4 bytes, big endian) | payload
//
// For a config request the payload is JSON. For UDP and TCP forwards the
// payload is an error message when status is non-zero and empty on success.
// A ping request has no port and is answered with an empty OK response.
// A heartbeat request has no port and carries an 8-byte RTT report payload
// before its empty OK response; one connection may carry many heartbeats.
// A NetherNet TCP request has no extra request payload at the protocol layer,
// but carries the client's 4-byte local IPv4 address before the response.
// A hello request has no port and carries a length-prefixed client version
// string; its OK response payload is the server version string.
// After a successful UDP handshake both directions carry length-prefixed
// datagrams. After a successful TCP handshake the connection becomes a raw
// byte stream.
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	// Version is the protocol version placed in every request header.
	Version = 1
	// RequestSize is the fixed size of a request header.
	RequestSize = 8
	// MaxResponseSize bounds a response payload so a peer cannot force an
	// unbounded allocation.
	MaxResponseSize = 1 << 20
	// MaxDatagramSize is the largest UDP payload that can be framed.
	MaxDatagramSize = 65535

	magic = "GTUN"
)

// Kind identifies the purpose of a tunnel connection.
type Kind uint8

const (
	// KindConfig requests the client-facing forward list.
	KindConfig Kind = 1
	// KindUDP carries datagrams for one local UDP flow.
	KindUDP Kind = 2
	// KindTCP carries one proxied TCP stream.
	KindTCP Kind = 3
	// KindPing sends a heartbeat to the server and measures round-trip time.
	// It is the legacy heartbeat without an RTT report; one connection may
	// carry multiple pings.
	KindPing Kind = 4
	// KindHeartbeat sends a heartbeat plus the client's most recent measured
	// RTT values. One connection may carry multiple heartbeats.
	KindHeartbeat Kind = 5
	// KindNetherNetTCP carries one Bedrock NetherNet HTTP signaling stream.
	// After the request header, the client sends its local IPv4 address; the
	// server uses it when rewriting SDP candidates in the HTTP response.
	KindNetherNetTCP Kind = 6
	// KindHello exchanges the overall client and server versions.
	KindHello Kind = 7
	// KindConfigClientVersion is a config request carrying the client's
	// overall version immediately after the request header. The legacy
	// KindConfig request has no version and is treated as 0.1.0.
	KindConfigClientVersion Kind = 8
)

// String returns a human-readable name for the kind.
func (k Kind) String() string {
	switch k {
	case KindConfig:
		return "config"
	case KindUDP:
		return "udp"
	case KindTCP:
		return "tcp"
	case KindPing:
		return "ping"
	case KindHeartbeat:
		return "heartbeat"
	case KindNetherNetTCP:
		return "nethernet-tcp"
	case KindHello:
		return "hello"
	case KindConfigClientVersion:
		return "config-versioned"
	default:
		return fmt.Sprintf("kind(%d)", k)
	}
}

// Request is the fixed header that opens every tunnel connection.
type Request struct {
	Kind Kind
	Port uint16
}

// Response status values.
const (
	StatusOK    byte = 0
	StatusError byte = 1
)

// WriteRequest writes a request header to w.
func WriteRequest(w io.Writer, kind Kind, port uint16) error {
	if kind < KindConfig || kind > KindConfigClientVersion {
		return fmt.Errorf("invalid request kind %d", kind)
	}
	switch kind {
	case KindConfig, KindPing, KindHeartbeat, KindHello, KindConfigClientVersion:
		if port != 0 {
			return errors.New("request must use port 0")
		}
	default:
		if port == 0 {
			return errors.New("forward request must use a non-zero port")
		}
	}

	var buf [RequestSize]byte
	copy(buf[0:4], magic)
	buf[4] = Version
	buf[5] = byte(kind)
	binary.BigEndian.PutUint16(buf[6:8], port)
	return writeAll(w, buf[:])
}

// ReadRequest reads and validates a request header from r.
func ReadRequest(r io.Reader) (Request, error) {
	var buf [RequestSize]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return Request{}, err
	}
	if string(buf[0:4]) != magic {
		return Request{}, errors.New("invalid protocol magic")
	}
	if buf[4] != Version {
		return Request{}, fmt.Errorf("unsupported protocol version %d", buf[4])
	}
	kind := Kind(buf[5])
	port := binary.BigEndian.Uint16(buf[6:8])
	if kind < KindConfig || kind > KindConfigClientVersion {
		return Request{}, fmt.Errorf("unknown request kind %d", kind)
	}
	switch kind {
	case KindConfig, KindPing, KindHeartbeat, KindHello, KindConfigClientVersion:
		if port != 0 {
			return Request{}, errors.New("request has a non-zero port")
		}
	default:
		if port == 0 {
			return Request{}, errors.New("forward request has a zero port")
		}
	}
	return Request{Kind: kind, Port: port}, nil
}

// HeartbeatReportSize is the payload size carried by a KindHeartbeat request.
const HeartbeatReportSize = 8

// HeartbeatReport carries the client's most recent RTT measurements. Requests
// for a heartbeat report the values from the previous heartbeat, since the
// current RTT cannot be known until its response has arrived.
type HeartbeatReport struct {
	LastRTT    time.Duration
	AverageRTT time.Duration
}

// WriteHeartbeatRequest writes a heartbeat request followed by report payload.
func WriteHeartbeatRequest(w io.Writer, report HeartbeatReport) error {
	if err := WriteRequest(w, KindHeartbeat, 0); err != nil {
		return err
	}
	var payload [HeartbeatReportSize]byte
	binary.BigEndian.PutUint32(payload[0:4], durationMicros(report.LastRTT))
	binary.BigEndian.PutUint32(payload[4:8], durationMicros(report.AverageRTT))
	return writeAll(w, payload[:])
}

// ReadHeartbeatReport reads the payload of a KindHeartbeat request.
func ReadHeartbeatReport(r io.Reader) (HeartbeatReport, error) {
	var payload [HeartbeatReportSize]byte
	if _, err := io.ReadFull(r, payload[:]); err != nil {
		return HeartbeatReport{}, err
	}
	return HeartbeatReport{
		LastRTT:    time.Duration(binary.BigEndian.Uint32(payload[0:4])) * time.Microsecond,
		AverageRTT: time.Duration(binary.BigEndian.Uint32(payload[4:8])) * time.Microsecond,
	}, nil
}

func durationMicros(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	micros := int64(d / time.Microsecond)
	if micros > int64(^uint32(0)) {
		return ^uint32(0)
	}
	return uint32(micros)
}

// NetherNetIPv4Size is the number of bytes a NetherNet TCP request uses for
// the client's local IPv4 address.
const NetherNetIPv4Size = 4

// WriteNetherNetTCPRequest writes a NetherNet TCP request header followed by
// the client's local IPv4 address. The IPv4 address is always four bytes in
// network order.
func WriteNetherNetTCPRequest(w io.Writer, port uint16, ip net.IP) error {
	if err := WriteRequest(w, KindNetherNetTCP, port); err != nil {
		return err
	}
	return WriteNetherNetIPv4(w, ip)
}

// WriteNetherNetIPv4 writes the four-byte local IPv4 address carried after a
// KindNetherNetTCP request header.
func WriteNetherNetIPv4(w io.Writer, ip net.IP) error {
	ip4 := ip.To4()
	if ip4 == nil {
		return fmt.Errorf("nethernet local address %q is not IPv4", ip)
	}
	return writeAll(w, ip4)
}

// ReadNetherNetTCPIPv4 reads the local IPv4 address that follows a NetherNet
// TCP request header.
func ReadNetherNetTCPIPv4(r io.Reader) (net.IP, error) {
	var buf [NetherNetIPv4Size]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return nil, err
	}
	ip := net.IPv4(buf[0], buf[1], buf[2], buf[3])
	if ip.Equal(net.IPv4zero) {
		return nil, errors.New("nethernet local IPv4 address is unspecified")
	}
	return ip, nil
}

// MaxVersionLength bounds the client version string carried by a hello
// request.
const MaxVersionLength = 128

// WriteHelloRequest writes a hello request with the client's overall version.
func WriteHelloRequest(w io.Writer, clientVersion string) error {
	if err := WriteRequest(w, KindHello, 0); err != nil {
		return err
	}
	return writeClientVersion(w, clientVersion)
}

// WriteConfigRequest writes a config request carrying the client's overall
// version.
func WriteConfigRequest(w io.Writer, clientVersion string) error {
	if err := WriteRequest(w, KindConfigClientVersion, 0); err != nil {
		return err
	}
	return writeClientVersion(w, clientVersion)
}

func writeClientVersion(w io.Writer, clientVersion string) error {
	if clientVersion == "" || len(clientVersion) > MaxVersionLength {
		return fmt.Errorf("client version must contain 1..%d bytes", MaxVersionLength)
	}
	var size [2]byte
	binary.BigEndian.PutUint16(size[:], uint16(len(clientVersion)))
	if err := writeAll(w, size[:]); err != nil {
		return err
	}
	return writeAll(w, []byte(clientVersion))
}

// ReadClientVersion reads the length-prefixed client version that follows a
// hello or versioned-config request header.
func ReadClientVersion(r io.Reader) (string, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return "", err
	}
	length := int(binary.BigEndian.Uint16(size[:]))
	if length == 0 || length > MaxVersionLength {
		return "", fmt.Errorf("client version length %d is outside 1..%d", length, MaxVersionLength)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return "", err
	}
	return string(payload), nil
}

// ReadHelloClientVersion is kept as an alias for callers that specifically
// read a hello request.
func ReadHelloClientVersion(r io.Reader) (string, error) {
	return ReadClientVersion(r)
}

// WriteResponse writes a response header and its payload to w.
func WriteResponse(w io.Writer, status byte, payload []byte) error {
	if status != StatusOK && status != StatusError {
		return fmt.Errorf("invalid response status %d", status)
	}
	if len(payload) > MaxResponseSize {
		return fmt.Errorf("response payload too large: %d", len(payload))
	}

	var header [5]byte
	header[0] = status
	binary.BigEndian.PutUint32(header[1:5], uint32(len(payload)))
	if err := writeAll(w, header[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	return writeAll(w, payload)
}

// ReadResponse reads a response header and its payload from r.
func ReadResponse(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	status := header[0]
	if status != StatusOK && status != StatusError {
		return 0, nil, fmt.Errorf("invalid response status %d", status)
	}
	length := binary.BigEndian.Uint32(header[1:5])
	if length > MaxResponseSize {
		return 0, nil, fmt.Errorf("response payload too large: %d", length)
	}
	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return status, payload, nil
}

// WriteFrame writes one length-prefixed UDP datagram.
func WriteFrame(w io.Writer, payload []byte) error {
	if len(payload) > MaxDatagramSize {
		return fmt.Errorf("datagram too large: %d", len(payload))
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if err := writeAll(w, header[:]); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	return writeAll(w, payload)
}

// ReadFrame reads one length-prefixed UDP datagram.
func ReadFrame(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length > MaxDatagramSize {
		return nil, fmt.Errorf("datagram too large: %d", length)
	}
	payload := make([]byte, int(length))
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, err
		}
	}
	return payload, nil
}

func writeAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
