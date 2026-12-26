package server

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/protocol"
)

//go:embed web/dashboard.html
var dashboardHTML string

type statusCounts struct {
	Heartbeat int `json:"heartbeat"`
	UDP       int `json:"udp"`
	TCP       int `json:"tcp"`
	Total     int `json:"total"`
}

type statusForward struct {
	Name       string            `json:"name"`
	TCPPorts   []int             `json:"tcpPorts"`
	UDPPorts   []int             `json:"udpPorts"`
	TCPTargets map[string]string `json:"tcpTargets"`
	UDPTargets map[string]string `json:"udpTargets"`
}

type statusConnection struct {
	Kind            string   `json:"kind"`
	Remote          string   `json:"remote"`
	Port            uint16   `json:"port,omitempty"`
	Target          string   `json:"target,omitempty"`
	StartedAt       string   `json:"startedAt"`
	LastActivityAt  string   `json:"lastActivityAt,omitempty"`
	DurationSeconds int64    `json:"durationSeconds"`
	Heartbeats      uint64   `json:"heartbeats,omitempty"`
	LastRTTMs       *float64 `json:"lastRttMs,omitempty"`
	AverageRTTMs    *float64 `json:"averageRttMs,omitempty"`
}

type statusClient struct {
	Address         string             `json:"address"`
	ClientVersion   string             `json:"clientVersion,omitempty"`
	LastRTTMs       *float64           `json:"lastRttMs,omitempty"`
	AverageRTTMs    *float64           `json:"averageRttMs,omitempty"`
	Heartbeats      uint64             `json:"heartbeats"`
	LastHeartbeatAt string             `json:"lastHeartbeatAt,omitempty"`
	Connections     []statusConnection `json:"connections"`
}

type statusResponse struct {
	Time          string             `json:"time"`
	StartedAt     string             `json:"startedAt"`
	UptimeSeconds int64              `json:"uptimeSeconds"`
	ServerPort    int                `json:"serverPort"`
	WebListen     string             `json:"webListen,omitempty"`
	ServerVersion string             `json:"serverVersion"`
	Forwards      []statusForward    `json:"forwards"`
	Counts        statusCounts       `json:"counts"`
	UniqueClients int                `json:"uniqueClients"`
	Connections   []statusConnection `json:"connections"`
	Clients       []statusClient     `json:"clients"`
}

func (s *Server) startWeb() (func(), error) {
	if s.cfg.WebListen == "" {
		return func() {}, nil
	}
	listener, err := net.Listen("tcp", s.cfg.WebListen)
	if err != nil {
		return nil, fmt.Errorf("listen web %s: %w", s.cfg.WebListen, err)
	}

	httpServer := &http.Server{
		Handler:           s.webHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() {
		if err := httpServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Printf("web server error: %v", err)
		}
	}()
	s.logger.Printf("web dashboard listening on http://%s/", listener.Addr())
	return func() { _ = httpServer.Close() }, nil
}

