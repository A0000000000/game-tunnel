// Package config contains the server configuration types and validation.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/maoyanluo/game-tunnel/internal/buildinfo"
	"github.com/maoyanluo/game-tunnel/internal/versionutil"
)

// Client-facing password states used when the real password is hidden.
const (
	// PasswordPresent says a password is configured, without sending it.
	PasswordPresent = "有"
	// PasswordAbsent says no password is configured.
	PasswordAbsent = "无"
)

// Forward describes one game service that the client exposes locally.
type Forward struct {
	Name     string `json:"name"`
	TCPPorts []int  `json:"tcpPorts"`
	UDPPorts []int  `json:"udpPorts"`
	Password string `json:"password,omitempty"`
	// OverrideType selects a protocol-aware forwarding behavior. Empty means
	// the original raw TCP/UDP relay. Known override types are handled by
	// IsSupportedOverrideType; "minecraft" is currently the only one.
	OverrideType string `json:"overrideType,omitempty"`
	// MinClientVersion is the oldest client version allowed to receive this
	// forward. Empty is treated as 0.1.0 for compatibility with older server
	// configurations. Minecraft override forwards normally require 0.4.0.
	MinClientVersion string `json:"minClientVersion,omitempty"`
}

const (
	// OverrideTypeMinecraft enables the Minecraft Bedrock NetherNet path.
	// It requires one TCP signaling port and at least one UDP gameplay port
	// that includes the TCP port. The server rewrites SDP answers to the
	// client's local IPv4 and preserves each candidate's UDP port; the client
	// binds those UDP ports on the local IPv4.
	OverrideTypeMinecraft = "minecraft"
)

// IsSupportedOverrideType reports whether this build knows the named
// protocol-aware forwarding behavior.
func IsSupportedOverrideType(overrideType string) bool {
	return overrideType == "" || overrideType == OverrideTypeMinecraft
}

// IsMinecraftOverride reports whether this forward uses the Minecraft
// Bedrock override.
func (f Forward) IsMinecraftOverride() bool {
	return f.OverrideType == OverrideTypeMinecraft
}

// MinimumClientVersion returns the effective minimum client version.
func (f Forward) MinimumClientVersion() string {
	if f.MinClientVersion == "" {
		return buildinfo.DefaultClientVersion
	}
	return f.MinClientVersion
}

// ServerConfig is the contents of the server configuration file.
type ServerConfig struct {
	ServerPort   int    `json:"serverPort"`
	WebListen    string `json:"webListen,omitempty"`
	ShowPassword bool   `json:"showPassword"`
	// TCPTargets and UDPTargets map a configured listening port to an IP:port
	// target. Ports without an entry keep the legacy default of
	// 127.0.0.1:<same port>. These fields are server-side only and are never
	// included in ClientView.
	TCPTargets map[string]string `json:"tcpTargets,omitempty"`
	UDPTargets map[string]string `json:"udpTargets,omitempty"`
	Forwards   []Forward         `json:"forwards"`
}

// ClientConfig is the subset of the configuration sent to clients.
type ClientConfig struct {
	ServerVersion string    `json:"serverVersion,omitempty"`
	Forwards      []Forward `json:"forwards"`
}

// Load reads, parses, and validates a server configuration file.
func Load(path string) (*ServerConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var cfg ServerConfig
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &cfg, nil
}

// Validate checks the server configuration.
func (c *ServerConfig) Validate() error {
	if c == nil {
		return errors.New("nil config")
	}
	if c.ServerPort < 1 || c.ServerPort > 65535 {
		return fmt.Errorf("serverPort must be between 1 and 65535, got %d", c.ServerPort)
	}
	if err := ValidateForwards(c.Forwards); err != nil {
		return err
	}
	if err := validateTargets("tcp", c.TCPTargets, c.AllowedTCP()); err != nil {
		return err
	}
	if err := validateTargets("udp", c.UDPTargets, c.AllowedUDP()); err != nil {
		return err
	}
	if c.WebListen != "" {
		_, portText, err := net.SplitHostPort(c.WebListen)
		if err != nil {
			return fmt.Errorf("webListen must be in host:port form: %w", err)
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("webListen port %q is outside 1..65535", portText)
		}
		if port == c.ServerPort {
			return fmt.Errorf("webListen port %d conflicts with serverPort", port)
		}
	}
	for _, forward := range c.Forwards {
		for _, port := range forward.TCPPorts {
			if port == c.ServerPort {
				return fmt.Errorf("TCP forward port %d conflicts with serverPort", port)
			}
		}
	}
	return nil
}

