package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	moejson "github.com/MoeForge/moego/json"
	"github.com/youxihu/cpa-proxy-private-plugin/oss-image-uploader/internal/storage"
)

type image struct {
	data      []byte
	mime, ext string
}

func decodeItem(item map[string]json.RawMessage) (image, string) {
	// 有效的 b64_json 已足够，不解析或访问备用 URL。
	var encoded string
	if raw := item["b64_json"]; len(raw) > 0 && moejson.UnmarshalNoCopy(raw, &encoded) == nil && encoded != "" {
		if img, ok := decode(encoded, ""); ok {
			return img, ""
		}
	}
	var uri string
	if raw := item["url"]; len(raw) == 0 || moejson.UnmarshalNoCopy(raw, &uri) != nil || uri == "" {
		return image{}, "invalid_image"
	}
	if strings.HasPrefix(uri, "https://") || strings.HasPrefix(uri, "http://") {
		return image{}, "external_url"
	}
	prefix, body, ok := strings.Cut(uri, ",")
	if !ok || !strings.HasPrefix(prefix, "data:image/") || !strings.HasSuffix(prefix, ";base64") {
		return image{}, "invalid_image"
	}
	declared := strings.TrimSuffix(strings.TrimPrefix(prefix, "data:"), ";base64")
	img, ok := decode(body, declared)
	if !ok {
		return image{}, "invalid_image"
	}
	return img, ""
}

func decode(encoded, declared string) (image, bool) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return image{}, false
	}
	mime := http.DetectContentType(data)
	ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp"}[mime]
	if ext == "" || (declared != "" && declared != mime) {
		return image{}, false
	}
	return image{data, mime, ext}, true
}

type uploadFunc func(context.Context, string, []byte, string, string) (string, error)

func uploadFailure(err error) string {
	var timeout net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()):
		return "upload_timeout"
	case errors.Is(err, storage.ErrCredentialsExpired):
		return "credentials_expired"
	case errors.Is(err, storage.ErrSignURL):
		return "sign_failed"
	default:
		return "upload_failed"
	}
}

var fallbackMessages = map[string]string{
	"upload_timeout":      "OSS 上传超时，请使用返回的原图，无需重新生图。",
	"credentials_expired": "OSS 临时凭据已过期，请使用返回的原图并联系管理员更新凭据。",
	"sign_failed":         "图片已上传，但下载链接签名失败，请使用返回的原图并联系管理员。",
	"upload_failed":       "OSS 上传失败，请使用返回的原图，无需重新生图。",
	"invalid_image":       "图片数据无法解码或格式不支持，请检查返回的原始图片数据。",
	"external_url":        "上游已返回普通链接，插件未抓取或上传该图片。",
	"plugin_unavailable":  "OSS 插件配置不可用，请使用原始响应并联系管理员。",
}

// 只追加安全的诊断字段，保留整批原图，避免重新编码大段 Base64。
func fallbackBody(body []byte, id, code string) []byte {
	var root map[string]json.RawMessage
	if moejson.UnmarshalNoCopy(body, &root) != nil || root["data"] == nil || root["oss_upload"] != nil || root["error"] != nil {
		return nil
	}
	info, _ := json.Marshal(map[string]string{"status": "fallback", "code": code, "message": fallbackMessages[code], "request_id": id})
	prefix := bytes.TrimSpace(body)
	prefix = prefix[:len(prefix)-1]
	const field = `,"oss_upload":`
	out := make([]byte, 0, len(prefix)+len(field)+len(info)+1)
	out = append(out, prefix...)
	out = append(out, field...)
	out = append(out, info...)
	return append(out, '}')
}

func rewrite(ctx context.Context, id string, body []byte, upload uploadFunc) ([]byte, string) {
	// 只在本次改写中借用只读响应，避免复制整个 data 和各图片字段。
	var root map[string]json.RawMessage
	var items []map[string]json.RawMessage
	if moejson.UnmarshalNoCopy(body, &root) != nil || moejson.UnmarshalNoCopy(root["data"], &items) != nil || len(items) == 0 {
		return nil, "invalid_image"
	}
	// 整批校验后再写，避免无效图片导致部分上传。
	imgs := make([]image, len(items))
	for i, item := range items {
		// 仅扫描编辑状态的 JSON 边界，不解码或复制其内容。
		delete(item, "encrypted_edit_state")
		img, reason := decodeItem(item)
		if reason != "" {
			return nil, reason
		}
		imgs[i] = img
		delete(item, "b64_json")
	}
	for i, img := range imgs {
		signed, err := upload(ctx, id, img.data, img.mime, img.ext)
		if err != nil {
			return nil, uploadFailure(err)
		}
		items[i]["url"], _ = json.Marshal(signed)
	}
	root["data"], _ = json.Marshal(items)
	out, _ := json.Marshal(root)
	return out, ""
}
