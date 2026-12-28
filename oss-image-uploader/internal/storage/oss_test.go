package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func configure(t *testing.T) {
	t.Helper()
	t.Setenv("CPA_OSS_CONFIG_PATH", filepath.Join(t.TempDir(), ".env"))
	for _, k := range []string{"PUBLIC_HOST", "UPLOAD_ENDPOINT", "DOWNLOAD_ENDPOINT", "UPLOAD_TIMEOUT_SECONDS", "SIGN_TTL_SECONDS", "SECURITY_TOKEN", "SECURITY_TOKEN_EXPIRATION"} {
		t.Setenv("CPA_OSS_"+k, "")
	}
	t.Setenv("CPA_OSS_BUCKET", "example-images")
	t.Setenv("CPA_OSS_REGION", "cn-example")
	t.Setenv("CPA_OSS_ENV", "test")
	t.Setenv("CPA_OSS_ACCESSKEY_ID", "test-id")
	t.Setenv("CPA_OSS_ACCESSKEY_SECRET", "test-secret")
}

func TestOSSUploadAndSign(t *testing.T) {
	configure(t)
	t.Setenv("CPA_OSS_SECURITY_TOKEN", "test-token")
	t.Setenv("CPA_OSS_SECURITY_TOKEN_EXPIRATION", time.Now().Add(5*time.Minute).Format(time.RFC3339))
	var key string
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		key = r.URL.Path
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "image bytes" || r.Method != "PUT" || r.URL.Scheme != "https" || r.URL.Host != "example-images.oss-accelerate.aliyuncs.com" || r.Header.Get("Content-Type") != "image/png" || r.Header.Get("X-Oss-Security-Token") != "test-token" || !strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256 ") {
			t.Error("unexpected upload")
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
	})}
	s, err := newStore(client)
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.Upload(t.Context(), "test", []byte("image bytes"), "image/png", "png")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(result)
	if err != nil {
		t.Fatal("invalid signed URL")
	}
	q := u.Query()
	ttl, _ := strconv.Atoi(q.Get("x-oss-expires"))
	if key == "" || u.Host != "example-images.oss-cn-example.aliyuncs.com" || u.Scheme != "https" || u.Path != key || q.Get("x-oss-signature") == "" || ttl < 1 || ttl >= 300 || q.Get("x-oss-security-token") != "test-token" {
		t.Errorf("unexpected signed URL, ttl=%d", ttl)
	}
	s.expires = time.Now().Add(-time.Minute)
	if _, err = s.Upload(t.Context(), "expired", nil, "image/png", "png"); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestPublicDownload(t *testing.T) {
	configure(t)
	for _, host := range []string{"https://cdn.example.com", "cdn.example.com/path", "a@cdn.example.com", "cdn.example.com:443", "cdn.example.com?x=1"} {
		t.Setenv("CPA_OSS_PUBLIC_HOST", host)
		if _, err := New(); err == nil {
			t.Errorf("accepted invalid host %q", host)
		}
	}
	t.Setenv("CPA_OSS_PUBLIC_HOST", "cdn.example.com")
	for _, env := range []string{"test", "prod"} {
		t.Setenv("CPA_OSS_ENV", env)
		var path string
		s, err := newStore(&http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			if r.Method != "PUT" || r.URL.Host != "example-images.oss-accelerate.aliyuncs.com" {
				t.Fatal("unexpected upload endpoint")
			}
			path = r.URL.Path
			return &http.Response{StatusCode: 200, Body: http.NoBody, Header: http.Header{}, Request: r}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.Upload(t.Context(), "test", []byte("image bytes"), "image/png", "png")
		if err != nil || !strings.HasPrefix(path, "/cpa-images/"+env+"/") || result != "https://cdn.example.com"+path {
			t.Fatal("unexpected public URL")
		}
	}
}

func TestObjectKey(t *testing.T) {
	now := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	a, b := objectKey("prod", "jpg", now), objectKey("prod", "jpg", now)
	if a == b || !regexp.MustCompile(`^cpa-images/prod/2027/01/01/[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}\.jpg$`).MatchString(a) {
		t.Fatal(a)
	}
}

func TestInvalidSettings(t *testing.T) {
	for k, v := range map[string]string{"ENV": "", "UPLOAD_ENDPOINT": "https://example.invalid", "BUCKET": "", "REGION": "bad.example", "DOWNLOAD_ENDPOINT": "https://oss-other.aliyuncs.com", "SIGN_TTL_SECONDS": "0", "SECURITY_TOKEN": "no-expiration", "UPLOAD_TIMEOUT_SECONDS": "-1"} {
		t.Run(k, func(t *testing.T) {
			configure(t)
			t.Setenv("CPA_OSS_"+k, v)
			if _, err := New(); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
}

func TestCancel(t *testing.T) {
	configure(t)
	s, err := newStore(&http.Client{Transport: transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = s.Upload(ctx, "cancel", nil, "image/png", "png"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDefaultConfigPath(t *testing.T) {
	// 只验证路径，不访问部署文件。
	t.Setenv("CPA_OSS_CONFIG_PATH", "")
	if configPath() != "/CLIProxyAPI/plugins/oss-image-uploader/.env" {
		t.Fatal("unexpected default OSS configuration path")
	}
}

func TestSettingsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oss.env")
	t.Setenv("CPA_OSS_CONFIG_PATH", path)
	t.Setenv("CPA_OSS_BUCKET", "env-bucket")
	t.Setenv("CPA_OSS_ACCESSKEY_ID", "env-id")
	get, err := settings()
	if err != nil || get("BUCKET") != "env-bucket" {
		t.Fatal("missing file did not select environment settings")
	}
	for _, tc := range []struct {
		data  string
		valid bool
	}{
		{"# example\nCPA_OSS_BUCKET=example-images\nCPA_OSS_ENV=test\n", true},
		{"CUSTOM_OSS_BUCKET=example-images\nCUSTOM_OSS_ENV=test", true},
		{"CPA_OSS_BUCKET=example-images\nOTHER_OSS_ENV=test", false},
		{"CPA-API-KEY=dummy\nCPA_OSS_BUCKET=example-images\nCPA_OSS_ENV=test", true}, {"OTHER=dummy", false},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		get, err := settings()
		if (err == nil) != tc.valid || (err == nil && (get("BUCKET") != "example-images" || get("ENV") != "test" || get("CPA-API-KEY") != "" || get("ACCESSKEY_ID") != "")) {
			t.Fatal("unexpected file configuration result")
		}
	}
}

func TestUnsafeConfigDoesNotFallBack(t *testing.T) {
	configure(t)
	path := os.Getenv("CPA_OSS_CONFIG_PATH")
	if err := os.WriteFile(path, []byte("CPA_OSS_BUCKET=example-images"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := settings(); err == nil || ConfigDiagnostic(err) != "category=file reason=group_or_other_permissions" {
		t.Fatal("unsafe configuration file must be rejected")
	}
}

func TestConfigDiagnostic(t *testing.T) {
	if ConfigDiagnostic(&os.PathError{Path: "private", Err: os.ErrPermission}) != "category=file reason=permission_denied" || ConfigDiagnostic(errors.New("private")) != "category=config reason=unknown" {
		t.Fatal("unsafe diagnostic")
	}
}
