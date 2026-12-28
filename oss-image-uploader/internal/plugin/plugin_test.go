package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	api "github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/youxihu/cpa-proxy-private-plugin/oss-image-uploader/internal/storage"
)

const scope = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
const jpeg = "/9j/4AAQSkZJRgABAQAAAQABAAD/2Q=="

func request(id, flag string) api.RequestInterceptRequest {
	body := `{"prompt":"sample"}`
	if flag != "" {
		body = `{"prompt":"sample","upload_to_oss":` + flag + `}`
	}
	return api.RequestInterceptRequest{CallerScope: scope, RequestID: id, SourceFormat: "openai-image", Metadata: map[string]any{"request_path": path}, Body: []byte(body)}
}

func rpc(t *testing.T, p *Plugin, method string, req, out any) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var e pluginabi.Envelope
	if json.Unmarshal(p.Call(method, raw), &e) != nil || !e.OK || json.Unmarshal(e.Result, out) != nil {
		t.Fatalf("%s failed", method)
	}
}

func TestResponse(t *testing.T) {
	for _, fail := range []bool{false, true} {
		var p Plugin
		calls := 0
		p.runtime.Store(&runtimeConfig{callers: map[string]caller{scope: {allowed: true}}, timeout: time.Second, upload: func(ctx context.Context, id string, data []byte, mime, ext string) (string, error) {
			calls++
			if id != "single" || ctx.Err() != nil || len(data) == 0 || (calls == 1 && (mime != "image/png" || ext != "png")) || (calls == 2 && (mime != "image/jpeg" || ext != "jpg")) {
				t.Error("unexpected upload")
			}
			if fail && calls == 2 {
				return "", errors.New("put failed")
			}
			return "https://example.invalid/" + ext, nil
		}})
		req := request("single", "true")
		var before api.RequestInterceptResponse
		rpc(t, &p, pluginabi.MethodRequestInterceptBefore, req, &before)
		if string(before.Body) != `{"prompt":"sample"}` {
			t.Fatal("flag not stripped")
		}
		body := []byte(`{"usage":{"total_tokens":216},"created":9007199254740993,"safety_identifier":null,"model":"sample","data":[{"generation_id":"id-1","b64_json":"` + png + `","encrypted_edit_state":"` + strings.Repeat("x", 1<<20) + `"},{"extra":[true,{"k":1}],"encrypted_edit_state":null,"url":"data:image/jpeg;base64,` + jpeg + `"}]}`)
		resp := api.ResponseInterceptRequest{RequestID: req.RequestID, Metadata: req.Metadata, StatusCode: 200, Body: body}
		var out api.ResponseInterceptResponse
		rpc(t, &p, pluginabi.MethodResponseInterceptAfter, resp, &out)
		if calls != 2 {
			t.Fatalf("uploads: %d", calls)
		}
		if fail {
			var got map[string]json.RawMessage
			if json.Unmarshal(out.Body, &got) != nil || !bytes.Contains(got["oss_upload"], []byte(`"code":"upload_failed"`)) || len(out.ClearHeaders) == 0 {
				t.Fatal("missing fallback details")
			}
			delete(got, "oss_upload")
			var want map[string]json.RawMessage
			json.Unmarshal(body, &want)
			actual, _ := json.Marshal(got)
			original, _ := json.Marshal(want)
			if !bytes.Equal(actual, original) {
				t.Fatal("partial replacement")
			}
		} else if string(out.Body) != `{"created":9007199254740993,"data":[{"generation_id":"id-1","url":"https://example.invalid/png"},{"extra":[true,{"k":1}],"url":"https://example.invalid/jpg"}],"model":"sample","safety_identifier":null,"usage":{"total_tokens":216}}` || len(out.ClearHeaders) == 0 {
			t.Fatal("unexpected response")
		}
		if p.after(resp).Body != nil || calls != 2 {
			t.Fatal("duplicated upload")
		}
	}
}

