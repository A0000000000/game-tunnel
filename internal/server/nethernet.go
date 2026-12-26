package server

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
)

const maxNetherNetHTTPBody = 4 << 20

// validNetherNetClientIPv4 reports whether ip can be used as the local
// NetherNet UDP endpoint advertised back to a Minecraft client. Clients
// reject loopback candidates, so loopback must never be rewritten into an SDP
// answer.
func validNetherNetClientIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return !ip4.IsLoopback() && !ip4.IsUnspecified() && !ip4.IsMulticast() && !ip4.IsLinkLocalUnicast()
}

// relayNetherNetTCP proxies the plain HTTP signaling stream that clients send
// to Bedrock's NetherNet TCP port. It modifies only successful SDP answers:
// all UDP ICE candidate addresses are replaced by the client's local IPv4
// address; each candidate keeps its original (configured UDP) port. The SDP
// identity attributes and DTLS fingerprints are left untouched, and no WebRTC
// traffic is decrypted.
func relayNetherNetTCP(client, target net.Conn, localIPv4 net.IP, allowedUDPPorts map[uint16]struct{}, logger *log.Logger) {
	defer client.Close()
	defer target.Close()
	if logger == nil {
		logger = log.Default()
	}

	clientReader := bufio.NewReader(client)
	targetReader := bufio.NewReader(target)
	for {
		req, err := http.ReadRequest(clientReader)
		if err != nil {
			return
		}
		if err := req.Write(target); err != nil {
			_ = req.Body.Close()
			return
		}
		_ = req.Body.Close()

		resp, err := http.ReadResponse(targetReader, req)
		if err != nil {
			return
		}
		if isSDPResponse(resp) {
			body, err := readLimitedBody(resp.Body)
			if err != nil {
				_ = resp.Body.Close()
				logger.Printf("NetherNet SDP response from %s is too large or unreadable: %v", client.RemoteAddr(), err)
				return
			}
			_ = resp.Body.Close()
			rewritten, count := rewriteSDPCandidates(body, localIPv4, allowedUDPPorts)
			if count == 0 {
				logger.Printf("NetherNet SDP answer for %s contains no UDP ICE candidates; passing it through unchanged", client.RemoteAddr())
			} else {
				logger.Printf("NetherNet SDP answer for %s: rewrote %d UDP ICE candidate(s) to %s (ports preserved)", client.RemoteAddr(), count, localIPv4)
			}
			resp.Body = io.NopCloser(bytes.NewReader(rewritten))
			resp.ContentLength = int64(len(rewritten))
			resp.TransferEncoding = nil
			resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
			resp.Header.Del("Content-MD5")
		}
		if err := resp.Write(client); err != nil {
			_ = resp.Body.Close()
			return
		}
		_ = resp.Body.Close()
		if req.Close || resp.Close {
			return
		}
	}
}

func isSDPResponse(resp *http.Response) bool {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && strings.EqualFold(mediaType, "application/sdp")
}

func readLimitedBody(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxNetherNetHTTPBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxNetherNetHTTPBody {
		return nil, errors.New("body exceeds size limit")
	}
	return data, nil
}

// rewriteSDPCandidates replaces the address field of every UDP a=candidate
// whose port is in allowedUDPPorts. Other SDP lines (including a=identity and
// a=fingerprint) remain byte-for-byte unchanged. CRLF line endings are
// preserved.
func rewriteSDPCandidates(body []byte, localIPv4 net.IP, allowedUDPPorts map[uint16]struct{}) ([]byte, int) {
	ip4 := localIPv4.To4()
	if ip4 == nil || len(allowedUDPPorts) == 0 {
		return body, 0
	}

	lines := strings.Split(string(body), "\n")
	rewritten := 0
	for i, raw := range lines {
		line := raw
		ending := ""
		if strings.HasSuffix(line, "\r") {
			line = strings.TrimSuffix(line, "\r")
			ending = "\r"
		}
		if strings.HasPrefix(line, "c=IN ") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				if ip := net.ParseIP(fields[2]); ip != nil && !ip.IsUnspecified() {
					lines[i] = "c=IN IP4 " + ip4.String() + ending
				}
			}
			continue
		}
		if !strings.HasPrefix(line, "a=candidate:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "a=candidate:"))
		if len(fields) < 8 || !strings.EqualFold(fields[2], "udp") || !strings.EqualFold(fields[6], "typ") {
			continue
		}
		if net.ParseIP(fields[4]) == nil {
			continue
		}
		candidatePort, err := strconv.ParseUint(fields[5], 10, 16)
		if err != nil {
			continue
		}
		if _, allowed := allowedUDPPorts[uint16(candidatePort)]; !allowed {
			continue
		}
		fields[4] = ip4.String()
		fields[5] = strconv.FormatUint(candidatePort, 10)
		for i := 8; i+1 < len(fields); i++ {
			switch strings.ToLower(fields[i]) {
			case "raddr":
				fields[i+1] = ip4.String()
			case "rport":
				fields[i+1] = strconv.FormatUint(candidatePort, 10)
			}
		}
		lines[i] = "a=candidate:" + strings.Join(fields, " ") + ending
		rewritten++
	}
	if rewritten == 0 {
		return body, 0
	}
	return []byte(strings.Join(lines, "\n")), rewritten
}
