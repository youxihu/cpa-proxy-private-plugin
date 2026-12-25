package main

/*
#include <stdint.h>
#include <stdlib.h>
typedef struct { void *ptr; size_t len; } Buffer;
typedef int (*HostCall)(void*, const char*, const uint8_t*, size_t, Buffer*);
typedef void (*HostFree)(void*,size_t);
typedef struct { uint32_t version; void *ctx; HostCall call; HostFree release; } Host;
static inline void sendLog(Host host, const uint8_t *data, size_t len) {
    Buffer result = {0};
    host.call(host.ctx, "host.log", data, len, &result);
    if (result.ptr) host.release(result.ptr, result.len);
}
typedef int (*Call)(char*,uint8_t*,size_t,Buffer*);
typedef void (*Release)(void*,size_t);
typedef void (*Shutdown)(void);
typedef struct { uint32_t version; Call call; Release release; Shutdown shutdown; } Plugin;
extern int invokeCPA(char*,uint8_t*,size_t,Buffer*);
extern void freeCPA(void*,size_t);
extern void shutdownCPA(void);
*/
import "C"

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"unsafe"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/youxihu/cpa-proxy-private-plugin/oss-image-uploader/internal/plugin"
)

var instance plugin.Plugin

func main() {}

// 宿主的 API 表只在初始化期间有效，按值保留回调。容器日志独立于宿主回调。
type hostLogger struct {
	host   C.Host
	stderr *log.Logger
}

func (w hostLogger) Write(line []byte) (int, error) {
	message := strings.TrimSuffix(string(line), "\n")
	w.stderr.Print(message)
	if strings.HasPrefix(message, "oss-image-uploader ") {
		payload, _ := json.Marshal(map[string]string{"level": "info", "message": message})
		C.sendLog(w.host, (*C.uint8_t)(unsafe.Pointer(&payload[0])), C.size_t(len(payload)))
	}
	return len(line), nil
}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.Host, out *C.Plugin) C.int {
	if out == nil || host == nil || host.version != C.uint32_t(pluginabi.ABIVersion) {
		return 1
	}
	if host.call != nil && host.release != nil && host.ctx != nil {
		log.SetFlags(0)
		log.SetOutput(hostLogger{host: *host, stderr: log.New(os.Stderr, "", log.LstdFlags)})
	}
	out.version = C.uint32_t(pluginabi.ABIVersion)
	out.call = C.Call(C.invokeCPA)
	out.release = C.Release(C.freeCPA)
	out.shutdown = C.Shutdown(C.shutdownCPA)
	return 0
}

//export invokeCPA
func invokeCPA(method *C.char, ptr *C.uint8_t, n C.size_t, out *C.Buffer) (rc C.int) {
	if method == nil || out == nil || (ptr == nil && n > 0) || n > 1<<31-1 {
		return 1
	}
	*out = C.Buffer{}
	// 动态库与宿主同进程，异常不能越过 C 边界。
	defer func() {
		if recover() != nil {
			rc = 1
		}
	}()
	raw := instance.Call(C.GoString(method), unsafe.Slice((*byte)(unsafe.Pointer(ptr)), int(n)))
	out.ptr = C.CBytes(raw)
	out.len = C.size_t(len(raw))
	return 0
}

//export freeCPA
func freeCPA(ptr unsafe.Pointer, _ C.size_t) { C.free(ptr) }

//export shutdownCPA
func shutdownCPA() { log.SetOutput(os.Stderr); instance.Shutdown() }
