package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	defaultListenAddr = "127.0.0.1:8080"
	defaultDataDir    = "/data"
	defaultSessionTTL = 12 * time.Hour
)

// Config contains process configuration. Secret values are never persisted or logged.
type Config struct {
	AccessPassword  string
	ListenAddr      string
	DataDir         string
	PublicBaseURL   *url.URL
	TrustedProxies  []*net.IPNet
	LocalHTTP       bool
	SessionLifetime time.Duration
	ImportRoot      string
	ImportLimits    ImportLimits
	GitHubAPIBase   string
}

type ImportLimits struct {
	MaxFileBytes  int64
	MaxTotalBytes int64
	MaxFiles      int
}

func Load() (Config, error) {
	cfg := Config{
		AccessPassword:  os.Getenv("SKILLS_ACCESS_PASSWORD"),
		ListenAddr:      envOrDefault("SKILLS_LISTEN_ADDR", defaultListenAddr),
		DataDir:         envOrDefault("SKILLS_DATA_DIR", defaultDataDir),
		LocalHTTP:       os.Getenv("SKILLS_LOCAL_HTTP") == "1",
		SessionLifetime: defaultSessionTTL,
		ImportLimits:    ImportLimits{MaxFileBytes: 10 << 20, MaxTotalBytes: 50 << 20, MaxFiles: 1000},
		GitHubAPIBase:   strings.TrimSpace(os.Getenv("SKILLS_GITHUB_API_BASE")),
	}

	if cfg.AccessPassword == "" {
		if passwordFile := strings.TrimSpace(os.Getenv("SKILLS_ACCESS_PASSWORD_FILE")); passwordFile != "" {
			loaded, err := os.ReadFile(passwordFile)
			if err != nil {
				return Config{}, fmt.Errorf("SKILLS_ACCESS_PASSWORD_FILE %q could not be read", passwordFile)
			}
			cfg.AccessPassword = strings.TrimSpace(string(loaded))
		}
	}

	if strings.TrimSpace(cfg.AccessPassword) == "" {
		return Config{}, errors.New("SKILLS_ACCESS_PASSWORD must be configured")
	}

	if raw := strings.TrimSpace(os.Getenv("SKILLS_SESSION_TTL")); raw != "" {
		lifetime, err := time.ParseDuration(raw)
		if err != nil || lifetime <= 0 {
			return Config{}, errors.New("SKILLS_SESSION_TTL must be a positive duration")
		}
		cfg.SessionLifetime = lifetime
	}

	rawPublicURL := strings.TrimSpace(os.Getenv("SKILLS_PUBLIC_BASE_URL"))
	if cfg.LocalHTTP {
		if rawPublicURL != "" {
			parsed, err := parsePublicURL(rawPublicURL, false)
			if err != nil {
				return Config{}, err
			}
			cfg.PublicBaseURL = parsed
		}
	} else {
		if rawPublicURL == "" {
			return Config{}, errors.New("SKILLS_PUBLIC_BASE_URL is required outside local HTTP mode")
		}
		parsed, err := parsePublicURL(rawPublicURL, true)
		if err != nil {
			return Config{}, err
		}
		cfg.PublicBaseURL = parsed
	}

	rawProxies := strings.TrimSpace(os.Getenv("SKILLS_TRUSTED_PROXIES"))
	if rawProxies == "" {
		if !cfg.LocalHTTP {
			return Config{}, errors.New("SKILLS_TRUSTED_PROXIES is required outside local HTTP mode")
		}
	} else {
		proxies, err := parseTrustedProxies(rawProxies)
		if err != nil {
			return Config{}, err
		}
		cfg.TrustedProxies = proxies
	}

	cfg.ImportRoot = strings.TrimSpace(os.Getenv("SKILLS_IMPORT_ROOT"))
	if raw := strings.TrimSpace(os.Getenv("SKILLS_IMPORT_MAX_FILE_BYTES")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			return Config{}, errors.New("SKILLS_IMPORT_MAX_FILE_BYTES must be a positive integer")
		}
		cfg.ImportLimits.MaxFileBytes = value
	}
	if raw := strings.TrimSpace(os.Getenv("SKILLS_IMPORT_MAX_TOTAL_BYTES")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			return Config{}, errors.New("SKILLS_IMPORT_MAX_TOTAL_BYTES must be a positive integer")
		}
		cfg.ImportLimits.MaxTotalBytes = value
	}
	if raw := strings.TrimSpace(os.Getenv("SKILLS_IMPORT_MAX_FILES")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			return Config{}, errors.New("SKILLS_IMPORT_MAX_FILES must be a positive integer")
		}
		cfg.ImportLimits.MaxFiles = value
	}

	return cfg, nil
}

func envOrDefault(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func parsePublicURL(raw string, requireHTTPS bool) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" || parsed.Opaque != "" {
		return nil, errors.New("SKILLS_PUBLIC_BASE_URL must be an absolute URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.RawFragment != "" {
		return nil, errors.New("SKILLS_PUBLIC_BASE_URL must not include credentials, a query, or a fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return nil, errors.New("SKILLS_PUBLIC_BASE_URL must not include a path")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && !requireHTTPS) {
		if requireHTTPS {
			return nil, errors.New("SKILLS_PUBLIC_BASE_URL must use https outside local HTTP mode")
		}
		return nil, errors.New("SKILLS_PUBLIC_BASE_URL must use http or https")
	}
	parsed.Path = ""
	parsed.RawPath = ""
	return parsed, nil
}

func parseTrustedProxies(raw string) ([]*net.IPNet, error) {
	entries := strings.Split(raw, ",")
	proxies := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		value := strings.TrimSpace(entry)
		if value == "" {
			return nil, fmt.Errorf("SKILLS_TRUSTED_PROXIES contains an empty entry")
		}
		if strings.Contains(value, "/") {
			_, network, err := net.ParseCIDR(value)
			if err != nil {
				return nil, errors.New("SKILLS_TRUSTED_PROXIES contains an invalid CIDR")
			}
			proxies = append(proxies, network)
			continue
		}
		ip := net.ParseIP(value)
		if ip == nil {
			return nil, errors.New("SKILLS_TRUSTED_PROXIES must contain IP addresses or CIDRs")
		}
		bits := 128
		if ip.To4() != nil {
			ip = ip.To4()
			bits = 32
		}
		proxies = append(proxies, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return proxies, nil
}
