package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDefaultConfig 零配置默认值。
func TestDefaultConfig(t *testing.T) {
	c := Default()
	if c.Server.Port != 8085 {
		t.Errorf("默认端口 = %d", c.Server.Port)
	}
	if !c.AuthEnabled() {
		t.Error("鉴权默认应开启")
	}
	if c.Auth.SessionHours != 24 {
		t.Errorf("session_hours = %d", c.Auth.SessionHours)
	}
	if c.Retention.AuditDays != 180 || c.Retention.SQLHistoryDays != 90 || c.Retention.VersionDays != 180 {
		t.Errorf("保留策略默认值异常: %+v", c.Retention)
	}
}

// TestNormalizeConfig yaml 加载后的归一化：角色、local 数据源、默认值。
func TestNormalizeConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := `
server:
  port: 9000
meta:
  type: mysql
  dsn: "root:x@tcp(127.0.0.1:3306)/litereport"
auth:
  enabled: false
  secret: "test-secret"
  users:
    - name: boss
      password: secret1
      role: SUPER      # 非法角色应归一为 admin
datasources:
  - key: pg1
    name: pg
    type: postgresql
    dsn: "host=127.0.0.1 dbname=x"
ratelimit:
  public_rps: 0        # 应回默认
retention:
  audit_days: 0
`
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.Port != 9000 {
		t.Errorf("port = %d", c.Server.Port)
	}
	if c.AuthEnabled() {
		t.Error("enabled:false 应关闭鉴权")
	}
	if c.Auth.Users[0].Role != "admin" {
		t.Errorf("非法角色应归一为admin, got %q", c.Auth.Users[0].Role)
	}
	// local 数据源自动补全并指向元库
	hasLocal := false
	for _, d := range c.Datasources {
		if d.Key == "local" {
			hasLocal = true
			if d.Type != "mysql" {
				t.Errorf("local 应指向元库类型 mysql, got %q", d.Type)
			}
		}
	}
	if !hasLocal {
		t.Error("应自动补全 local 数据源")
	}
	if c.RateLimit.PublicRPS != 20 {
		t.Errorf("public_rps 应回默认20, got %v", c.RateLimit.PublicRPS)
	}
	if c.Retention.AuditDays != 180 {
		t.Errorf("audit_days 应回默认180, got %d", c.Retention.AuditDays)
	}
}

// TestLoadMissingFile 配置文件不存在时拒绝启动（不再静默回落到内置凭据）。
func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nonexistent.yaml")); err == nil {
		t.Fatal("缺失文件应报错，而非返回默认配置")
	}
}

// TestValidateRejectsMissingCredentials 凭据不完整时拒绝启动。
func TestValidateRejectsMissingCredentials(t *testing.T) {
	secret := "s"
	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"无 secret", func(c *Config) { c.Auth.Secret = "" }},
		{"空白 secret", func(c *Config) { c.Auth.Secret = "   " }},
		{"鉴权开启但无用户", func(c *Config) { c.Auth.Secret = secret; c.Auth.Users = nil }},
		{"用户无密码", func(c *Config) {
			c.Auth.Secret = secret
			c.Auth.Users = []UserCfg{{Name: "a", Password: ""}}
		}},
		{"用户无名字", func(c *Config) {
			c.Auth.Secret = secret
			c.Auth.Users = []UserCfg{{Name: " ", Password: "p"}}
		}},
		{"空 API Token", func(c *Config) {
			c.Auth.Secret = secret
			c.Auth.Users = []UserCfg{{Name: "a", Password: "p"}}
			c.Auth.APITokens = []string{""}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			tc.mutate(c)
			if err := c.Validate(); err == nil {
				t.Error("应校验失败")
			}
		})
	}
	// 鉴权关闭时仍要求 secret（它同时保护数据源 DSN 加密）
	disabled := false
	c := Default()
	c.Auth.Secret = ""
	c.Auth.Enabled = &disabled
	if err := c.Validate(); err == nil {
		t.Error("鉴权关闭时 secret 仍应必填")
	}
	// 完整配置应通过
	ok := Default()
	ok.Auth.Secret = secret
	ok.Auth.Users = []UserCfg{{Name: "a", Password: "p", Role: "admin"}}
	if err := ok.Validate(); err != nil {
		t.Errorf("完整配置应通过: %v", err)
	}
}

// TestInitGeneratesUsableConfig init 生成的配置可被 Load 接受，且凭据随机。
func TestInitGeneratesUsableConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cred, err := Init(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if cred.Secret == "" || cred.AdminPassword == "" || cred.APIToken == "" {
		t.Fatalf("凭据不应为空: %+v", cred)
	}
	if _, err := Init(path, false); err == nil {
		t.Error("已存在且未加 --force 时应拒绝覆盖")
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("init 生成的配置应能通过 Load: %v", err)
	}
	if c.Auth.Secret != cred.Secret || c.Auth.Users[0].Password != cred.AdminPassword {
		t.Error("Load 读回的凭据应与 Init 返回的一致")
	}
	if c.Auth.Users[0].Name != "admin" {
		t.Errorf("初始用户应为 admin, got %q", c.Auth.Users[0].Name)
	}
	// 两次生成的凭据应不同
	other := filepath.Join(dir, "other.yaml")
	cred2, err := Init(other, false)
	if err != nil {
		t.Fatal(err)
	}
	if cred2.Secret == cred.Secret || cred2.AdminPassword == cred.AdminPassword || cred2.APIToken == cred.APIToken {
		t.Error("两次生成的凭据不应相同")
	}
}

// TestDefaultHasNoCredentials Default 不得内置任何凭据。
func TestDefaultHasNoCredentials(t *testing.T) {
	c := Default()
	if c.Auth.Secret != "" {
		t.Errorf("Default 不应内置 secret, got %q", c.Auth.Secret)
	}
	if len(c.Auth.Users) != 0 {
		t.Errorf("Default 不应内置用户, got %+v", c.Auth.Users)
	}
	if len(c.Auth.APITokens) != 0 {
		t.Errorf("Default 不应内置 API Token, got %+v", c.Auth.APITokens)
	}
}
