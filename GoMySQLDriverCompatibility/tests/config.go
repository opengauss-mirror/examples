package gausstest

import (
	"os"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// ============================================================
// 阶段 1：DSN 配置
//
// 默认值与《环境搭建与连接完全手册》第 5 章的建库建用户步骤一致。
// 如需临时改用别的地址/账号，不用改代码，设环境变量即可：
//
//   OG_HOST=192.168.150.100 OG_PORT=3308 OG_USER=gotest OG_DB=gotest go test ./...
//
// caching_sha2_password 认证测试需要另建一个用户（见操作文档第 3 步），
// 通过 OG_SHA2_USER / OG_SHA2_PASS 传入；不设则该测试自动跳过。
// ============================================================

const (
	defaultHost = "127.0.0.1"
	defaultPort = "3308"
	defaultUser = "gotest"
	defaultDB   = "gotest" // 注意：这里填的是 B 库里的 schema 名，不是 CREATE DATABASE 的库名
)

// 两条协议路径（开发方案 3.2 双协议对照）
const (
	ProtoBinary = "binary" // interpolateParams=false：服务端预处理语句，二进制协议
	ProtoText   = "text"   // interpolateParams=true ：客户端拼接参数，文本协议
)

// AllProtos 是双协议对照时要跑的全部路径
var AllProtos = []string{ProtoBinary, ProtoText}

// Config 保存连接 openGauss dolphin 端口所需的信息
type Config struct {
	Host string
	Port string
	User string
	Pass string
	DB   string

	// caching_sha2_password 用户（可选）
	SHA2User string
	SHA2Pass string
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// LoadConfig 读取环境变量，缺省时使用默认值
func LoadConfig() Config {
	return Config{
		Host:     envOr("OG_HOST", defaultHost),
		Port:     envOr("OG_PORT", defaultPort),
		User:     envOr("OG_USER", defaultUser),
		Pass:     os.Getenv("OG_PASS"),
		DB:       envOr("OG_DB", defaultDB),
		SHA2User: os.Getenv("OG_SHA2_USER"),
		SHA2Pass: os.Getenv("OG_SHA2_PASS"),
	}
}

// MySQLConfig 返回一份基础的驱动配置（用结构体而不是手拼字符串，
// 可以避免密码里 '@' 之类字符带来的 DSN 解析问题）。
func (c Config) MySQLConfig() *mysql.Config {
	cfg := mysql.NewConfig()
	cfg.User = c.User
	cfg.Passwd = c.Pass
	cfg.Net = "tcp"
	cfg.Addr = c.Host + ":" + c.Port
	cfg.DBName = c.DB
	cfg.Timeout = 10 * time.Second      // 建连超时
	cfg.ReadTimeout = 30 * time.Second  // 读超时，防止某个用例把整个测试挂死
	cfg.WriteTimeout = 30 * time.Second // 写超时
	return cfg
}

// DSN 生成指定协议路径的连接串
func (c Config) DSN(proto string) string {
	cfg := c.MySQLConfig()
	cfg.InterpolateParams = (proto == ProtoText)
	return cfg.FormatDSN()
}

// DSNWith 在 DSN 后追加额外参数，extra 形如 "parseTime=true&loc=Local"
func (c Config) DSNWith(proto, extra string) string {
	return appendDSNParams(c.DSN(proto), extra)
}

func appendDSNParams(dsn, extra string) string {
	extra = strings.TrimLeft(extra, "?&")
	if extra == "" {
		return dsn
	}
	if strings.Contains(dsn, "?") {
		return dsn + "&" + extra
	}
	return dsn + "?" + extra
}
