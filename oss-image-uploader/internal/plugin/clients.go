package plugin

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

type clientConfig struct {
	Access struct {
		Keys []string `yaml:"api-keys"`
	} `yaml:"access"`
}

type caller struct {
	fingerprint string
	remark      string
	allowed     bool
}

// 备注仅用于排查。忽略非文本、过长的内容和误填的凭据或链接。
func logRemark(node yaml.Node, keys []string) string {
	if node.ShortTag() != "!!str" {
		return ""
	}
	value := strings.TrimSpace(node.Value)
	if value == "" {
		return ""
	}
	lower := strings.ToLower(value)
	if len(value) > 256 || strings.Contains(lower, "://") || strings.Contains(lower, "x-oss-") || strings.Contains(lower, "sk-") || strings.Contains(lower, "ltai") {
		return "[redacted]"
	}
	for _, k := range keys {
		if k = strings.TrimSpace(k); k != "" && strings.Contains(value, k) {
			return "[redacted]"
		}
	}
	return value
}

// 宿主注册参数仅含插件子配置。只在注册和重载时读取客户端列表。
func clientSwitches(raw []byte) ([]api.ConfigField, map[string]caller) {
	path := os.Getenv("CPA_CONFIG_PATH")
	if path == "" {
		path = "/CLIProxyAPI/config/config.yaml"
	}
	file, err := os.ReadFile(path)
	var cfg clientConfig
	if err != nil || yaml.Unmarshal(file, &cfg) != nil {
		log.Print("oss-image-uploader cannot read CPA client keys, denying uploads")
		return nil, nil
	}
	var envelope struct {
		YAML []byte `json:"config_yaml"`
	}
	var settings map[string]yaml.Node
	if json.Unmarshal(raw, &envelope) != nil || yaml.Unmarshal(envelope.YAML, &settings) != nil {
		log.Print("oss-image-uploader invalid switch configuration, denying uploads")
		settings = nil
	}
	fields := make([]api.ConfigField, 0, 2*len(cfg.Access.Keys))
	callers := make(map[string]caller)
	for i, value := range cfg.Access.Keys {
		key := strings.TrimSpace(value)
		if key == "" {
			continue
		}
		sum := sha256.Sum256([]byte("cli-proxy-api:caller-scope:v1\x00" + key))
		scope := hex.EncodeToString(sum[:])
		if _, ok := callers[scope]; ok {
			continue
		}

		// 面板以字段名为标题和持久化键。指纹不随排序改变，授权仍匹配完整 CallerScope。
		fingerprint := base64.RawURLEncoding.EncodeToString(sum[:16])
		name := maskedKey(key) + " · " + fingerprint
		fields = append(fields, api.ConfigField{
			Name: name, Type: api.ConfigFieldTypeBoolean, Default: false,
			Description: fmt.Sprintf("客户端 API 密钥 #%d · 允许上传至 OSS", i+1),
		}, api.ConfigField{
			Name: "remark · " + fingerprint, Type: api.ConfigFieldTypeString, Default: "",
			Description: fmt.Sprintf("客户端 API 密钥 #%d 的业务备注（可选）", i+1),
		})
		flag := settings[name]
		callers[scope] = caller{
			fingerprint: fingerprint,
			remark:      logRemark(settings["remark · "+fingerprint], cfg.Access.Keys),
			allowed:     flag.ShortTag() == "!!bool" && flag.Value == "true",
		}
	}
	return fields, callers
}

func maskedKey(key string) string {
	if len(key) < 10 {
		return "******"
	}
	ends := key[:2] + key[len(key)-2:]
	for _, ch := range ends {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-", ch) {
			return "******"
		}
	}
	return ends[:2] + "******" + ends[2:]
}