func TestCompatibility(t *testing.T) {
	var p Plugin
	for _, flag := range []string{"", "false", "null", "1", `"true"`, "{}"} {
		req := request("old", flag)
		out := p.before(req)
		if out.Terminate || flag == "" && out.Body != nil || flag != "" && string(out.Body) != `{"prompt":"sample"}` {
			t.Fatalf("flag %q", flag)
		}
		if _, ok := p.pending.Load("old"); ok {
			t.Fatal("legacy request marked")
		}
	}
	req := request("stream", "true")
	req.Stream = true
	p.before(req)
	if _, ok := p.pending.Load("stream"); ok {
		t.Fatal("stream marked")
	}
	for _, route := range []string{"/v1/images/edits", "/v1/chat/completions", ""} {
		req := request("other", "true")
		req.Metadata["request_path"] = route
		if p.before(req).Body != nil {
			t.Fatal(route)
		}
	}
	p.runtime.Store(&runtimeConfig{callers: map[string]caller{scope: {allowed: true}}})
	p.before(request("cancel", "true"))
	rpc(t, &p, pluginabi.MethodRequestComplete, api.RequestCompletion{RequestID: "cancel"}, &struct{}{})
	if _, ok := p.pending.Load("cancel"); ok {
		t.Fatal("request leaked")
	}
}

func TestRewriteKeepsOriginalForFallback(t *testing.T) {
	body := []byte(`{"data":[{"encrypted_edit_state":"secret\\\"value","b64_json":"` + png + `","other":{"value":9007199254740993}}]}`)
	original := bytes.Clone(body)
	called := false
	result, reason := rewrite(t.Context(), "test", body, func(context.Context, string, []byte, string, string) (string, error) {
		called = true
		return "", errors.New("upload failed")
	})
	if !called || reason != "upload_failed" || result != nil || !bytes.Equal(body, original) {
		t.Fatal("fallback must preserve the original response")
	}
}

func BenchmarkRewriteEditState(b *testing.B) {
	upload := func(context.Context, string, []byte, string, string) (string, error) {
		return "https://example.invalid/image.png", nil
	}
	for _, size := range []int{0, 1 << 20, 4 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			body := []byte(`{"data":[{"b64_json":"` + png + `","encrypted_edit_state":"` + strings.Repeat("x", size) + `"}]}`)
			b.ReportAllocs()
			for b.Loop() {
				if out, _ := rewrite(b.Context(), "bench", body, upload); out == nil {
					b.Fatal("rewrite failed")
				}
			}
		})
	}
}

func TestInvalidBatch(t *testing.T) {
	for _, entry := range []string{`{"b64_json":3}`, `{"url":false}`, `{"b64_json":"!"}`, `{"url":"https://example.invalid/1"}`, `{"b64_json":"dGV4dA=="}`, `{"url":"data:image/webp;base64,` + png + `"}`} {
		body := []byte(`{"data":[{"b64_json":"` + png + `"},` + entry + `]}`)
		if out, _ := rewrite(t.Context(), "test", body, func(context.Context, string, []byte, string, string) (string, error) {
			t.Fatal("unexpected upload")
			return "", nil
		}); out != nil {
			t.Fatal("invalid batch rewritten")
		}
	}
}

func TestConcurrent(t *testing.T) {
	var p Plugin
	p.runtime.Store(&runtimeConfig{callers: map[string]caller{scope: {allowed: true}}, timeout: time.Second, upload: func(ctx context.Context, id string, _ []byte, _, _ string) (string, error) {
		return "https://example.invalid/" + id, nil
	}})
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			enabled := i%2 == 0
			req := request(fmt.Sprint(i), fmt.Sprint(enabled))
			p.before(req)
			out := p.after(api.ResponseInterceptRequest{RequestID: req.RequestID, Metadata: req.Metadata, StatusCode: 200, Body: []byte(`{"data":[{"b64_json":"` + png + `"}]}`)})
			if enabled != bytes.Contains(out.Body, []byte("https://example.invalid/"+req.RequestID)) {
				t.Errorf("request %d", i)
			}
		})
	}
	wg.Wait()
}

