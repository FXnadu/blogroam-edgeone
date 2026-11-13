// Package config 负责三个子命令（serve / crawl / admin）共用的运行期配置装载。
//
// 键名与默认值以《docs/横切/X-05-部署备份与发布.md》第 1 节为准；总纲已定义的数值
// （分页、抓取并发、TTL 等）不在本包复述，由对应能力包落地时扩展本结构。
//
// 配置来源优先级：内置默认值 < 配置文件（BLOGROAM_CONFIG 指向的 KEY=VALUE 文件）
// < 环境变量。secret 只经环境变量 / 配置文件注入，不硬编码、不进 Git（X-04 S-07）。
package config

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Config 是当前阶段的运行配置：只装载三个子命令用到的键。
// 后续任务按需扩展（T-2.x 加 CRAWL_* / OAUTH_* / OUTBOX_*，T-3.6 加 API_CACHE_* 等）。
type Config struct {
	// DBPath SQLite 数据库文件路径（X-05：DB_PATH；单文件、三子命令共用）。
	DBPath string
	// LogLevel slog 日志级别（X-05：LOG_LEVEL；取值见 X-03 §3）。
	LogLevel string
	// HTTPPort serve 监听端口（X-05：HTTP_PORT；Caddy 反代目标）。
	HTTPPort string
	// MigrationsDir 版本化迁移脚本目录（X-05：MIGRATIONS_DIR；X-02 §5）。
	MigrationsDir string
}

// 默认值与 X-05 第 1.2 节一致；改默认值先改 X-05。
const (
	DefaultDBPath       = "data/blogroam.db"
	DefaultLogLevel     = "info"
	DefaultHTTPPort     = "8090"
	DefaultMigrationsDir = "migrations"
)

// Load 装载配置：环境变量 > 配置文件 > 默认值。
func Load() (*Config, error) {
	fileKV := map[string]string{}
	if path := os.Getenv("BLOGROAM_CONFIG"); path != "" {
		if err := loadFile(path, fileKV); err != nil {
			return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
		}
	}
	get := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v, ok := fileKV[key]; ok && v != "" {
			return v
		}
		return def
	}
	return &Config{
		DBPath:   get("DB_PATH", DefaultDBPath),
		LogLevel: get("LOG_LEVEL", DefaultLogLevel),
		HTTPPort: get("HTTP_PORT", DefaultHTTPPort),
		MigrationsDir: get("MIGRATIONS_DIR", DefaultMigrationsDir),
	}, nil
}

// loadFile 解析 KEY=VALUE 文件：每行一条，# 开头为注释，空行忽略。
func loadFile(path string, into map[string]string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("行缺少 '='：%q", line)
		}
		into[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return sc.Err()
}
