// Package config 负责加载并规范化平台配置。
// 平台元数据(报表配置本身)与业务数据源均支持 sqlite/mysql/postgresql/oracle。
package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type Server struct {
	Port int    `yaml:"port"`
	Host string `yaml:"host"`
}

// Meta 元数据库配置：存放报表配置(头/字段/参数)。
type Meta struct {
	Type string `yaml:"type"` // sqlite | mysql | postgresql | oracle
	DSN  string `yaml:"dsn"`
}

// DbPool 连接池配置（对 sqlite 强制单连接，配置仅对网络库生效）。
type DbPool struct {
	MaxOpen            int `yaml:"max_open"`
	MaxIdle            int `yaml:"max_idle"`
	MaxLifetimeMinutes int `yaml:"max_lifetime_minutes"`
	MaxIdleTimeMinutes int `yaml:"max_idle_time_minutes"`
}

// DS 动态数据源配置：报表实际查询/保存数据的库。
type DS struct {
	Key  string `yaml:"key"`
	Name string `yaml:"name"`
	Type string `yaml:"type"`
	DSN  string `yaml:"dsn"`
}

// UserCfg 平台登录用户。Password 支持明文或 bcrypt 哈希（$2 前缀自动识别）。
type UserCfg struct {
	Name     string `yaml:"name"`
	Password string `yaml:"password"`
	Role     string `yaml:"role"` // admin / editor / viewer，缺省 admin
}

// AuthCfg 鉴权配置：管理端会话(JWT Cookie) + 公共接口 API Token。
type AuthCfg struct {
	Enabled      *bool     `yaml:"enabled"` // 缺省 true（安全默认）
	Secret       string    `yaml:"secret"`  // JWT 签名密钥，空则使用内置默认（生产请修改）
	SessionHours int       `yaml:"session_hours"`
	Users        []UserCfg `yaml:"users"`
	APITokens    []string  `yaml:"api_tokens"`
}

// QueryCfg 查询执行配置。
type QueryCfg struct {
	TimeoutSeconds int `yaml:"timeout_seconds"` // 单次查询超时，<=0 表示不限
}

// RateLimitCfg 限流配置（令牌桶，按 IP）。
type RateLimitCfg struct {
	PublicRPS   float64 `yaml:"public_rps"`
	PublicBurst int     `yaml:"public_burst"`
	AdminRPS    float64 `yaml:"admin_rps"`
	AdminBurst  int     `yaml:"admin_burst"`
	LoginPerMin float64 `yaml:"login_per_min"` // 登录尝试次数/分钟（防爆破）
	RedisAddr   string  `yaml:"redis_addr"`    // 可选：配置后多实例共享限流窗口（按分钟固定窗口）
	RedisPass   string  `yaml:"redis_password"`
	RedisDB     int     `yaml:"redis_db"`
}

