// Package nodeconfig owns the durable configuration of a unified AgentMate node.
package nodeconfig

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentmate/internal/remote"
	"agentmate/internal/securestore"
)

const Schema = 1
const DefaultHookListen = "127.0.0.1:8768"
const DefaultSessionTimeout = 5 * time.Minute

type Source struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Enabled     bool   `json:"enabled"`
	Token       string `json:"token,omitempty"`
	Fingerprint string `json:"fingerprint"`
	HasToken    bool   `json:"has_token,omitempty"`
}
type Config struct {
	Schema           int      `json:"schema"`
	NodeID           string   `json:"node_id"`
	Name             string   `json:"name"`
	Sources          []Source `json:"sources"`
	Listen           string   `json:"listen"`
	HookListen       string   `json:"hook_listen"`
	RemoteListen     string   `json:"remote_listen"`
	DevicesEnabled   bool     `json:"devices_enabled"`
	BluetoothEnabled *bool    `json:"bluetooth_enabled,omitempty"`
	DevicePorts      []string `json:"device_ports"`
	SessionTimeout   string   `json:"session_timeout,omitempty"`
}

// BluetoothActive defaults to true for configurations saved before Bluetooth support.
func (c Config) BluetoothActive() bool {
	return c.BluetoothEnabled == nil || *c.BluetoothEnabled
}

// InactivityTimeout keeps configuration written before this setting compatible.
func (c Config) InactivityTimeout() (time.Duration, error) {
	if c.SessionTimeout == "" {
		return DefaultSessionTimeout, nil
	}
	timeout, err := time.ParseDuration(c.SessionTimeout)
	if err != nil {
		return 0, fmt.Errorf("invalid session timeout: %w", err)
	}
	if timeout <= 0 {
		return 0, fmt.Errorf("session timeout must be positive")
	}
	return timeout, nil
}

func DefaultPath(home string) string { return filepath.Join(home, ".agentmate", "config.json") }
func Load(path string) (Config, error) {
	var c Config
	err := securestore.Read(path, &c)
	if err == nil {
		return c, Validate(c)
	}
	if !os.IsNotExist(err) {
		return c, err
	}
	access, _, err := remote.LoadAccess(filepath.Join(filepath.Dir(path), "server.json"))
	if err != nil {
		return c, err
	}
	name, _ := os.Hostname()
	c = Config{Schema: Schema, NodeID: access.ServerID, Name: name, Sources: []Source{}, Listen: "127.0.0.1:8765", HookListen: DefaultHookListen, RemoteListen: "0.0.0.0:8766", DevicesEnabled: true, DevicePorts: []string{}}
	var legacy struct {
		ProxyID  string   `json:"proxy_id"`
		Name     string   `json:"name"`
		Servers  []Source `json:"servers"`
		Selected string   `json:"selected"`
	}
	err = securestore.Read(filepath.Join(filepath.Dir(path), "proxy.json"), &legacy)
	if err != nil && !os.IsNotExist(err) {
		return c, fmt.Errorf("read legacy configuration: %w", err)
	}
	if err == nil {
		if legacy.Name != "" {
			c.Name = legacy.Name
		}
		used := map[string]bool{"LOCAL": true}
		for i, s := range legacy.Servers {
			s.Name = strings.ToUpper(s.Name)
			if !ValidLabel(s.Name) || used[s.Name] {
				for n := i + 1; ; n++ {
					s.Name = fmt.Sprintf("NODE%03d", n)
					if !used[s.Name] {
						break
					}
				}
			}
			used[s.Name] = true
			s.Enabled = s.ID == legacy.Selected
			c.Sources = append(c.Sources, s)
		}
	}
	if err = Validate(c); err != nil {
		return c, err
	}
	return c, securestore.Write(path, c)
}

var labelPattern = regexp.MustCompile(`^[A-Z0-9_]{3,8}$`)

func ValidLabel(s string) bool { return labelPattern.MatchString(s) && s != "LOCAL" }
func Validate(c Config) error {
	if c.Schema != Schema || len(c.NodeID) != 64 || len(c.Name) > 128 || len(c.Sources) > 32 {
		return fmt.Errorf("invalid node configuration")
	}
	if _, err := c.InactivityTimeout(); err != nil {
		return err
	}
	if err := LoopbackAddress(c.HookListen); err != nil {
		return err
	}
	for _, addr := range []string{c.Listen, c.RemoteListen} {
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return fmt.Errorf("invalid listen address: %w", err)
		}
	}
	ids, names, urls := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, s := range c.Sources {
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return fmt.Errorf("source URL must be an HTTPS origin")
		}
		origin := strings.ToLower(strings.TrimRight(s.URL, "/"))
		if s.ID == "" || len(s.ID) > 64 || strings.ContainsAny(s.ID, "/\\ \r\n") || ids[s.ID] || names[s.Name] || urls[origin] || !ValidLabel(s.Name) {
			return fmt.Errorf("source IDs, names and URLs must be unique; names must contain 3–8 uppercase letters, digits or underscores and cannot be LOCAL")
		}
		if len(s.Token) != 0 && len(s.Token) != 64 {
			return fmt.Errorf("invalid source token")
		}
		if s.Fingerprint != "" {
			if _, err = remote.PinnedTLS(s.Fingerprint); err != nil {
				return err
			}
		}
		ids[s.ID] = true
		names[s.Name] = true
		urls[origin] = true
	}
	return nil
}
func LoopbackAddress(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid hook address: %w", err)
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("hook listener must use a loopback address")
	}
	return nil
}

// ExternalAccess describes whether the Web listener accepts non-loopback clients.
func ExternalAccess(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host != "localhost" && (ip == nil || !ip.IsLoopback())
}
func Redacted(c Config) Config {
	c.Sources = append([]Source{}, c.Sources...)
	c.DevicePorts = append([]string{}, c.DevicePorts...)
	if c.BluetoothEnabled != nil {
		v := *c.BluetoothEnabled
		c.BluetoothEnabled = &v
	}
	for i := range c.Sources {
		c.Sources[i].HasToken = c.Sources[i].Token != ""
		c.Sources[i].Token = ""
	}
	return c
}