func configureTestOSS(t *testing.T) {
	t.Helper()
	t.Setenv("CPA_OSS_CONFIG_PATH", filepath.Join(t.TempDir(), ".env"))
	for _, key := range []string{"UPLOAD_ENDPOINT", "DOWNLOAD_ENDPOINT", "UPLOAD_TIMEOUT_SECONDS", "SIGN_TTL_SECONDS", "SECURITY_TOKEN", "SECURITY_TOKEN_EXPIRATION"} {
		t.Setenv("CPA_OSS_"+key, "")
	}
	t.Setenv("CPA_OSS_BUCKET", "example-images")
	t.Setenv("CPA_OSS_REGION", "cn-example")
	t.Setenv("CPA_OSS_ENV", "test")
	t.Setenv("CPA_OSS_ACCESSKEY_ID", "dummy")
	t.Setenv("CPA_OSS_ACCESSKEY_SECRET", "dummy")
}

func TestCallerWhitelist(t *testing.T) {
	configureTestOSS(t)
	var p Plugin
	configure := func(method, config string) {
		rpc(t, &p, method, map[string][]byte{"config_yaml": []byte(config)}, &map[string]any{})
	}
	check := func(caller string, allow bool) {
		t.Helper()
		req := request("check", "true")
		req.CallerScope = caller
		req.Body = []byte(`{"upload_to_oss":true,"caller_scope":"` + scope + `"}`)
		var out api.RequestInterceptResponse
		rpc(t, &p, pluginabi.MethodRequestInterceptBefore, req, &out)
		_, marked := p.pending.LoadAndDelete(req.RequestID)
		if marked != allow || out.Terminate == allow || !allow && (out.StatusCode != 403 || !bytes.Contains(out.ResponseBody, []byte("oss_upload_forbidden"))) {
			t.Fatal("unexpected authorization result")
		}
	}
	const first = "4cc4fd38effe0ae5ccfcaaa74a4efc44d9bd0604035b09b1273b350fa65b5615"
	const second = "5b8f7fb2c436b51bc4192b5a7dd91259107e0ce3dc88f936b92dc75904bdfbf5"
	file := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("CPA_CONFIG_PATH", file)
	clients := func(keys ...string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"access": map[string]any{"api-keys": keys}})
		if err := os.WriteFile(file, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	clients("first-dummy-key", "second-dummy-key", "first-dummy-key", "fi-other-key", "short")
	raw, _ := json.Marshal(map[string][]byte{"config_yaml": []byte("enabled: true")})
	registration := p.Call(pluginabi.MethodPluginRegister, raw)
	var envelope struct {
		Result struct {
			Schema       uint32          `json:"schema_version"`
			Capabilities map[string]bool `json:"capabilities"`
		} `json:"result"`
	}
	if json.Unmarshal(registration, &envelope) != nil || envelope.Result.Schema < pluginabi.SchemaVersionResponseInterceptorOmitRequestBodies || !envelope.Result.Capabilities["response_interceptor"] || !envelope.Result.Capabilities["response_interceptor_omit_request_bodies"] {
		t.Fatal("response interceptor must opt out of request bodies")
	}
	if !bytes.Contains(registration, []byte("fi******ey")) || bytes.Contains(registration, []byte("dummy-key")) || bytes.Contains(registration, []byte("short")) || bytes.Contains(registration, []byte("allowed_api_keys")) {
		t.Fatal("unexpected metadata")
	}
	fields, _ := clientSwitches(raw)
	if len(fields) != 8 || fields[0].Name == fields[4].Name || fields[6].Name[:6] != "******" {
		t.Fatal("invalid masked fields")
	}
	for i, field := range fields {
		if i%2 == 1 {
			if field.Type != api.ConfigFieldTypeString || !strings.HasPrefix(field.Name, "remark · ") {
				t.Fatal("missing remark")
			}
			continue
		}
		if field.Type != api.ConfigFieldTypeBoolean || field.Default != false {
			t.Fatal("switch must default off")
		}
	}
	switches := func(a, b bool) string {
		v, _ := json.Marshal(map[string]any{fields[0].Name: a, fields[2].Name: b, fields[3].Name: "仅备注不授权"})
		return string(v)
	}
	check(first, false)
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	configure(pluginabi.MethodPluginReconfigure, switches(true, false))
	check(first, true)
	check(second, false)
	firstFP := strings.TrimPrefix(fields[1].Name, "remark · ")
	secondFP := strings.TrimPrefix(fields[3].Name, "remark · ")
	if !strings.Contains(logs.String(), fmt.Sprintf("auth=allowed fingerprint=%q remark=%q", firstFP, "")) ||
		!strings.Contains(logs.String(), fmt.Sprintf("auth=denied fingerprint=%q remark=%q", secondFP, "仅备注不授权")) {
		t.Fatal("missing caller audit fields")
	}
	for _, sensitive := range []string{"first-dummy-key", "second-dummy-key", first, second, "sample"} {
		if strings.Contains(logs.String(), sensitive) {
			t.Fatal("sensitive audit data")
		}
	}
	for _, remark := range []string{"备注 second-dummy-key", "https://example.invalid/?x-oss-signature=private"} {
		logs.Reset()
		data, _ := json.Marshal(map[string]string{fields[1].Name: remark})
		configure(pluginabi.MethodPluginReconfigure, string(data))
		check(first, false)
		if !strings.Contains(logs.String(), `remark="[redacted]"`) || strings.Contains(logs.String(), remark) {
			t.Fatal("unsafe remark")
		}
	}
	logs.Reset()
	data, _ := json.Marshal(map[string]string{fields[1].Name: "first\nforged"})
	configure(pluginabi.MethodPluginReconfigure, string(data))
	check(first, false)
	if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), `first\nforged`) {
		t.Fatal("multiline remark not escaped")
	}
	logs.Reset()
	p.before(request("legacy", "false"))
	if logs.Len() != 0 {
		t.Fatal("legacy request logged as OSS authorization")
	}
	configure(pluginabi.MethodPluginReconfigure, switches(true, false))
	check(first, true)
	check(second, false)
	check("", false)
	check(scope, false)
	clients("second-dummy-key", "fi-other-key", "first-dummy-key")
	configure(pluginabi.MethodPluginReconfigure, switches(true, false))
	check(first, true)
	check(second, false)
	configure(pluginabi.MethodPluginReconfigure, switches(false, true))
	check(first, false)
	check(second, true)
	clients("first-dummy-key", "fi-other-key")
	configure(pluginabi.MethodPluginReconfigure, switches(false, true))
	check(second, false)
	check(first, false)
	for _, config := range []string{"", "invalid", "allowed_caller_scopes: [" + first + "]", "allowed_api_keys: [{api_key: first-dummy-key}]", fields[0].Name + ": \"true\""} {
		configure(pluginabi.MethodPluginReconfigure, config)
		check(first, false)
	}
	t.Setenv("CPA_CONFIG_PATH", filepath.Join(t.TempDir(), "missing"))
	configure(pluginabi.MethodPluginReconfigure, switches(true, true))
	check(first, false)
	for _, method := range []string{pluginabi.MethodManagementRegister, pluginabi.MethodManagementHandle} {
		if !bytes.Contains(p.Call(method, nil), []byte(`"ok":false`)) {
			t.Fatal("legacy route still present")
		}
	}
}

