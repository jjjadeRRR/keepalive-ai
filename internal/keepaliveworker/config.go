// Package keepaliveworker connects a participant's own official Codex CLI to
// KEEPALIVE without transferring their ChatGPT authentication to the server.
package keepaliveworker

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type Config struct {
	Server, ContainerServer                                      string
	Token, Provider, Name, Model, Reasoning                      string
	Image, AuthFile, DockerBinary                                string
	TaskTimeout, PollInterval, HeartbeatInterval, RequestTimeout time.Duration
	BackoffMin, BackoffMax                                       time.Duration
}

func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Provider: "codex", Reasoning: "medium", Image: "keepalive-codex-worker:local",
		AuthFile: filepath.Join(home, ".codex", "auth.json"), DockerBinary: "docker",
		TaskTimeout: 10 * time.Minute, PollInterval: 5 * time.Second,
		HeartbeatInterval: 10 * time.Second, RequestTimeout: 15 * time.Second,
		BackoffMin: time.Second, BackoffMax: time.Minute,
	}
}

func (c *Config) Validate() error {
	var err error
	if c.Server, err = serverURL(c.Server); err != nil {
		return errors.New("--server must be an HTTP(S) URL without credentials, query or fragment")
	}
	if c.ContainerServer == "" {
		u, _ := url.Parse(c.Server)
		host := u.Hostname()
		if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
			u.Host = "host.docker.internal"
			original, _ := url.Parse(c.Server)
			if original.Port() != "" {
				u.Host = net.JoinHostPort("host.docker.internal", original.Port())
			}
		}
		c.ContainerServer = u.String()
	}
	if c.ContainerServer, err = serverURL(c.ContainerServer); err != nil {
		return errors.New("--container-server must be an HTTP(S) URL without credentials, query or fragment")
	}
	if c.Token == "" || len(c.Token) > 4096 || strings.IndexFunc(c.Token, unicode.IsSpace) >= 0 || hasControl(c.Token) {
		return errors.New("a nonempty worker token is required (--token or KEEPALIVE_WORKER_TOKEN)")
	}
	if c.Provider != "codex" {
		return errors.New("P0 supports only the official codex provider")
	}
	if len(c.Name) > 128 || hasControl(c.Name) || len(c.Model) > 256 || hasControl(c.Model) {
		return errors.New("invalid worker name or model")
	}
	switch c.Reasoning {
	case "minimal", "low", "medium", "high", "xhigh":
	default:
		return errors.New("--reasoning must be minimal, low, medium, high or xhigh")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+\-]*$`).MatchString(c.Image) {
		return errors.New("invalid Docker image name")
	}
	if c.TaskTimeout <= 0 || c.TaskTimeout > time.Hour {
		return errors.New("--task-timeout must be greater than zero and at most one hour")
	}
	if c.PollInterval <= 0 || c.HeartbeatInterval <= 0 || c.RequestTimeout <= 0 || c.BackoffMin <= 0 || c.BackoffMax < c.BackoffMin {
		return errors.New("worker timing values must be positive")
	}
	if strings.HasPrefix(c.AuthFile, "~/") {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return errors.New("cannot resolve auth-file home directory")
		}
		c.AuthFile = filepath.Join(home, strings.TrimPrefix(c.AuthFile, "~/"))
	}
	c.AuthFile, err = filepath.Abs(c.AuthFile)
	if err != nil {
		return errors.New("cannot resolve auth-file path")
	}
	c.AuthFile, err = filepath.EvalSymlinks(c.AuthFile)
	if err != nil {
		return errors.New("auth-file is unavailable; run codex login on this machine first")
	}
	if strings.ContainsAny(c.AuthFile, ",\n\r") {
		return errors.New("auth-file path cannot contain commas or newlines")
	}
	info, err := os.Stat(c.AuthFile)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return errors.New("auth-file must be a readable regular JSON file smaller than 1 MiB")
	}
	data, err := os.ReadFile(c.AuthFile)
	if err != nil || !json.Valid(data) {
		return errors.New("auth-file must contain valid JSON; run codex login first")
	}
	return nil
}

func serverURL(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || hasControl(value) {
		return "", errors.New("invalid server URL")
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return strings.TrimSuffix(u.String(), "/"), nil
}

func hasControl(value string) bool { return strings.IndexFunc(value, unicode.IsControl) >= 0 }

func endpoint(server, route string) string {
	if strings.HasSuffix(server, "/api/keepalive") {
		return server + route
	}
	return server + "/api/keepalive" + route
}
