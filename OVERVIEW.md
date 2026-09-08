# 阿里云 OSS MGIN 插件 — 开发概述

## 目标
参考已完成的七牛 Kodo 插件（`github.com/maczh/kodo`），开发阿里云 OSS 的 MGIN 插件，保持三者（s3 / kodo / oss）API 形态一致。

## 交付物
仓库目录：`oss/`

| 文件 | 说明 |
| --- | --- |
| `go.mod` / `go.sum` | 模块 `github.com/maczh/oss`，依赖 `alibabacloud-oss-go-sdk-v2 v1.6.0` |
| `config.go` | 配置结构（accessKeyId/accessKeySecret/securityToken/endpoint/region/usePathStyle/useCName/retryMaxAttempts/presignExpiry/partSize/parallelNum/resumeThreshold/singleBucket/public/buckets） |
| `client.go` | `ossClient` 单例 + `Bucket`，实现 `mgin.MginPlugin` 接口及全部存储操作 |
| `client_test.go` | 10 个纯逻辑测试，全部 PASS |
| `README.md` | 安装、配置、使用、寻址方式对照、方法一览 |

## API 形态（与 s3 / kodo 插件完全对齐）
```
oss.NewOSS() / oss.GetOSS()
.Default() / .Get(name)
Bucket: Check / Put / Upload / UploadBytes
        Download / DownloadBytes / Delete / Exists / List
        Presign / PresignUpload / UploadMultipart
```

## 关键决策
1. **SDK 选型**：采用官方主推的 **V2**（`alibabacloud-oss-go-sdk-v2`，自带重试/分页器），而非 V1
2. **endpoint 必填**：阿里云通过地域节点定位服务；region 可从 endpoint 自动推断（`regionFromEndpoint`），自定义域名时无法推断需显式配置
3. **公共读 vs 私有**：`public` 标记控制 `Presign` 行为——公共读直接拼公开 URL，私有桶调用 SDK `Presign` 生成签名 URL
4. **下载更简单**：OSS SDK 内部自带签名，私有桶可直接 `GetObject`，无需像七牛那样先生成带凭证 URL 再 HTTP 下载
5. **流式下载**：复用 kodo 的 `writeAtWriter`，把 `io.WriterAt` 适配为 `io.Writer` 配合 `GetObject` Body 流式拷贝
6. **包名冲突处理**：本插件包名为 `oss`，与 SDK 包名同名，故 SDK 用别名 `alioss` 导入

## 与七牛 Kodo 插件的差异
| 维度 | 七牛 Kodo | 阿里云 OSS |
| --- | --- | --- |
| 定位方式 | 每桶绑定 `domain` | 全局 `endpoint`（桶无需单独域名） |
| 上传凭证 | upToken（scope=bucket:key） | 预签名 URL（`Presign` PutObject） |
| 下载 | 需 HTTP 请求 domain（私有需凭证） | SDK 直接 `GetObject`（内部签名） |
| 公共/私有 | `private` 空间 | `public`（ACL 语义） |
| 分片上传 | `ResumeUploader`（固定分片） | `Uploader.UploadFrom`（可配 `partSize`/`parallelNum`） |
| 区域 | `zone`（z0/z1/…） | `region`（可从 endpoint 推断） |
| 临时凭证 | 不支持 | 支持 STS `securityToken` |

## 验证结果
- `go vet ./...` 通过
- `go build ./...` 通过
- `go test ./...`：10/10 PASS
  - 配置默认值与 region 推断、预签名时长、三种寻址 URL 拼接、内容类型推断、WriteAt 缓冲、流式写入、reader 规整、`ServiceError` 404/NoSuchKey 判定、指针安全解引用

## 工程经验
- 开发前用 `go doc <pkg>` 精确核对 API 签名（Request/Result 字段多为 `*T` 指针，需 `oss.Ptr()`），**一次编译通过、零试错**（对比七牛插件因假设签名导致 3 轮修复）
- 注意：`grep -E` 在 macOS(BSD) 不支持 `\s`，过滤 go doc 输出需用具体字符或 `[[:space:]]`

## 已知限制
- OSS 的 `ListObjectsV2` 不返回 ContentType，`List` 结果的 `ContentType` 恒为空（如需可另调 `HeadObject`）
- 未知长度的 `io.Reader` 上传会先读全到内存（与 kodo 插件一致）；超大文件建议用文件路径 + `UploadFile` 扩展
- 当前环境 `proxy.golang.org` 不可用，需 `GOPROXY=https://goproxy.cn,direct`
