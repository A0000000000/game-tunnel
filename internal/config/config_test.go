package config

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestClientViewPasswordHandling(t *testing.T) {
	cfg := &ServerConfig{
		ServerPort:   40000,
		ShowPassword: false,
		Forwards: []Forward{
			{Name: "Minecraft", TCPPorts: []int{19132}, UDPPorts: []int{19133}, Password: "secret"},
			{Name: "Other", UDPPorts: []int{10999}},
		},
	}
	view := cfg.ClientView()
	if view.Forwards[0].Password != PasswordPresent {
		t.Fatalf("hidden password = %q, want %q", view.Forwards[0].Password, PasswordPresent)
	}
	if view.Forwards[1].Password != PasswordAbsent {
		t.Fatalf("passwordless item = %q, want %q", view.Forwards[1].Password, PasswordAbsent)
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal client view: %v", err)
	}
	if bytes.Contains(payload, []byte("secret")) {
		t.Fatalf("real password is present in the client payload: %s", payload)
	}
	if len(view.Forwards[1].UDPPorts) != 1 || view.Forwards[1].UDPPorts[0] != 10999 {
		t.Fatalf("ports were not copied: %+v", view.Forwards[1])
	}

	cfg.ShowPassword = true
	view = cfg.ClientView()
	if view.Forwards[0].Password != "secret" {
		t.Fatalf("ShowPassword=true password = %q, want secret", view.Forwards[0].Password)
	}
	if view.Forwards[1].Password != PasswordAbsent {
		t.Fatalf("empty password = %q, want %q", view.Forwards[1].Password, PasswordAbsent)
	}

	// The view must not alias the server's slices.
	view.Forwards[0].UDPPorts[0] = 1
	if cfg.Forwards[0].UDPPorts[0] != 19133 {
		t.Fatal("client view aliases the server port slice")
	}
}

func TestClientViewEmptyForwardsIsAnArray(t *testing.T) {
	cfg := &ServerConfig{ServerPort: 40000}
	view := cfg.ClientView()
	if view.Forwards == nil {
		t.Fatal("empty forwards should be encoded as [] rather than null")
	}
}

func TestClientViewEmptyPortListsAreArrays(t *testing.T) {
	cfg := &ServerConfig{
		ServerPort: 40000,
		Forwards: []Forward{
			{Name: "OnlyUDP", TCPPorts: nil, UDPPorts: []int{10999}},
			{Name: "OnlyTCP", TCPPorts: []int{19132}, UDPPorts: []int{}},
		},
	}
	payload, err := json.Marshal(cfg.ClientView())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(payload, []byte("null")) {
		t.Fatalf("client config contains null port lists: %s", payload)
	}
	var decoded ClientConfig
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, forward := range decoded.Forwards {
		if forward.TCPPorts == nil || forward.UDPPorts == nil {
			t.Fatalf("port list decoded as nil: %+v", forward)
		}
	}
}