// TCPTarget returns the target for a configured TCP listening port.
func (c *ServerConfig) TCPTarget(port uint16) string {
	return targetFor(c.TCPTargets, port)
}

// UDPTarget returns the target for a configured UDP listening port.
func (c *ServerConfig) UDPTarget(port uint16) string {
	return targetFor(c.UDPTargets, port)
}

func targetFor(targets map[string]string, port uint16) string {
	if target := targets[strconv.Itoa(int(port))]; target != "" {
		return target
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))
}

func validateTargets(kind string, targets map[string]string, allowed map[uint16]struct{}) error {
	for portText, target := range targets {
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("%s target port %q is outside 1..65535", kind, portText)
		}
		if strconv.Itoa(port) != portText {
			return fmt.Errorf("%s target port key %q must be written without leading zeros or signs", kind, portText)
		}
		if _, ok := allowed[uint16(port)]; !ok {
			return fmt.Errorf("%s target port %d is not configured in forwards", kind, port)
		}
		host, targetPortText, err := net.SplitHostPort(target)
		if err != nil {
			return fmt.Errorf("%s target for port %d must be in ip:port form: %w", kind, port, err)
		}
		if net.ParseIP(host) == nil {
			return fmt.Errorf("%s target for port %d must use an IP address: %q", kind, port, target)
		}
		targetPort, err := strconv.Atoi(targetPortText)
		if err != nil || targetPort < 1 || targetPort > 65535 {
			return fmt.Errorf("%s target for port %d has invalid target port %q", kind, port, targetPortText)
		}
	}
	return nil
}

// ValidateForwards validates a client-facing forward list.
func ValidateForwards(forwards []Forward) error {
	seenTCP := make(map[int]string)
	seenUDP := make(map[int]string)
	for i := range forwards {
		forward := &forwards[i]
		if strings.TrimSpace(forward.Name) == "" {
			return fmt.Errorf("forward %d has an empty name", i+1)
		}
		for _, port := range forward.TCPPorts {
			if err := validatePort(port); err != nil {
				return fmt.Errorf("forward %q tcpPorts: %w", forward.Name, err)
			}
			if previous, exists := seenTCP[port]; exists {
				return fmt.Errorf("TCP port %d is listed in both %q and %q", port, previous, forward.Name)
			}
			seenTCP[port] = forward.Name
		}
		for _, port := range forward.UDPPorts {
			if err := validatePort(port); err != nil {
				return fmt.Errorf("forward %q udpPorts: %w", forward.Name, err)
			}
			if previous, exists := seenUDP[port]; exists {
				return fmt.Errorf("UDP port %d is listed in both %q and %q", port, previous, forward.Name)
			}
			seenUDP[port] = forward.Name
		}
		if !IsSupportedOverrideType(forward.OverrideType) {
			return fmt.Errorf("forward %q has unsupported overrideType %q", forward.Name, forward.OverrideType)
		}
		if forward.MinClientVersion != "" && !versionutil.IsValid(forward.MinClientVersion) {
			return fmt.Errorf("forward %q has invalid minClientVersion %q (want major.minor.patch)", forward.Name, forward.MinClientVersion)
		}
		if forward.OverrideType == OverrideTypeMinecraft {
			if len(forward.TCPPorts) != 1 || len(forward.UDPPorts) == 0 {
				return fmt.Errorf("forward %q with overrideType %q must use one TCP port and at least one UDP port", forward.Name, forward.OverrideType)
			}
			hasSignalingPort := false
			for _, port := range forward.UDPPorts {
				if port == forward.TCPPorts[0] {
					hasSignalingPort = true
					break
				}
			}
			if !hasSignalingPort {
				return fmt.Errorf("forward %q with overrideType %q must include its TCP port in udpPorts", forward.Name, forward.OverrideType)
			}
		}
	}
	return nil
}