// SecurityCfg 安全相关配置。
type SecurityCfg struct {
	// TrustedProxies 可信反向代理 IP 列表（如 nginx 所在主机）。
	// 仅当直连对端在此列表中才解析 X-Forwarded-For；默认直连部署不信任 XFF。
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// RetentionCfg 数据保留策略（天数，0 = 永久保留）：
// 审计日志 / SQL 执行历史 / 配置版本快照按天清理，防止元库无限增长。
type RetentionCfg struct {
	AuditDays      int `yaml:"audit_days"`
	SQLHistoryDays int `yaml:"sql_history_days"`
	VersionDays    int `yaml:"version_days"`
	ChatDays       int `yaml:"chat_days"` // AI 对话历史
}

type Config struct {
	Server      Server       `yaml:"server"`
	Meta        Meta         `yaml:"meta"`
	DbPool      DbPool       `yaml:"dbpool"`
	Auth        AuthCfg      `yaml:"auth"`
	Query       QueryCfg     `yaml:"query"`
	RateLimit   RateLimitCfg `yaml:"ratelimit"`
	Security    SecurityCfg  `yaml:"security"`
	Retention   RetentionCfg `yaml:"retention"`
	Ai          AiCfg        `yaml:"ai"`
	Smtp        SmtpCfg      `yaml:"smtp"`
	Datasources []DS         `yaml:"datasources"`
}

// AuthEnabled 鉴权开关（未配置时默认开启）。
func (c *Config) AuthEnabled() bool { return c.Auth.Enabled == nil || *c.Auth.Enabled }

// Default 返回零配置可运行的默认配置：内置 sqlite 本地库。
// 不含任何凭据：auth.secret / auth.users / auth.api_tokens 必须由 config.yaml 提供，
// 缺失时 Load 拒绝启动（见 Validate）。
func Default() *Config {
	c := &Config{
		Server: Server{Port: 8085},
		Meta:   Meta{Type: "sqlite", DSN: "./data/litereport.db"},
		Auth:   AuthCfg{SessionHours: 24},
		Query:  QueryCfg{TimeoutSeconds: 30},
		RateLimit: RateLimitCfg{
			PublicRPS: 20, PublicBurst: 40,
			AdminRPS: 200, AdminBurst: 400,
			LoginPerMin: 10,
		},
		Datasources: []DS{
			{Key: "local", Name: "本地库", Type: "sqlite", DSN: "./data/litereport.db"},
		},
	}
	c.normalize()
	return c
}

// Validate 校验凭据完整性。
// secret 既是 JWT 签名密钥，也是数据源 DSN 的加密密钥派生源（auth.deriveKey），
// 因此无论鉴权是否开启都必须显式配置——否则已加密的数据源口令可被公开密钥解密。
func (c *Config) Validate() error {
	if strings.TrimSpace(c.Auth.Secret) == "" {
		return errors.New("auth.secret 未配置：它同时是 JWT 签名密钥与数据源 DSN 加密密钥的派生源，必须显式配置（运行 `litereport init` 生成随机值）")
	}
	if !c.AuthEnabled() {
		return nil
	}
	if len(c.Auth.Users) == 0 {
		return errors.New("auth.users 为空：鉴权已开启但没有任何登录用户（运行 `litereport init` 生成，或显式设 auth.enabled=false 关闭鉴权）")
	}
	for i, u := range c.Auth.Users {
		if strings.TrimSpace(u.Name) == "" {
			return fmt.Errorf("auth.users[%d] 缺少 name", i)
		}
		if u.Password == "" {
			return fmt.Errorf("auth.users[%d] (%s) 缺少 password", i, u.Name)
		}
	}
	for i, t := range c.Auth.APITokens {
		if strings.TrimSpace(t) == "" {
			return fmt.Errorf("auth.api_tokens[%d] 为空字符串", i)
		}
	}
	return nil
}

// Load 读取 yaml 配置并校验凭据；文件不存在或凭据不完整时拒绝启动。
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("配置文件 %s 不存在：运行 `litereport init` 生成一份带随机凭据的配置", path)
		}
		return nil, err
	}
	c := Default()
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, err
	}
	c.normalize()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("配置文件 %s 校验失败: %w", path, err)
	}
	return c, nil
}

func (c *Config) normalize() {
	if c.Server.Port == 0 {
		c.Server.Port = 8085
	}
	if c.Meta.Type == "" {
		c.Meta.Type = "sqlite"
	}
	if c.Meta.DSN == "" {
		c.Meta.DSN = "./data/litereport.db"
	}
	// 鉴权默认值
	if c.Auth.SessionHours <= 0 {
		c.Auth.SessionHours = 24
	}
	for i := range c.Auth.Users {
		r := strings.ToLower(strings.TrimSpace(c.Auth.Users[i].Role))
		if r != "admin" && r != "editor" && r != "viewer" {
			r = "admin"
		}
		c.Auth.Users[i].Role = r
	}
	// 查询超时默认 30s
	if c.Query.TimeoutSeconds == 0 {
		c.Query.TimeoutSeconds = 30
	}
	// 限流默认值
	if c.RateLimit.PublicRPS <= 0 {
		c.RateLimit.PublicRPS = 20
	}
	if c.RateLimit.PublicBurst <= 0 {
		c.RateLimit.PublicBurst = 40
	}
	if c.RateLimit.AdminRPS <= 0 {
		c.RateLimit.AdminRPS = 200
	}
	if c.RateLimit.AdminBurst <= 0 {
		c.RateLimit.AdminBurst = 400
	}
	if c.RateLimit.LoginPerMin <= 0 {
		c.RateLimit.LoginPerMin = 10
	}
	// 数据保留默认值
	if c.Retention.AuditDays == 0 {
		c.Retention.AuditDays = 180
	}
	if c.Retention.SQLHistoryDays == 0 {
		c.Retention.SQLHistoryDays = 90
	}
	if c.Retention.VersionDays == 0 {
		c.Retention.VersionDays = 180
	}
	if c.Retention.ChatDays == 0 {
		c.Retention.ChatDays = 90
	}
	// 始终保证内置 local 数据源指向元数据库
	hasLocal := false
	for i := range c.Datasources {
		d := &c.Datasources[i]
		d.Type = strings.ToLower(strings.TrimSpace(d.Type))
		if d.Key == "local" {
			hasLocal = true
			if d.Name == "" {
				d.Name = "本地库"
			}
			if d.DSN == "" {
				d.Type, d.DSN = c.Meta.Type, c.Meta.DSN
			}
		}
	}
	if !hasLocal {
		c.Datasources = append([]DS{{
			Key: "local", Name: "本地库", Type: c.Meta.Type, DSN: c.Meta.DSN,
		}}, c.Datasources...)
	}
	if c.Meta.DSN == "./data/litereport.db" || strings.Contains(c.Meta.DSN, "/") || strings.Contains(c.Meta.DSN, "\\") {
		if dir := filepath.Dir(c.Meta.DSN); dir != "" && dir != "." {
			_ = os.MkdirAll(dir, 0o755)
		}
	}
}

