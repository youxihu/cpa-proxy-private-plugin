# cpa-proxy-private-plugin

一组面向 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) 的 Go 插件。每个插件独立构建、配置和测试。

| 插件 | 用途 | 文档 |
| --- | --- | --- |
| [oss-image-uploader](oss-image-uploader/) | 将非流式生图结果上传至阿里云 OSS，返回短期签名链接 | [如何调用](oss-image-uploader/docs/usage.md) · [配置与部署](oss-image-uploader/README.md) · [更新日志](oss-image-uploader/CHANGELOG.md) |

## 从哪里开始

- **调用接口**　使用已授权的客户端 API Key，按[调用说明](oss-image-uploader/docs/usage.md)发送请求。调用方不需要编译插件。
- **部署插件**　从[运行配置](oss-image-uploader/README.md#运行配置)开始，准备 OSS 权限与凭据，在 CPA 原生「编辑配置」中勾选客户端 Key，维护[调用方白名单](oss-image-uploader/README.md#3-管理上传白名单)。
- **本地开发**　在插件目录运行测试。仓库根目录没有共享的 Go 模块。

```sh
cd oss-image-uploader
go test ./...
```

## 仓库结构

```text
oss-image-uploader/
├── README.md                 # 配置、构建、部署与排查
├── CHANGELOG.md              # 版本说明
├── docs/usage.md             # 请求、响应、错误处理和联调
├── cmd/main.go               # 动态库入口
├── internal/plugin/          # 授权、请求拦截与响应转换
├── internal/storage/         # 对象上传和下载签名
├── scripts/                  # 白名单标识与性能测试
├── config/config.yaml.tpl    # 测试地址模板
├── .env.example              # 环境变量示例
└── go.mod                    # Go 版本与依赖
```

## 提交前检查

模板只使用示例值。真实凭据、运行环境的配置文件、签名链接、动态库及测试记录应保留在本地。提交前用 `git status --short` 和 `git diff --cached` 核对文件及内容。请勿在 Issue、日志或截图中附上完整认证头、签名 URL 或图片正文。
