package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config is the gateway's whole configuration. Every key is required; unknown keys fail.
type Config struct {
	Listen        string `json:"listen"`
	UpstreamURL   string `json:"upstream_url"`
	UpstreamWSURL string `json:"upstream_ws_url"`
	TeamName      string `json:"team_name"`
	ChannelName   string `json:"channel_name"`
	TeamID        string `json:"team_id"`    // immutable pin, from -check
	ChannelID     string `json:"channel_id"` // immutable pin, from -check
	// The second mirrored channel, in the same team: shown only while eligible (see checkWeb).
	WebChannelName string `json:"web_channel_name"`
	WebChannelID   string `json:"web_channel_id"` // immutable pin, from -check
	WebappDir      string `json:"webapp_dir"`
	TokenFile      string `json:"token_file"`
	ReconnectMinMS int    `json:"reconnect_min_ms"`
	ReconnectMaxMS int    `json:"reconnect_max_ms"`
	RevalidateS    int    `json:"revalidate_s"`
	UpstreamRPS    int    `json:"upstream_rps"`
	// WebReadmitS is the least spacing of the two good checks that re-admit Web after a
	// revocation: at least minReadmitS, except against loopback test fixtures.
	WebReadmitS int `json:"web_readmit_s"`
}

const minReadmitS = 300

func (c *Config) webReadmit() time.Duration { return time.Duration(c.WebReadmitS) * time.Second }

func (c *Config) reconnectMin() time.Duration {
	return time.Duration(c.ReconnectMinMS) * time.Millisecond
}
func (c *Config) reconnectMax() time.Duration {
	return time.Duration(c.ReconnectMaxMS) * time.Millisecond
}
func (c *Config) revalidate() time.Duration { return time.Duration(c.RevalidateS) * time.Second }

// loadConfig reads the config. The team and General pins are always required; in check mode
// only web_channel_id may be empty (check discovers it, verifying the existing pins).
func loadConfig(path string, check bool) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := decodeStrict(raw, &c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if !validID(c.TeamID) || !validID(c.ChannelID) || (!check && !validID(c.WebChannelID)) ||
		(c.WebChannelID != "" && !validID(c.WebChannelID)) {
		return nil, fmt.Errorf("config %s: team_id, channel_id and web_channel_id must be pinned ids (see -check)", path)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return &c, nil
}

func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (c *Config) validate() error {
	var missing []string
	for name, v := range map[string]string{
		"listen": c.Listen, "upstream_url": c.UpstreamURL, "upstream_ws_url": c.UpstreamWSURL,
		"team_name": c.TeamName, "channel_name": c.ChannelName, "webapp_dir": c.WebappDir,
		"token_file": c.TokenFile, "web_channel_name": c.WebChannelName,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	for name, v := range map[string]int{
		"reconnect_min_ms": c.ReconnectMinMS, "reconnect_max_ms": c.ReconnectMaxMS,
		"revalidate_s": c.RevalidateS, "upstream_rps": c.UpstreamRPS, "web_readmit_s": c.WebReadmitS,
	} {
		if v <= 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing or non-positive keys: %s", strings.Join(missing, ", "))
	}
	if c.ReconnectMaxMS < c.ReconnectMinMS {
		return errors.New("reconnect_max_ms < reconnect_min_ms")
	}
	if err := checkBase(c.UpstreamURL, "http", "https"); err != nil {
		return fmt.Errorf("upstream_url: %w", err)
	}
	if err := checkBase(c.UpstreamWSURL, "ws", "wss"); err != nil {
		return fmt.Errorf("upstream_ws_url: %w", err)
	}
	// The webapp routes exactly this second channel; only the id is deployment-specific.
	if c.WebChannelName != "web" || (c.WebChannelID != "" && c.WebChannelID == c.ChannelID) {
		return errors.New(`web_channel_name must be "web", and web_channel_id differ from channel_id`)
	}
	if c.WebReadmitS < minReadmitS && !(loopback(c.UpstreamURL) && loopback(c.UpstreamWSURL)) {
		return fmt.Errorf("web_readmit_s must be at least %d", minReadmitS)
	}
	if st, err := os.Stat(c.WebappDir); err != nil || !st.IsDir() {
		return fmt.Errorf("webapp_dir %q is not a directory", c.WebappDir)
	}
	return nil
}

func checkBase(raw string, schemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	ok := false
	for _, s := range schemes {
		ok = ok || u.Scheme == s
	}
	if !ok || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return fmt.Errorf("must be a bare %v base URL", schemes)
	}
	return nil
}

// loopback reports whether a base URL names this machine (a test fixture, never Rocky).
func loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}

// readToken reads the upstream session token. Errors never include the file's content.
func readToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("token file unreadable")
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" || strings.ContainsAny(tok, " \t\r\n") || len(tok) > 256 {
		return "", errors.New("token file must hold exactly one token")
	}
	return tok, nil
}