// AiCfg AI 生成 SQL 配置（OpenAI 兼容接口）。
type AiCfg struct {
	BaseURL string `yaml:"base_url"` // 如 https://api.openai.com/v1 或兼容网关
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
}

// SmtpCfg 邮件服务配置（定时推送用）。
type SmtpCfg struct {
	Host       string `yaml:"host"`
	Port       int    `yaml:"port"`
	Username   string `yaml:"username"`
	Password   string `yaml:"password"`
	From       string `yaml:"from"`
	AlertEmail string `yaml:"alert_email"` // 推送失败告警收件箱（空=不告警）
}

// Credentials 首次初始化生成的随机凭据，仅在 init 时打印一次。
type Credentials struct {
	AdminUser     string
	AdminPassword string
	APIToken      string
	Secret        string
}

// Init 生成一份带随机凭据的配置文件（权限 0600）。
// 已存在且 force=false 时拒绝覆盖。
func Init(path string, force bool) (*Credentials, error) {
	if _, err := os.Stat(path); err == nil && !force {
		return nil, fmt.Errorf("%s 已存在；确认要重新生成请加 --force（注意：更换 secret 会使已加密的数据源 DSN 无法解密）", path)
	}
	secret, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	password, err := randomToken(16)
	if err != nil {
		return nil, err
	}
	token, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	body := fmt.Sprintf(configTemplate, secret, password, token)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return nil, err
	}
	return &Credentials{
		AdminUser:     "admin",
		AdminPassword: password,
		APIToken:      token,
		Secret:        secret,
	}, nil
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// configTemplate 的三个占位符依次为 secret / admin 密码 / API Token。
const configTemplate = `# LiteReport 平台配置（由 ` + "`litereport init`" + ` 生成，请妥善保管下列凭据）
server:
  port: 8085

# ── 鉴权 ──
# secret 既是 JWT 签名密钥，也是数据源 DSN 的加密密钥派生源：
# 更换它会使已加密的数据源口令无法解密，轮换前请先重新录入数据源。
auth:
  enabled: true
  secret: "%s"
  session_hours: 24
  users:
    - name: admin
      password: "%s"   # 支持 bcrypt 哈希（$2 前缀自动识别）
  api_tokens:
    - "%s"

# ── 查询执行 ──
query:
  timeout_seconds: 30

# ── 限流（令牌桶，按客户端 IP）──
ratelimit:
  public_rps: 20
  public_burst: 40
  admin_rps: 200
  admin_burst: 400
  login_per_min: 10

# ── 安全 ──
# 仅当直连对端是下列可信反向代理时才解析 X-Forwarded-For
security:
  # trusted_proxies: ["127.0.0.1"]

# ── 数据保留（天，0 = 永久保留）──
retention:
  audit_days: 180
  sql_history_days: 90
  version_days: 180
  chat_days: 90

# 元数据库：存放报表配置（头表/字段明细/参数表）
# type 支持: sqlite | mysql | postgresql | oracle
meta:
  type: sqlite
  dsn: ./data/litereport.db

# 动态数据源：报表查询/保存数据的目标库（local 固定指向元数据库）
datasources:
  - key: local
    name: 本地库
    type: sqlite
    dsn: ./data/litereport.db

# ── AI 生成 SQL（OpenAI 兼容接口，可选）──
ai:
  base_url: ""
  api_key: ""
  model: gpt-4o-mini

# ── 邮件服务（定时推送用，可选）──
smtp:
  host: ""
  port: 587
  username: ""
  password: ""
  from: "litereport@example.com"
  alert_email: ""
`
