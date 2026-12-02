// Package config loads runtime configuration from flags first, then ACTFBB_* env.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Version is stamped into binaries and /healthz.
const Version = "0.1.0"

// Config is the fully normalized runtime configuration.
type Config struct {
	Listen         string        // host:port
	DBPath         string        // sqlite file
	ArtifactsDir   string        // artifact storage root
	PublicURL      string        // external origin, e.g. https://bb.example.com (no path)
	CookieSecure   bool          // Set Secure on session cookies
	TrustedProxies []string      // IPs/CIDRs whose X-Forwarded-* headers are honored
	MaxArtifactMB  int           // per-file upload cap
	AdminUser      string        // bootstrap admin username (only when users table is empty)
	AdminPassword  string        // bootstrap admin password
	SecretKey      string        // base64 32-byte key for the admin password-reveal copy; empty = <dir of db>/secret.key
	SessionTTL     time.Duration // sliding session lifetime
	ShowVersion    bool
	Healthcheck    bool // probe local /healthz and exit (container HEALTHCHECK)
}

// FromFlagsEnv parses argv (without the program name) and layers ACTFBB_* env
// underneath any flag the user did not pass explicitly.
func FromFlagsEnv(args []string) (Config, error) {
	fs := flag.NewFlagSet("agents-ctf-blackboard", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var (
		listen       = fs.String("listen", "", "监听地址，例如 127.0.0.1:8080（env ACTFBB_LISTEN）")
		dbPath       = fs.String("db", "", "SQLite 文件路径（env ACTFBB_DB）")
		artifactsDir = fs.String("artifacts", "", "附件存储目录（env ACTFBB_ARTIFACTS）")
		publicURL    = fs.String("public-url", "", "对外访问地址，例如 https://bb.example.com（env ACTFBB_PUBLIC_URL）")
		cookieSecure = fs.Bool("cookie-secure", true, "会话 Cookie 加 Secure；本地 http 调试请设 false（env ACTFBB_COOKIE_SECURE）")
		proxies      = fs.String("trusted-proxies", "", "可信反代 IP/CIDR，逗号分隔；为空则忽略 X-Forwarded-*（env ACTFBB_TRUSTED_PROXIES）")
		maxArt       = fs.Int("max-artifact-mb", 32, "单个附件上限 MB（env ACTFBB_MAX_ARTIFACT_MB）")
		adminUser    = fs.String("admin-user", "", "首次启动创建的管理员用户名（env ACTFBB_ADMIN_USER）")
		adminPass    = fs.String("admin-password", "", "首次启动创建的管理员密码（env ACTFBB_ADMIN_PASSWORD）")
		version      = fs.Bool("version", false, "打印版本")
		healthcheck  = fs.Bool("healthcheck", false, "探测本机 /healthz 后退出（容器 HEALTHCHECK 用）")
	)
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	visited := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	cfg := Config{
		Listen:         envOr(*listen, "ACTFBB_LISTEN", "127.0.0.1:8080"),
		DBPath:         envOr(*dbPath, "ACTFBB_DB", "./data/actfbb.db"),
		ArtifactsDir:   envOr(*artifactsDir, "ACTFBB_ARTIFACTS", "./data/artifacts"),
		PublicURL:      strings.TrimSpace(envOr(*publicURL, "ACTFBB_PUBLIC_URL", "")),
		CookieSecure:   *cookieSecure,
		TrustedProxies: splitList(envOr(*proxies, "ACTFBB_TRUSTED_PROXIES", "")),
		MaxArtifactMB:  *maxArt,
		AdminUser:      envOr(*adminUser, "ACTFBB_ADMIN_USER", ""),
		AdminPassword:  envOr(*adminPass, "ACTFBB_ADMIN_PASSWORD", ""),
		SecretKey:      strings.TrimSpace(os.Getenv("ACTFBB_SECRET_KEY")),
		SessionTTL:     7 * 24 * time.Hour,
		ShowVersion:    *version,
		Healthcheck:    *healthcheck,
	}
	if !visited["max-artifact-mb"] {
		if v := os.Getenv("ACTFBB_MAX_ARTIFACT_MB"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return Config{}, errors.New("ACTFBB_MAX_ARTIFACT_MB 不是整数")
			}
			cfg.MaxArtifactMB = n
		}
	}
	if !visited["cookie-secure"] {
		if v := os.Getenv("ACTFBB_COOKIE_SECURE"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return Config{}, errors.New("ACTFBB_COOKIE_SECURE 必须是 true/false")
			}
			cfg.CookieSecure = b
		}
	}
	return cfg, cfg.Normalize()
}

func envOr(flagValue, envKey, def string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
		return v
	}
	return def
}

func splitList(raw string) []string {
	if raw == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Normalize validates and fills defaults; it returns Chinese error strings
// that the CLI prints verbatim.
func (c *Config) Normalize() error {
	c.Listen = strings.TrimSpace(c.Listen)
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("--listen 格式错误（需要 host:port）: %v", err)
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return errors.New("--db 不能为空")
	}
	if strings.TrimSpace(c.ArtifactsDir) == "" {
		c.ArtifactsDir = "./data/artifacts"
	}
	if c.MaxArtifactMB <= 0 || c.MaxArtifactMB > 512 {
		return errors.New("--max-artifact-mb 必须在 1–512 之间")
	}
	if c.SessionTTL <= 0 {
		c.SessionTTL = 7 * 24 * time.Hour
	}
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("--public-url 必须是完整的 http(s)://host[:port] 地址")
		}
		// Keep scheme://host[:port] only; paths are meaningless for this app.
		c.PublicURL = u.Scheme + "://" + u.Host
		if u.Scheme == "http" && c.CookieSecure {
			// Plain http deployment: Secure cookies would never be sent back.
			c.CookieSecure = false
		}
	}
	for _, p := range c.TrustedProxies {
		if strings.Contains(p, "/") {
			if _, _, err := net.ParseCIDR(p); err != nil {
				return fmt.Errorf("--trusted-proxies 中的 CIDR 无效: %s", p)
			}
			continue
		}
		if net.ParseIP(p) == nil {
			return fmt.Errorf("--trusted-proxies 中的 IP 无效: %s", p)
		}
	}
	c.AdminUser = strings.TrimSpace(c.AdminUser)
	if c.AdminPassword != "" && len([]rune(c.AdminPassword)) < 12 {
		return errors.New("ACTFBB_ADMIN_PASSWORD 至少 12 个字符")
	}
	return nil
}