func TestRegistrationDiagnostics(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	const marker = "PRIVATE-DUMMY"
	configureTestOSS(t)
	t.Setenv("CPA_OSS_ACCESSKEY_ID", marker)
	t.Setenv("CPA_OSS_ACCESSKEY_SECRET", marker)
	for _, tc := range []struct{ key, value, want string }{
		{"BUCKET", marker, "category=bucket reason=invalid_name"},
		{"REGION", marker, "category=region reason=missing_or_invalid"},
		{"SECURITY_TOKEN_EXPIRATION", marker, "category=sts reason=missing_or_invalid_rfc3339_expiration"},
		{"SECURITY_TOKEN_EXPIRATION", "2001-01-01T00:00:00Z", "category=sts reason=expired"},
		{"UPLOAD_ENDPOINT", "https://example.invalid/?signature=" + marker, "category=endpoint reason=unexpected_UPLOAD_ENDPOINT"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv("CPA_OSS_"+tc.key, tc.value)
			if tc.key == "SECURITY_TOKEN_EXPIRATION" {
				t.Setenv("CPA_OSS_SECURITY_TOKEN", marker)
			}
			var p Plugin
			for _, method := range []string{pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure} {
				logs.Reset()
				reply := string(p.Call(method, []byte(marker)))
				if !strings.Contains(logs.String(), "method="+method+" config_failed "+tc.want) || strings.Contains(logs.String()+reply, marker) || reply != `{"ok":false,"error":{"code":"plugin_error","message":"invalid RPC or OSS configuration"}}` {
					t.Fatal("unexpected registration diagnostic or RPC error")
				}
			}
		})
	}
}