func TestValidate(t *testing.T) {
	valid := ServerConfig{
		ServerPort: 40000,
		Forwards: []Forward{
			{Name: "Minecraft", TCPPorts: []int{19132}, UDPPorts: []int{19133}},
			{Name: "Other", TCPPorts: []int{19132}},
		},
	}
	if err := valid.Validate(); err == nil {
		t.Fatal("duplicate TCP port was accepted")
	}

	valid.Forwards[1] = Forward{Name: "Other", UDPPorts: []int{19133}}
	if err := valid.Validate(); err == nil {
		t.Fatal("duplicate UDP port was accepted")
	}

	valid.Forwards[1] = Forward{Name: "Other", TCPPorts: []int{19134}, UDPPorts: []int{10999}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestMinecraftOverrideValidationAndClientView(t *testing.T) {
	cfg := ServerConfig{
		ServerPort: 40000,
		Forwards: []Forward{{
			Name:         "Minecraft",
			TCPPorts:     []int{19132},
			UDPPorts:     []int{19132},
			Password:     "secret",
			OverrideType: OverrideTypeMinecraft,
		}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid Minecraft override config rejected: %v", err)
	}
	if got := cfg.OverrideTCPPorts()[19132]; got != OverrideTypeMinecraft {
		t.Fatalf("OverrideTCPPorts[19132] = %q, want %q", got, OverrideTypeMinecraft)
	}
	cfg.Forwards[0].UDPPorts = []int{19132, 19133, 19134}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid Minecraft override UDP port range rejected: %v", err)
	}
	minecraft2 := cfg.Forwards[0]
	minecraft2.Name = "Minecraft 2"
	minecraft2.TCPPorts = []int{19135}
	minecraft2.UDPPorts = []int{19135, 19136}
	cfg.Forwards = append(cfg.Forwards, minecraft2)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("multiple Minecraft override configs rejected: %v", err)
	}
	if len(cfg.OverrideTCPPorts()) != 2 {
		t.Fatalf("OverrideTCPPorts = %v, want two Minecraft TCP ports", cfg.OverrideTCPPorts())
	}
	cfg.Forwards = cfg.Forwards[:1]
	cfg.Forwards[0].UDPPorts = []int{19132}
	view := cfg.ClientView()
	if view.Forwards[0].OverrideType != OverrideTypeMinecraft {
		t.Fatalf("ClientView did not preserve override fields: %+v", view.Forwards[0])
	}
	if view.Forwards[0].Password != PasswordPresent {
		t.Fatalf("hidden Minecraft override password = %q", view.Forwards[0].Password)
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal client view: %v", err)
	}
	if !bytes.Contains(payload, []byte(`"overrideType":"minecraft"`)) ||
		bytes.Contains(payload, []byte(`"overrideVersion"`)) {
		t.Fatalf("client view does not advertise override fields: %s", payload)
	}

	invalid := []Forward{
		{Name: "unsupported type", TCPPorts: []int{19132}, UDPPorts: []int{19132}, OverrideType: "other-game"},
		{Name: "missing udp", TCPPorts: []int{19132}, OverrideType: OverrideTypeMinecraft},
		{Name: "missing tcp", UDPPorts: []int{19132}, OverrideType: OverrideTypeMinecraft},
		{Name: "TCP port not in udpPorts", TCPPorts: []int{19132}, UDPPorts: []int{19133}, OverrideType: OverrideTypeMinecraft},
		{Name: "multiple TCP ports", TCPPorts: []int{19132, 19133}, UDPPorts: []int{19132, 19133}, OverrideType: OverrideTypeMinecraft},
	}
	for _, forward := range invalid {
		if err := ValidateForwards([]Forward{forward}); err == nil {
			t.Fatalf("invalid Minecraft override forward was accepted: %+v", forward)
		}
	}
}

func TestClientViewForVersionFiltersByMinClientVersion(t *testing.T) {
	cfg := ServerConfig{
		ShowPassword: true,
		Forwards: []Forward{
			{Name: "Palworld", UDPPorts: []int{8211}, MinClientVersion: "0.1.0"},
			{Name: "Don't Starve", UDPPorts: []int{10999}, MinClientVersion: "0.1.0"},
			{Name: "Minecraft", TCPPorts: []int{19132}, UDPPorts: []int{19132}, OverrideType: OverrideTypeMinecraft, MinClientVersion: "0.4.0"},
		},
	}
	for _, test := range []struct {
		version string
		want    []string
	}{
		{version: "", want: []string{"Palworld", "Don't Starve"}},
		{version: "0.1.0", want: []string{"Palworld", "Don't Starve"}},
		{version: "0.3.9", want: []string{"Palworld", "Don't Starve"}},
		{version: "0.4.0", want: []string{"Palworld", "Don't Starve", "Minecraft"}},
		{version: "0.10.0", want: []string{"Palworld", "Don't Starve", "Minecraft"}},
	} {
		view, err := cfg.ClientViewForVersion(test.version)
		if err != nil {
			t.Fatalf("ClientViewForVersion(%q): %v", test.version, err)
		}
		if len(view.Forwards) != len(test.want) {
			t.Fatalf("ClientViewForVersion(%q) got %d forwards, want %v", test.version, len(view.Forwards), test.want)
		}
		for i, name := range test.want {
			if view.Forwards[i].Name != name {
				t.Fatalf("ClientViewForVersion(%q) forward[%d] = %q, want %q", test.version, i, view.Forwards[i].Name, name)
			}
		}
	}
	if _, err := cfg.ClientViewForVersion("not-a-version"); err == nil {
		t.Fatal("invalid client version was accepted")
	}
	cfg.Forwards[2].MinClientVersion = "0.4"
	if err := cfg.Validate(); err == nil {
		t.Fatal("invalid minClientVersion was accepted")
	}
}

func TestValidateRejectsBadPortsAndNames(t *testing.T) {
	tests := []struct {
		name string
		cfg  ServerConfig
	}{
		{name: "server port zero", cfg: ServerConfig{ServerPort: 0}},
		{name: "server port too large", cfg: ServerConfig{ServerPort: 65536}},
		{name: "forward port zero", cfg: ServerConfig{ServerPort: 40000, Forwards: []Forward{{Name: "a", TCPPorts: []int{0}}}}},
		{name: "forward port too large", cfg: ServerConfig{ServerPort: 40000, Forwards: []Forward{{Name: "a", UDPPorts: []int{65536}}}}},
		{name: "empty name", cfg: ServerConfig{ServerPort: 40000, Forwards: []Forward{{Name: "  ", UDPPorts: []int{10999}}}}},
		{name: "tcp port equals server port", cfg: ServerConfig{ServerPort: 40000, Forwards: []Forward{{Name: "a", TCPPorts: []int{40000}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := test.cfg.Validate(); err == nil {
				t.Fatal("invalid config was accepted")
			}
		})
	}
}

func TestTargetsAndWebListenDoNotChangeClientView(t *testing.T) {
	cfg := &ServerConfig{
		ServerPort:   40000,
		WebListen:    "192.0.2.10:8090",
		ShowPassword: true,
		UDPTargets: map[string]string{
			"9000": "192.0.2.50:9000",
			"9001": "192.0.2.50:9001",
			"9002": "192.0.2.50:9002",
		},
		Forwards: []Forward{
			{Name: "Example UDP 1", UDPPorts: []int{9000}, Password: "example-password"},
			{Name: "Example UDP 2", UDPPorts: []int{9001, 9002}, Password: "example-password"},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got := cfg.UDPTarget(9000); got != "192.0.2.50:9000" {
		t.Fatalf("UDPTarget(8211) = %q", got)
	}
	if got := cfg.UDPTarget(9001); got != "192.0.2.50:9001" {
		t.Fatalf("UDPTarget(10999) = %q", got)
	}
	if got := cfg.TCPTarget(25565); got != "127.0.0.1:25565" {
		t.Fatalf("TCPTarget fallback = %q", got)
	}

	payload, err := json.Marshal(cfg.ClientView())
	if err != nil {
		t.Fatalf("marshal client view: %v", err)
	}
	want := `{"forwards":[{"name":"Example UDP 1","tcpPorts":[],"udpPorts":[9000],"password":"example-password"},{"name":"Example UDP 2","tcpPorts":[],"udpPorts":[9001,9002],"password":"example-password"}]}`
	if string(payload) != want {
		t.Fatalf("client view changed with server-side fields:\n got: %s\nwant: %s", payload, want)
	}
	if bytes.Contains(payload, []byte("192.0.2.50")) || bytes.Contains(payload, []byte("target")) || bytes.Contains(payload, []byte("webListen")) {
		t.Fatalf("client view leaked server-side fields: %s", payload)
	}
}

func TestValidateRejectsInvalidTargetsAndWebListen(t *testing.T) {
	base := func() ServerConfig {
		return ServerConfig{
			ServerPort: 40000,
			Forwards: []Forward{
				{Name: "Game", TCPPorts: []int{25565}, UDPPorts: []int{8211}},
			},
		}
	}

	tests := []struct {
		name   string
		change func(*ServerConfig)
	}{
		{name: "unconfigured UDP target port", change: func(c *ServerConfig) {
			c.UDPTargets = map[string]string{"9999": "192.0.2.50:9999"}
		}},
		{name: "UDP target port with leading zero", change: func(c *ServerConfig) {
			c.UDPTargets = map[string]string{"08211": "192.0.2.50:9000"}
		}},
		{name: "malformed UDP target", change: func(c *ServerConfig) {
			c.UDPTargets = map[string]string{"8211": "192.0.2.50"}
		}},
		{name: "UDP target is a hostname", change: func(c *ServerConfig) {
			c.UDPTargets = map[string]string{"8211": "game.local:8211"}
		}},
		{name: "UDP target zero target port", change: func(c *ServerConfig) {
			c.UDPTargets = map[string]string{"8211": "192.0.2.50:0"}
		}},
		{name: "unconfigured TCP target port", change: func(c *ServerConfig) {
			c.TCPTargets = map[string]string{"25566": "192.0.2.50:25566"}
		}},
		{name: "web listen missing port", change: func(c *ServerConfig) {
			c.WebListen = "192.0.2.10"
		}},
		{name: "web listen conflicts with server port", change: func(c *ServerConfig) {
			c.WebListen = "0.0.0.0:40000"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := base()
			test.change(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}

	cfg := base()
	cfg.TCPTargets = map[string]string{"25565": "192.0.2.50:25566"}
	cfg.UDPTargets = map[string]string{"8211": "[2001:db8::5]:8211"}
	cfg.WebListen = "192.0.2.10:8090"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid targets rejected: %v", err)
	}
}

func TestLoadRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"serverPort":40000,"showPassword":true,"forwards":[],"unknown":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("config with an unknown field was accepted")
	}
}

func TestLoadValidConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	data := `{
		"serverPort": 40000,
		"showPassword": true,
		"forwards": [
			{"name":"Minecraft","tcpPorts":[19132],"udpPorts":[19133],"password":"secret"}
		]
	}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ServerPort != 40000 || !cfg.ShowPassword || len(cfg.Forwards) != 1 || cfg.Forwards[0].Password != "secret" {
		t.Fatalf("unexpected loaded config: %+v", cfg)
	}
}

func TestLoadExampleConfig(t *testing.T) {
	cfg, err := Load("../../deploy/config.example.json")
	if err != nil {
		t.Fatalf("Load example config: %v", err)
	}
	if cfg.ServerPort != 40000 || cfg.WebListen != "127.0.0.1:8090" {
		t.Fatalf("unexpected example server settings: %+v", cfg)
	}
	if cfg.UDPTarget(9001) != "192.0.2.50:9001" {
		t.Fatalf("example UDP target 9001 = %q", cfg.UDPTarget(9001))
	}
	if cfg.UDPTarget(9000) != "192.0.2.50:9000" {
		t.Fatalf("example UDP target 9000 = %q", cfg.UDPTarget(9000))
	}
}
