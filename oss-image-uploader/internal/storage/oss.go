package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

var (
	ErrCredentialsExpired = errors.New("expired credentials")
	ErrSignURL            = errors.New("failed to sign download URL")
)

const accelerate = "https://oss-accelerate.aliyuncs.com"

var publicHostPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

var regionPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+$`)

type Store struct {
	put, get   *oss.Bucket
	publicHost string
	env        string
	Timeout    time.Duration
	ttl        int64
	expires    time.Time
}

// 只允许输出受控诊断码，避免把 SDK 错误中的配置值带进日志。
type configError string

func (e configError) Error() string { return string(e) }

func ConfigDiagnostic(err error) string {
	if e, ok := err.(configError); ok {
		return string(e)
	}
	if errors.Is(err, os.ErrPermission) {
		return "category=file reason=permission_denied"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "category=file reason=not_found"
	}
	return "category=config reason=unknown"
}

func configPath() string {
	if path := os.Getenv("CPA_OSS_CONFIG_PATH"); path != "" {
		return path
	}
	return "/CLIProxyAPI/plugins/oss-image-uploader/.env"
}

// 文件模式与环境变量模式互斥，避免混用两组凭据。
func settings() (func(string) string, error) {
	file := configPath()
	info, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return func(key string) string { return os.Getenv("CPA_OSS_" + key) }, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, configError("category=file reason=not_regular")
	}
	if info.Mode().Perm()&0077 != 0 {
		return nil, configError("category=file reason=group_or_other_permissions")
	}
	return readSettings(file)
}

func readSettings(file string) (func(string) string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string)
	var namespace string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && (key == "CPA-API-KEY" || key == "CPA-API-KEY-NOTE") {
			// 升级期间忽略旧授权字段，避免删除面板条目后仍然放行。
			continue
		}
		// 兼容旧版专用文件的自定义前缀，禁止混用不同来源。
		prefix, field, found := strings.Cut(key, "_OSS_")
		if !ok || !found || prefix == "" || field == "" || (namespace != "" && namespace != prefix) {
			return nil, configError("category=file reason=invalid_entry_or_mixed_prefix")
		}
		namespace = prefix
		values[field] = value
	}
	return func(key string) string { return values[key] }, nil
}

func seconds(v string, fallback int64) (int64, error) {
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < 1 {
		return 0, errors.New("invalid duration")
	}
	return n, nil
}

// New 从独立文件或进程环境读取 OSS 配置。
func New() (*Store, error) { return newStore(nil) }

func newStore(client *http.Client) (*Store, error) {
	setting, err := settings()
	if err != nil {
		return nil, err
	}
	env := setting("ENV")
	id, secret, token := setting("ACCESSKEY_ID"), setting("ACCESSKEY_SECRET"), setting("SECURITY_TOKEN")
	if env != "test" && env != "prod" {
		return nil, configError("category=environment reason=expected_test_or_prod")
	}
	if id == "" {
		return nil, configError("category=credentials reason=missing_access_key_id")
	}
	if secret == "" {
		return nil, configError("category=credentials reason=missing_access_key_secret")
	}
	bucket, region := setting("BUCKET"), setting("REGION")
	if bucket == "" {
		return nil, configError("category=bucket reason=missing")
	}
	if !regionPattern.MatchString(region) {
		return nil, configError("category=region reason=missing_or_invalid")
	}
	// 只允许 OSS 官方端点，避免把签名请求发往自定义主机。
	download := "https://oss-" + region + ".aliyuncs.com"
	for key, want := range map[string]string{"UPLOAD_ENDPOINT": accelerate, "DOWNLOAD_ENDPOINT": download} {
		if got := setting(key); got != "" && got != want {
			return nil, configError("category=endpoint reason=unexpected_" + key)
		}
	}
	ttl, err := seconds(setting("SIGN_TTL_SECONDS"), 3600)
	if err != nil || ttl > 604800 {
		return nil, configError("category=ttl reason=expected_1_to_604800_seconds")
	}
	timeout, err := seconds(setting("UPLOAD_TIMEOUT_SECONDS"), 60)
	if err != nil {
		return nil, configError("category=timeout reason=invalid_seconds")
	}
	publicHost := setting("PUBLIC_HOST")
	if publicHost != "" && (len(publicHost) > 253 || !publicHostPattern.MatchString(publicHost)) {
		return nil, configError("category=endpoint reason=invalid_PUBLIC_HOST")
	}
	s := &Store{publicHost: publicHost, env: env, ttl: ttl, Timeout: time.Duration(timeout) * time.Second}
	opts := []oss.ClientOption{oss.AuthVersion(oss.AuthV4), oss.Region(region)}
	if client != nil {
		opts = append(opts, oss.HTTPClient(client))
	}
	if token != "" {
		s.expires, err = time.Parse(time.RFC3339, setting("SECURITY_TOKEN_EXPIRATION"))
		if err != nil {
			return nil, configError("category=sts reason=missing_or_invalid_rfc3339_expiration")
		}
		if !s.expires.After(time.Now()) {
			return nil, configError("category=sts reason=expired")
		}
		opts = append(opts, oss.SecurityToken(token))
	}
	endpoints := []string{accelerate}
	if publicHost == "" {
		endpoints = append(endpoints, download)
	}
	for _, endpoint := range endpoints {
		client, err := oss.New(endpoint, id, secret, opts...)
		if err != nil {
			return nil, configError("category=client reason=sdk_initialization_failed")
		}
		b, err := client.Bucket(bucket)
		if err != nil {
			return nil, configError("category=bucket reason=invalid_name")
		}
		if endpoint == accelerate {
			s.put = b
		} else {
			s.get = b
		}
	}
	return s, nil
}

func objectKey(env, ext string, now time.Time) string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	day := now.In(time.FixedZone("CST", 8*3600)).Format("2006/01/02")
	return fmt.Sprintf("cpa-images/%s/%s/%x-%x-%x-%x-%x.%s", env, day, id[:4], id[4:6], id[6:8], id[8:10], id[10:], ext)
}

// Upload 使用加速域名写入，返回公开 HTTPS 链接或 OSS 签名链接。
func (s *Store) Upload(ctx context.Context, id string, data []byte, mime, ext string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !s.expires.IsZero() && !s.expires.After(time.Now()) {
		return "", ErrCredentialsExpired
	}
	key := objectKey(s.env, ext, time.Now())
	started := time.Now()
	err := s.put.PutObject(key, bytes.NewReader(data), oss.ContentType(mime), oss.WithContext(ctx))
	if err != nil {
		log.Printf("oss-image-uploader request=%q key=%s put_us=%d put_failed=%T", id, key, time.Since(started).Microseconds(), err)
		return "", err
	}
	putTime := time.Since(started)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.publicHost != "" {
		log.Printf("oss-image-uploader request=%q key=%s bytes=%d put_us=%d download=public", id, key, len(data), putTime.Microseconds())
		return "https://" + s.publicHost + "/" + key, nil
	}
	ttl := s.ttl
	if !s.expires.IsZero() {
		ttl = min(ttl, int64(time.Until(s.expires)/time.Second)-1)
	}
	if ttl < 1 {
		return "", ErrCredentialsExpired
	}
	signed, err := s.get.SignURL(key, oss.HTTPGet, ttl)
	log.Printf("oss-image-uploader request=%q key=%s bytes=%d put_us=%d sign_us=%d signed=%t", id, key, len(data), putTime.Microseconds(), (time.Since(started) - putTime).Microseconds(), err == nil)
	if err != nil {
		return "", ErrSignURL
	}
	return signed, nil
}