func TestUploadErrorResponse(t *testing.T) {
	for code, err := range map[string]error{
		"upload_failed":       errors.New("private backend details"),
		"upload_timeout":      fmt.Errorf("private: %w", context.DeadlineExceeded),
		"credentials_expired": storage.ErrCredentialsExpired,
		"sign_failed":         storage.ErrSignURL,
	} {
		var p Plugin
		p.runtime.Store(&runtimeConfig{timeout: time.Second, upload: func(context.Context, string, []byte, string, string) (string, error) { return "", err }})
		req := request("abc", "true")
		p.pending.Store(req.RequestID, "trace")
		body := []byte(`{"data":[{"b64_json":"` + png + `"}]}`)
		out := p.after(api.ResponseInterceptRequest{RequestID: req.RequestID, Metadata: req.Metadata, StatusCode: 200, Body: body})
		var got struct {
			Info map[string]string `json:"oss_upload"`
		}
		if json.Unmarshal(out.Body, &got) != nil || got.Info["status"] != "fallback" || got.Info["code"] != code || got.Info["request_id"] != "abc" || got.Info["message"] == "" || bytes.Contains(out.Body, []byte("private")) || !bytes.Contains(out.Body, []byte(png)) {
			t.Errorf("unexpected fallback for %s", code)
		}
	}
	for _, body := range []string{`not json`, `{"error":{},"data":[]}`, `{"data":[],"oss_upload":null}`} {
		if fallbackBody([]byte(body), "id", "invalid_image") != nil {
			t.Error("unexpected overwrite")
		}
	}
}

func TestForbiddenDetails(t *testing.T) {
	var p Plugin
	cfg := &runtimeConfig{callers: map[string]caller{scope: {fingerprint: "test"}}}
	for reason, callerScope := range map[string]string{"upload_disabled": scope, "missing_identity": "", "unknown_caller": "unknown", "config_unavailable": scope} {
		if reason == "config_unavailable" {
			p.runtime.Store(nil)
		} else {
			p.runtime.Store(cfg)
		}
		req := request("abc", "true")
		req.CallerScope = callerScope
		out := p.before(req)
		var got struct{ Error map[string]string }
		if !out.Terminate || out.StatusCode != 403 || json.Unmarshal(out.ResponseBody, &got) != nil || got.Error["code"] != "oss_upload_forbidden" || got.Error["reason"] != reason || got.Error["request_id"] != "abc" || got.Error["message"] == "" {
			t.Errorf("invalid reason %s", reason)
		}
	}
}

func TestImageSourcePriority(t *testing.T) {
	for _, tc := range []struct{ name, primary, secondary, want, reason string }{
		{"external", png, "https://example.invalid/a", "png", ""},
		{"both-valid", png, "data:image/jpeg;base64," + jpeg, "png", ""},
		{"invalid-base64", "!", "data:image/jpeg;base64," + jpeg, "jpg", ""},
		{"non-image", "dGV4dA==", "data:image/png;base64," + png, "png", ""},
		{"external-only", "", "https://example.invalid/a", "", "external_url"},
		{"bad-uri", "!", "data:image/jpeg;base64," + png, "", "invalid_image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"data": []map[string]string{{"b64_json": tc.primary, "url": tc.secondary}}})
			calls := 0
			out, reason := rewrite(t.Context(), "id", body, func(_ context.Context, _ string, _ []byte, _, ext string) (string, error) {
				calls++
				if ext != tc.want {
					t.Fatalf("unexpected source: %s", ext)
				}
				return "https://cdn.example.com/" + ext, nil
			})
			if reason != tc.reason {
				t.Fatalf("reason = %q", reason)
			}
			if reason != "" {
				if calls != 0 || out != nil {
					t.Fatal("invalid image uploaded")
				}
			} else if calls != 1 || string(out) != `{"data":[{"url":"https://cdn.example.com/`+tc.want+`"}]}` {
				t.Fatal("unexpected rewritten image")
			}
		})
	}
}