func (s *Server) webHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleDashboard)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/broadcast", s.handleBroadcast)
	return mux
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write([]byte(dashboardHTML))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	payload, err := json.Marshal(s.status())
	if err != nil {
		http.Error(w, "failed to build status", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(payload)
}

func (s *Server) status() statusResponse {
	now := time.Now()

	// Snapshot config-derived data outside the connection mutex.
	forwards := make([]statusForward, 0, len(s.cfg.Forwards))
	for _, forward := range s.cfg.Forwards {
		tcpPorts := append([]int(nil), forward.TCPPorts...)
		udpPorts := append([]int(nil), forward.UDPPorts...)
		if tcpPorts == nil {
			tcpPorts = []int{}
		}
		if udpPorts == nil {
			udpPorts = []int{}
		}
		tcpTargets := make(map[string]string, len(tcpPorts))
		for _, port := range tcpPorts {
			tcpTargets[strconv.Itoa(port)] = s.cfg.TCPTarget(uint16(port))
		}
		udpTargets := make(map[string]string, len(udpPorts))
		for _, port := range udpPorts {
			udpTargets[strconv.Itoa(port)] = s.cfg.UDPTarget(uint16(port))
		}
		forwards = append(forwards, statusForward{
			Name:       forward.Name,
			TCPPorts:   tcpPorts,
			UDPPorts:   udpPorts,
			TCPTargets: tcpTargets,
			UDPTargets: udpTargets,
		})
	}

	s.mu.Lock()
	startTime := s.startTime
	states := make([]connectionState, 0, len(s.conns))
	for _, state := range s.conns {
		states = append(states, *state)
	}
	clientVersions := make(map[string]string, len(s.clientVersions))
	for host, version := range s.clientVersions {
		clientVersions[host] = version
	}
	s.mu.Unlock()

	var counts statusCounts
	clientsByAddress := make(map[string]*statusClient)
	lastHeartbeat := make(map[string]time.Time)
	lastHeartbeatReport := make(map[string]time.Time)
	connections := make([]statusConnection, 0, len(states))
	for _, state := range states {
		var kind string
		switch state.kind {
		case protocol.KindPing, protocol.KindHeartbeat:
			kind = "heartbeat"
			counts.Heartbeat++
		case protocol.KindUDP:
			kind = "udp"
			counts.UDP++
		case protocol.KindTCP, protocol.KindNetherNetTCP:
			kind = "tcp"
			counts.TCP++
		default:
			// Config and pre-handshake connections are short lived and not
			// useful on the dashboard.
			continue
		}

		host := state.remote
		if parsedHost, _, err := net.SplitHostPort(state.remote); err == nil {
			host = parsedHost
		}

		connection := statusConnection{
			Kind:            kind,
			Remote:          state.remote,
			Port:            state.port,
			Target:          state.target,
			StartedAt:       state.started.Format(time.RFC3339),
			DurationSeconds: int64(now.Sub(state.started).Seconds()),
			Heartbeats:      state.heartbeats,
		}
		if !state.lastActivity.IsZero() {
			connection.LastActivityAt = state.lastActivity.Format(time.RFC3339)
		}
		if kind == "heartbeat" && state.rttReported {
			last := rttMillis(state.rttLast)
			average := rttMillis(state.rttAverage)
			connection.LastRTTMs = &last
			connection.AverageRTTMs = &average
		}
		connections = append(connections, connection)

		client := clientsByAddress[host]
		if client == nil {
			client = &statusClient{
				Address:       host,
				ClientVersion: clientVersions[host],
				Connections:   make([]statusConnection, 0),
			}
			clientsByAddress[host] = client
		}
		client.Connections = append(client.Connections, connection)
		if kind == "heartbeat" {
			client.Heartbeats += state.heartbeats
			if previous, ok := lastHeartbeat[host]; !ok || state.lastActivity.After(previous) {
				lastHeartbeat[host] = state.lastActivity
				client.LastHeartbeatAt = state.lastActivity.Format(time.RFC3339)
			}
			if state.rttReported {
				if previous, ok := lastHeartbeatReport[host]; !ok || state.lastActivity.After(previous) {
					lastHeartbeatReport[host] = state.lastActivity
					last := rttMillis(state.rttLast)
					average := rttMillis(state.rttAverage)
					client.LastRTTMs = &last
					client.AverageRTTMs = &average
				}
			}
		}
	}
	counts.Total = counts.Heartbeat + counts.UDP + counts.TCP
	sortConnections := func(items []statusConnection) {
		sort.Slice(items, func(i, j int) bool {
			if items[i].StartedAt != items[j].StartedAt {
				return items[i].StartedAt < items[j].StartedAt
			}
			if items[i].Remote != items[j].Remote {
				return items[i].Remote < items[j].Remote
			}
			return items[i].Kind < items[j].Kind
		})
	}
	sortConnections(connections)
	clients := make([]statusClient, 0, len(clientsByAddress))
	for _, client := range clientsByAddress {
		sortConnections(client.Connections)
		clients = append(clients, *client)
	}
	sort.Slice(clients, func(i, j int) bool {
		return clients[i].Address < clients[j].Address
	})

	startedAt := ""
	var uptime int64
	if !startTime.IsZero() {
		startedAt = startTime.Format(time.RFC3339)
		uptime = int64(now.Sub(startTime).Seconds())
	}
	return statusResponse{
		Time:          now.Format(time.RFC3339),
		StartedAt:     startedAt,
		UptimeSeconds: uptime,
		ServerPort:    s.cfg.ServerPort,
		WebListen:     s.cfg.WebListen,
		ServerVersion: buildinfo.Version,
		Forwards:      forwards,
		Counts:        counts,
		UniqueClients: len(clients),
		Connections:   connections,
		Clients:       clients,
	}
}

func rttMillis(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}
