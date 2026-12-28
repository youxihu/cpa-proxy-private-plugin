package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/youxihu/cpa-proxy-private-plugin/oss-image-uploader/internal/storage"
)

const path = "/v1/images/generations"

// Plugin 用宿主生成的执行 ID 关联请求与响应，取消时由 request.complete 回收。
type Plugin struct {
	pending sync.Map
	runtime atomic.Pointer[runtimeConfig]
}

type runtimeConfig struct {
	callers map[string]caller
	upload  uploadFunc
	timeout time.Duration
}

// Call 按 CPA 插件协议返回 JSON 信封，错误内容不包含请求或凭据。
func (p *Plugin) Call(method string, raw []byte) []byte {
	value, err := p.dispatch(method, raw)
	if err != nil {
		return []byte(`{"ok":false,"error":{"code":"plugin_error","message":"invalid RPC or OSS configuration"}}`)
	}
	out, _ := json.Marshal(struct {
		OK     bool `json:"ok"`
		Result any  `json:"result"`
	}{true, value})
	return out
}

func (p *Plugin) dispatch(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		store, err := storage.New()
		if err != nil {
			p.runtime.Store(nil)
			log.Printf("oss-image-uploader method=%s config_failed %s", method, storage.ConfigDiagnostic(err))
			return nil, err
		}
		fields, callers := clientSwitches(raw)
		p.runtime.Store(&runtimeConfig{callers: callers, upload: store.Upload, timeout: store.Timeout})
		return map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata": api.Metadata{
				Name: "oss-image-uploader", Version: "0.0.3", Author: "youxihu",
				ConfigFields:     fields,
				GitHubRepository: "https://github.com/youxihu/cpa-proxy-private-plugin",
			},
			"capabilities": map[string]bool{
				"request_interceptor":                      true,
				"request_interceptor_omit_body_after":      true,
				"response_interceptor":                     true,
				"response_interceptor_omit_request_bodies": true,
				"request_lifecycle_plugin":                 true,
			},
		}, nil
	case pluginabi.MethodRequestInterceptBefore:
		var req api.RequestInterceptRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return p.before(req), nil
	case pluginabi.MethodResponseInterceptAfter:
		// 旧链路不解码 RPC 中大体积的响应正文。
		var ref struct{ RequestID string }
		if err := json.Unmarshal(raw, &ref); err != nil {
			return nil, err
		}
		if _, ok := p.pending.Load(ref.RequestID); !ok {
			return api.ResponseInterceptResponse{}, nil
		}
		var req api.ResponseInterceptRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return p.after(req), nil
	case pluginabi.MethodRequestComplete:
		var done api.RequestCompletion
		if err := json.Unmarshal(raw, &done); err != nil {
			return nil, err
		}
		p.pending.Delete(done.RequestID)
	case pluginabi.MethodPluginShutdown:
		p.Shutdown()
	case pluginabi.MethodRequestInterceptAfter, pluginabi.MethodPluginQuiesce:
	default:
		return nil, fmt.Errorf("unknown method %q", method)
	}
	return struct{}{}, nil
}

func (p *Plugin) Shutdown() {
	p.pending.Clear()
	p.runtime.Store(nil)
}

func (p *Plugin) before(req api.RequestInterceptRequest) (out api.RequestInterceptResponse) {
	if req.SourceFormat != "openai-image" || req.Metadata["request_path"] != path {
		return
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(req.Body, &body) != nil {
		return
	}
	flag, found := body["upload_to_oss"]
	if !found {
		return
	}
	delete(body, "upload_to_oss")
	out.Body, _ = json.Marshal(body)
	out.ClearHeaders = []string{"Content-Length"}
	if string(flag) == "true" && !req.Stream {
		// 仅信任 CPA 认证后传递的身份，不从请求头或正文读取。
		cfg := p.runtime.Load()
		var client caller
		if cfg != nil {
			client = cfg.callers[req.CallerScope]
		}
		decision := "denied"
		if client.allowed && req.RequestID != "" && req.CallerScope != "" {
			decision = "allowed"
		}
		log.Printf("oss-image-uploader request=%q trace=%q auth=%s fingerprint=%q remark=%q", req.RequestID, req.TraceID, decision, client.fingerprint, client.remark)
		if decision == "denied" {
			return api.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusForbidden,
				ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
				ResponseBody:    []byte(`{"error":{"message":"OSS upload is not permitted for this API key","type":"permission_error","code":"oss_upload_forbidden"}}`)}
		}
		p.pending.Store(req.RequestID, req.TraceID)
	}
	return
}

func (p *Plugin) after(req api.ResponseInterceptRequest) (out api.ResponseInterceptResponse) {
	trace, ok := p.pending.LoadAndDelete(req.RequestID)
	if !ok || req.Stream || req.StatusCode != 200 || req.Metadata["request_path"] != path {
		return
	}
	started := time.Now()
	defer func() {
		log.Printf("oss-image-uploader request=%q trace=%q input_bytes=%d output_bytes=%d rewrite_us=%d fallback=%t", req.RequestID, trace, len(req.Body), len(out.Body), time.Since(started).Microseconds(), len(out.Body) == 0)
	}()
	s := p.runtime.Load()
	if s == nil {
		return
	}
	// CPA 的 C ABI 不传递 Go context，限制整批上传耗时。
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	if body := rewrite(ctx, req.RequestID, req.Body, s.upload); len(body) > 0 {
		out.Body = body
		out.ClearHeaders = []string{"Content-Length", "Content-Encoding", "ETag", "Content-MD5"}
	}
	return
}
