// Package proxy manages local devices and connections to configured servers.
package proxy

import (
	"fmt"
	"net/url"
	"os"
	"strings"

	"agentmate/internal/remote"
	"agentmate/internal/securestore"
)

type ServerConfig struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Token       string `json:"token,omitempty"`
	Fingerprint string `json:"fingerprint"`
	HasToken    bool   `json:"has_token,omitempty"`
}
type Config struct {
	ProxyID  string         `json:"proxy_id"`
	Name     string         `json:"name"`
	Servers  []ServerConfig `json:"servers"`
	Selected string         `json:"selected"`
}

func LoadConfig(path string) (Config, error) {
	var config Config
	err := securestore.Read(path, &config)
	if os.IsNotExist(err) {
		name, _ := os.Hostname()
		config = Config{ProxyID: remote.RandomID(), Name: name, Servers: []ServerConfig{}}
		err = securestore.Write(path, config)
	}
	if err != nil {
		return config, err
	}
	return config, validate(config)
}
func validate(config Config) error {
	if len(config.ProxyID) != 64 || len(config.Name) > 128 {
		return fmt.Errorf("invalid proxy identity")
	}
	if len(config.Servers) > 32 {
		return fmt.Errorf("at most 32 servers allowed")
	}
	ids := map[string]bool{}
	urls := map[string]bool{}
	for _, s := range config.Servers {
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
			return fmt.Errorf("server URL must be an HTTPS origin")
		}
		if s.ID == "" || len(s.ID) > 64 || strings.ContainsAny(s.ID, "/\\ \r\n") || ids[s.ID] || urls[strings.TrimRight(s.URL, "/")] {
			return fmt.Errorf("server identities and URLs must be unique")
		}
		if len(s.Name) > 128 || len(s.Token) != 0 && len(s.Token) != 64 {
			return fmt.Errorf("server name or access token invalid")
		}
		if s.Fingerprint != "" {
			if _, err := remote.PinnedTLS(s.Fingerprint); err != nil {
				return err
			}
		}
		ids[s.ID] = true
		urls[strings.TrimRight(s.URL, "/")] = true
	}
	if config.Selected != "" && !ids[config.Selected] {
		return fmt.Errorf("selected server not configured")
	}
	return nil
}
func redacted(config Config) Config {
	config.Servers = append([]ServerConfig(nil), config.Servers...)
	for i := range config.Servers {
		config.Servers[i].HasToken = config.Servers[i].Token != ""
		config.Servers[i].Token = ""
	}
	return config
}