// Validate checks a forward list received from a server.
func (c *ClientConfig) Validate() error {
	if c == nil {
		return errors.New("nil client config")
	}
	return ValidateForwards(c.Forwards)
}

// ClientView builds the forward list that may be sent to clients. A configured
// password is only sent when ShowPassword is true; otherwise it is rewritten
// to PasswordPresent. A service without a password is always sent as
// PasswordAbsent.
func (c *ServerConfig) ClientView() ClientConfig {
	view := ClientConfig{Forwards: make([]Forward, 0, len(c.Forwards))}
	for _, forward := range c.Forwards {
		copyForward := Forward{
			Name:             forward.Name,
			TCPPorts:         copyPorts(forward.TCPPorts),
			UDPPorts:         copyPorts(forward.UDPPorts),
			OverrideType:     forward.OverrideType,
			MinClientVersion: forward.MinClientVersion,
		}
		switch {
		case forward.Password == "":
			copyForward.Password = PasswordAbsent
		case c.ShowPassword:
			copyForward.Password = forward.Password
		default:
			copyForward.Password = PasswordPresent
		}
		view.Forwards = append(view.Forwards, copyForward)
	}
	return view
}

// ClientViewForVersion returns only the forwards supported by clientVersion.
// An empty version denotes a historical client and is treated as 0.1.0.
func (c *ServerConfig) ClientViewForVersion(clientVersion string) (ClientConfig, error) {
	if clientVersion == "" {
		clientVersion = buildinfo.DefaultClientVersion
	}
	all := c.ClientView()
	filtered := make([]Forward, 0, len(all.Forwards))
	for i, forward := range c.Forwards {
		cmp, err := versionutil.Compare(clientVersion, forward.MinimumClientVersion())
		if err != nil {
			return ClientConfig{}, fmt.Errorf("compare client version %q with forward %q: %w", clientVersion, forward.Name, err)
		}
		if cmp >= 0 {
			filtered = append(filtered, all.Forwards[i])
		}
	}
	all.Forwards = filtered
	return all, nil
}

func copyPorts(ports []int) []int {
	copyOfPorts := make([]int, len(ports))
	copy(copyOfPorts, ports)
	return copyOfPorts
}

// AllowedTCP returns the TCP ports that may be forwarded.
func (c *ServerConfig) AllowedTCP() map[uint16]struct{} {
	ports := make(map[uint16]struct{})
	for _, forward := range c.Forwards {
		for _, port := range forward.TCPPorts {
			ports[uint16(port)] = struct{}{}
		}
	}
	return ports
}

// AllowedUDP returns the UDP ports that may be forwarded.
func (c *ServerConfig) AllowedUDP() map[uint16]struct{} {
	ports := make(map[uint16]struct{})
	for _, forward := range c.Forwards {
		for _, port := range forward.UDPPorts {
			ports[uint16(port)] = struct{}{}
		}
	}
	return ports
}

// OverrideTCPPorts maps each TCP port whose forward has an override type to
// that type. Multiple forwards may use the same override type with disjoint
// ports.
func (c *ServerConfig) OverrideTCPPorts() map[uint16]string {
	ports := make(map[uint16]string)
	for _, forward := range c.Forwards {
		if forward.OverrideType == "" {
			continue
		}
		for _, port := range forward.TCPPorts {
			ports[uint16(port)] = forward.OverrideType
		}
	}
	return ports
}

func validatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("port %d is outside 1..65535", port)
	}
	return nil
}
