package plugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

type image struct {
	data      []byte
	mime, ext string
}

type source struct {
	B64 string `json:"b64_json"`
	URL string `json:"url"`
}

func decode(src source) (image, bool) {
	encoded := src.B64
	var declared string
	if src.URL != "" {
		prefix, body, ok := strings.Cut(src.URL, ",")
		if !ok || !strings.HasPrefix(prefix, "data:image/") || !strings.HasSuffix(prefix, ";base64") {
			return image{}, false
		}
		declared = strings.TrimSuffix(strings.TrimPrefix(prefix, "data:"), ";base64")
		encoded = body
	}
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

func rewrite(ctx context.Context, id string, body []byte, upload uploadFunc) []byte {
	// 保留未知字段的原始 JSON 数值精度，不依赖模型的元数据结构。
	var root map[string]json.RawMessage
	var items []map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil || json.Unmarshal(root["data"], &items) != nil || len(items) == 0 {
		return nil
	}
	// 整批校验后再写，避免无效图片导致部分上传。
	imgs := make([]image, len(items))
	for i, item := range items {
		var src source
		if raw, ok := item["b64_json"]; ok && json.Unmarshal(raw, &src.B64) != nil {
			return nil
		}
		if raw, ok := item["url"]; ok && json.Unmarshal(raw, &src.URL) != nil {
			return nil
		}
		img, ok := decode(src)
		if !ok {
			return nil
		}
		imgs[i] = img
		delete(item, "b64_json")
		delete(item, "encrypted_edit_state")
	}
	for i, img := range imgs {
		signed, err := upload(ctx, id, img.data, img.mime, img.ext)
		if err != nil {
			return nil
		}
		items[i]["url"], _ = json.Marshal(signed)
	}
	root["data"], _ = json.Marshal(items)
	out, _ := json.Marshal(root)
	return out
}
